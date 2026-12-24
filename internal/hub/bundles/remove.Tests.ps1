# Tests of the block that removes the agent from a Windows machine (spec
# m1/install-bundles; AC numbers refer to it), run by PowerShell on Linux (task
# powershell-scripts). Everything the block uses of Windows has a stand-in here,
# and if one is missing the block isn't run at all. What a stand-in does is
# what Microsoft documents, so these tests can't show that the block works on a
# real Windows. The test in installation_windows_test.go does, on GitHub's
# Windows machine.

BeforeAll {
  Set-StrictMode -Version Latest
  . (Join-Path $PSScriptRoot 'standins.ps1')
  $removalBlock = Get-Content -Raw -LiteralPath (Join-Path $PSScriptRoot 'remove.ps1')
  $binaryFolder = 'C:\Program Files\Elohim'
  $binary = "$binaryFolder\elohim-agent.exe"
  $stateFolder = "$binaryFolder\state"
  $eventSource = 'HKLM:\SYSTEM\CurrentControlSet\Services\EventLog\Application\elohim-agent'
  $serviceLabel = 'the service elohim-agent'
  $processLabel = "the agent's process"
  $ruleLabel = 'the firewall rule elohim-agent'
  $sourceLabel = 'the source elohim-agent of the Application log'

  # Files and folders, which are the paths in $machine.Paths.
  class FakeFile {
    static [hashtable] $Machine
    # Records a call, and fails as often as the test wants that call to.
    static [void] Call([string]$call) {
      [FakeFile]::Machine.Calls.Add($call)
      if ([FakeFile]::Machine.FailingCall -and $call.StartsWith([FakeFile]::Machine.FailingCall) -and [FakeFile]::Machine.FailuresLeft -gt 0) {
        [FakeFile]::Machine.FailuresLeft--
        throw [System.IO.IOException]::new("$call failed")
      }
    }
    static [string[]] PathsIn([string]$folder) {
      return @([FakeFile]::Machine.Paths | Where-Object { $_.StartsWith("$folder\") })
    }
    static [System.IO.FileAttributes] GetAttributes([string]$path) {
      if ($path -in [FakeFile]::Machine.UnreadablePaths) { throw [System.UnauthorizedAccessException]::new("access to $path is denied") }
      if ($path -in [FakeFile]::Machine.Paths) {
        if ([FakeFile]::Machine.Links.ContainsKey($path)) { return 'Directory, ReparsePoint' } else { return 'Normal' }
      }
      # .NET's own errors, as PowerShell passes them on.
      $folderExists = $path.Substring(0, $path.LastIndexOf('\')) -in [FakeFile]::Machine.Paths
      $missingPath = if ($folderExists) { '/missing' } else { '/missing/missing' }
      return [FakeFile]::Machine.RealFileType::GetAttributes($missingPath)
    }
    static [void] Delete([string]$path) {
      [FakeFile]::Call("File.Delete $path")
      [void][FakeFile]::Machine.Paths.Remove($path)
    }
  }
  class FakeDirectory {
    static [string[]] GetFileSystemEntries([string]$path) {
      if ([FakeFile]::Machine.Links.ContainsKey($path)) { return & ([FakeFile]::Machine.Links[$path].GetEntries) }
      return [FakeFile]::PathsIn($path)
    }
    static [void] Delete([string]$path) {
      [FakeFile]::Call("Directory.Delete $path")
      if ([FakeFile]::PathsIn($path)) { throw [System.IO.IOException]::new('The directory is not empty.') }
      [void][FakeFile]::Machine.Paths.Remove($path)
    }
    static [void] Delete([string]$path, [bool]$isRecursive) {
      [FakeFile]::Call("Directory.Delete $path $isRecursive")
      foreach ($pathInside in [FakeFile]::PathsIn($path)) { [void][FakeFile]::Machine.Paths.Remove($pathInside) }
      [void][FakeFile]::Machine.Paths.Remove($path)
    }
  }
  $realFileType = [System.IO.File]
  $fakeTypes = @{
    'System.Security.Principal.WindowsIdentity' = [FakeIdentity]
    'System.Security.Principal.WindowsPrincipal' = [FakePrincipal]
    'System.Environment' = [FakeEnvironment]
    'System.IO.File' = [FakeFile]
    'System.IO.Directory' = [FakeDirectory]
  }
  foreach ($typeName in $fakeTypes.Keys) { [void]$typeAccelerators::Add($typeName, $fakeTypes[$typeName]) }

  function Get-CimInstance {
    [CmdletBinding()] param([string]$ClassName, [string]$Filter)
    if ($ClassName -eq $machine.UnreadableThing) { Write-Error "$ClassName can't be read" }
    if ($ClassName -eq 'Win32_Service' -and $Filter -eq "Name = 'elohim-agent'") { return $machine.Service }
    if ($ClassName -eq 'Win32_Process' -and $Filter -eq "Name = 'elohim-agent.exe'") { return $machine.Processes }
    throw "no stand-in for the class $ClassName with the filter $Filter"
  }
  function Invoke-CimMethod {
    [CmdletBinding()] param([Parameter(Mandatory)][object]$InputObject, [string]$MethodName)
    Add-Call Invoke-CimMethod @{ InputObject = $InputObject.Name; MethodName = $MethodName }
    $result = if ($machine.ServiceIsMarked) { 16 } else { $machine.DeleteResult }
    if ($result -eq 0) { $machine.ServiceIsMarked = $true }
    Remove-MarkedService
    return [pscustomobject]@{ ReturnValue = $result }
  }
  # Windows only marks a service for deletion, and deletes it once its process
  # has ended and no program has it open.
  function Remove-MarkedService {
    if (-not $machine.ServiceIsMarked -or $machine.ServiceIsOpen) { return }
    if ($machine.Processes | Where-Object ProcessId -EQ $machine.Service.ProcessId) { return }
    $machine.Service = $null
    $machine.ServiceIsMarked = $false
  }
  function Stop-Service {
    [CmdletBinding()] param([string]$Name, [switch]$NoWait)
    Add-Call Stop-Service $PSBoundParameters
    if (-not $machine.IgnoresStop) {
      $machine.Processes = @($machine.Processes | Where-Object ProcessId -NE $machine.Service.ProcessId)
      $machine.Service.State = 'Stopped'
      Remove-MarkedService
    }
  }
  function Wait-Process { [CmdletBinding()] param([int]$Id, [int]$Timeout) Add-Call Wait-Process $PSBoundParameters }
  function Stop-Process {
    [CmdletBinding()] param([int]$Id, [switch]$Force)
    Add-Call Stop-Process $PSBoundParameters
    $machine.Processes = @($machine.Processes | Where-Object ProcessId -NE $Id)
    Remove-MarkedService
  }
  function Start-Sleep { [CmdletBinding()] param([int]$Seconds) Add-Call Start-Sleep $PSBoundParameters }
  # As for Windows PowerShell's own, a thing that isn't there is an error.
  function Write-NotFound {
    param([string]$Name, [string]$ErrorActionPreference)
    Write-Error "$Name was not found" -Category ObjectNotFound
  }
  function Get-NetFirewallRule {
    [CmdletBinding()] param([string]$Name)
    if ($machine.UnreadableThing -eq 'the firewall') { Write-Error "the firewall can't be read" -ErrorAction $ErrorActionPreference }
    if (-not $machine.HasRule) { Write-NotFound $Name ($PSBoundParameters['ErrorAction'] ?? 'Continue'); return }
    return 'the rule'
  }
  function Remove-NetFirewallRule {
    [CmdletBinding()] param([string]$Name)
    Add-Call Remove-NetFirewallRule $PSBoundParameters -IsModuleFunction
    & $machine.RemoveRule
  }
  function Get-Item {
    [CmdletBinding()] param([string]$LiteralPath, [switch]$Force)
    if ($machine.Links.ContainsKey($LiteralPath) -and $LiteralPath -in $machine.Paths) { return & $machine.Links[$LiteralPath].GetItem }
    if ($LiteralPath -ne $eventSource) { throw "no stand-in for the item $LiteralPath" }
    if ($machine.UnreadableThing -eq 'the registry') { Write-Error "the registry can't be read" }
    if (-not $machine.HasEventSource) { Write-NotFound $LiteralPath $ErrorActionPreference; return }
    return 'the key'
  }
  function Remove-Item {
    [CmdletBinding()] param([string]$LiteralPath, [switch]$Recurse)
    Add-Call Remove-Item $PSBoundParameters
    if ($LiteralPath -eq $eventSource) { $machine.HasEventSource = $false }
  }

  Assert-StandIn -Script $removalBlock -StandInTypes $fakeTypes `
    -HarmlessCommands 'Out-Null', 'Write-Information', 'Write-Warning', 'Write-Line', 'Get-AgentService', 'Get-AgentProcess', 'Test-Gettable', 'Test-FileOrFolder', 'Get-Presence', 'Assert-EmptyTarget', 'Get-LinkTarget' `
    -CalledVariables '$Command', '$Part.Find', '$part.Remove' `
    -HarmlessTypes 'string', 'bool', 'hashtable', 'scriptblock', 'System.IO.FileNotFoundException', 'System.IO.DirectoryNotFoundException', 'System.IO.FileAttributes', 'System.Security.Principal.WindowsBuiltInRole'

  function Invoke-Removal { return , (Invoke-Script -Script $removalBlock) }

  function Add-InstalledAgent {
    $machine.Service = [pscustomobject]@{ Name = 'elohim-agent'; State = 'Running'; ProcessId = 4321 }
    # Windows can write a path in other case than it was given.
    $machine.Processes = @([pscustomobject]@{ ProcessId = 4321; ExecutablePath = 'C:\PROGRAM FILES\Elohim\elohim-agent.exe' })
    $machine.HasRule = $true
    $machine.HasEventSource = $true
    $machine.Paths.AddRange([string[]]($binaryFolder, $binary, $stateFolder, "$stateFolder\agent-state.json"))
  }

  # What is left of an agent, in the words of the block.
  function Get-WhatIsThere {
    if ($machine.Service) { $serviceLabel }
    if ($machine.Processes) { $processLabel }
    if ($machine.HasRule) { $ruleLabel }
    if ($machine.HasEventSource) { $sourceLabel }
    $machine.Paths
  }

  $removedLine = 'elohim: done. The agent is removed. Elohim goes on listing the machine, as down.'
  $nothingLine = 'elohim: there was nothing to remove. An agent in Docker is removed with "docker compose down --volumes --rmi all", beside its compose.yaml, and then "docker image prune --all --force --filter label=elohim.component=agent".'
  $leftoversLine = 'WARNING: elohim: NOT everything was removed. What is left:'
  $keptServiceLine = "WARNING: elohim: $serviceLabel. Windows reported no error. Windows keeps it until its process has ended and no program has it open. Close the Services window, or restart Windows."
  $againLine = 'WARNING: elohim: once the cause is gone, paste this again.'
}

AfterAll {
  foreach ($typeName in $fakeTypes.Keys) { [void]$typeAccelerators::Remove($typeName) }
}

Describe 'the Windows removal' {
  BeforeEach {
    # Not set, so that a block that used it would fail.
    $env:ProgramFiles = $null
    $env:PROCESSOR_ARCHITECTURE = 'AMD64'
    [FakeIdentity]::IsAdministrator = $true
    [FakeEnvironment]::ProgramFiles = 'C:\Program Files'
    # A machine without an agent, and how it answers.
    $machine = @{
      Calls = [System.Collections.Generic.List[string]]::new()
      # The call that fails, and how often it does if it's one of .NET's. A
      # command always fails.
      FailingCall = ''
      FailuresLeft = [int]::MaxValue
      PowerShellEdition = 'Desktop'
      Service = $null
      IgnoresStop = $false
      # What Windows answers when the service is to be deleted, if it isn't
      # marked for that already.
      DeleteResult = 0
      ServiceIsMarked = $false
      # Whether another program has the service open.
      ServiceIsOpen = $false
      Processes = @()
      HasRule = $false
      RemoveRule = { $machine.HasRule = $false }
      HasEventSource = $false
      Paths = [System.Collections.Generic.List[string]]::new()
      UnreadablePaths = @()
      # Those of the paths that are links. GetEntries is what listing the folder
      # that one leads to does, and GetItem what Get-Item does with the link.
      Links = @{}
      # What can't be looked up: a class, 'the firewall' or 'the registry'.
      UnreadableThing = ''
      RealFileType = $realFileType
    }
    [FakeFile]::Machine = $machine
  }

  It 'AC-15: does nothing when only a part of it is pasted' {
    Get-RunnablePart -Script $removalBlock | Should -BeNullOrEmpty
  }

  It 'AC-15: removes all of an agent, and finds nothing when it is pasted again' {
    Add-InstalledAgent

    $output = Invoke-Removal

    Get-WhatIsThere | Should -BeNullOrEmpty
    $machine.Calls | Should -Be @(
      'Stop-Service -Name <elohim-agent> -NoWait'
      'Wait-Process -ErrorAction <SilentlyContinue> -Id <4321> -Timeout <30>'
      'Invoke-CimMethod -InputObject <elohim-agent> -MethodName <Delete>'
      'Remove-NetFirewallRule -ErrorAction <Stop> -Name <elohim-agent>'
      "Remove-Item -LiteralPath <$eventSource> -Recurse"
      "Directory.Delete $stateFolder True"
      "File.Delete $binary"
      "Directory.Delete $binaryFolder"
    )
    $output | Should -Be @(
      'elohim: stopping the service elohim-agent'
      "elohim: removed $serviceLabel"
      "elohim: removed $processLabel"
      "elohim: removed $ruleLabel"
      "elohim: removed $sourceLabel"
      "elohim: removed $stateFolder"
      "elohim: removed $binary"
      "elohim: not there: $binary.new"
      "elohim: not there: $binary.old"
      "elohim: removed $binaryFolder"
      $removedLine
    )

    $machine.Calls.Clear()
    $output = Invoke-Removal

    $machine.Calls | Should -BeNullOrEmpty
    $output | Should -HaveCount 10
    $output[0..8] | Should -BeLike 'elohim: not there: *'
    $output[9] | Should -Be $nothingLine
  }

  It 'AC-15: cleans up after an install that stopped <When>' -ForEach @(
    @{ When = 'before it made the state folder'; Prepare = { $machine.Paths.Add($binaryFolder) } }
    @{ When = 'before it moved the binary into place'; Prepare = { $machine.Paths.AddRange([string[]]($binaryFolder, $stateFolder, "$binary.new")) } }
    @{ When = 'before it added the firewall rule'; Prepare = { $machine.HasRule = $false; $machine.Service.State = 'Stopped'; $machine.Processes = @() }; IsInstalled = $true }
    @{ When = 'over an agent that was updated'; Prepare = { $machine.Paths.Add("$binary.old") }; IsInstalled = $true }
  ) {
    if ($_['IsInstalled']) { Add-InstalledAgent }
    & $Prepare
    $wasRunning = [bool]$machine.Processes

    (Invoke-Removal)[-1] | Should -Be $removedLine

    Get-WhatIsThere | Should -BeNullOrEmpty
    ($machine.Calls -join "`n").Contains('Stop-Service') | Should -Be $wasRunning
  }

  # Windows goes on giving the path that a process was started from after its
  # file was renamed (docs/specs/m1/agent-update-trials.md).
  It 'AC-15, AC-7 of m1/agent-update: removes an agent that an update has renamed away without putting another in its place (it stops when asked: <Stops>)' -ForEach @(
    @{ Stops = $true }
    @{ Stops = $false }
  ) {
    Add-InstalledAgent
    [void]$machine.Paths.Remove($binary)
    $machine.Paths.AddRange([string[]]("$binary.old", "$binary.new"))
    $machine.IgnoresStop = -not $Stops

    $output = Invoke-Removal

    Get-WhatIsThere | Should -BeNullOrEmpty
    ($machine.Calls -contains 'Stop-Process -Force -Id <4321>') | Should -Be (-not $Stops)
    $output | Should -Contain "elohim: not there: $binary"
    foreach ($label in $processLabel, "$binary.new", "$binary.old", $binaryFolder) { $output | Should -Contain "elohim: removed $label" }
    $output[-1] | Should -Be $removedLine
  }

  It 'AC-15: finishes a removal that someone began by deleting the service <When>' -ForEach @(
    @{ When = 'after stopping it'; Prepare = { $machine.Service = $null; $machine.Processes = @() }; Found = @() }
    @{ When = 'while the agent ran, which still runs'; Prepare = { $machine.Service = $null }; Found = "the agent's process"; Calls = 'Stop-Process -Force -Id <4321>' }
    @{
      When = 'while the agent ran, so that Windows keeps it until that ends'
      Prepare = { $machine.ServiceIsMarked = $true }
      Found = 'the service elohim-agent', "the agent's process"
      Calls = 'Stop-Service -Name <elohim-agent> -NoWait', 'Wait-Process -ErrorAction <SilentlyContinue> -Id <4321> -Timeout <30>'
    }
    @{
      When = 'while the agent ran, which does not stop'
      Prepare = { $machine.ServiceIsMarked = $true; $machine.IgnoresStop = $true }
      Found = 'the service elohim-agent', "the agent's process"
      Calls = 'Stop-Service -Name <elohim-agent> -NoWait', 'Wait-Process -ErrorAction <SilentlyContinue> -Id <4321> -Timeout <30>',
        'Invoke-CimMethod -InputObject <elohim-agent> -MethodName <Delete>', 'Stop-Process -Force -Id <4321>'
    }
  ) {
    Add-InstalledAgent
    & $Prepare

    $output = Invoke-Removal

    Get-WhatIsThere | Should -BeNullOrEmpty
    $machine.Calls | Where-Object { $_ -match '^(Stop|Wait|Invoke)-' } | Should -Be $_['Calls']
    foreach ($label in $serviceLabel, $processLabel) {
      $output | Should -Contain $(if ($label -in $Found) { "elohim: removed $label" } else { "elohim: not there: $label" })
    }
    foreach ($label in $ruleLabel, $sourceLabel, $stateFolder, $binary, $binaryFolder) { $output | Should -Contain "elohim: removed $label" }
    $output[-1] | Should -Be $removedLine
    $output -join "`n" | Should -Not -BeLike '*WARNING*'
  }

  It 'AC-15: leaves the files of others, and the folder they are in, and names them' {
    Add-InstalledAgent
    $othersPaths = "$binaryFolder\notes.txt", "$binaryFolder\elohim-agent.exe.bak"
    $machine.Paths.AddRange([string[]]$othersPaths)

    $output = Invoke-Removal

    Get-WhatIsThere | Should -Be (@($binaryFolder) + $othersPaths)
    $output[-2..-1] | Should -Be "elohim: $binaryFolder stays, because it isn't empty: $($othersPaths -join ', ')", $removedLine
    $output | Should -Not -Contain "elohim: not there: $binaryFolder"
  }

  Context 'AC-15: an agent that does not stop' {
    BeforeEach {
      Add-InstalledAgent
      $machine.IgnoresStop = $true
      $otherProcess = [pscustomobject]@{ ProcessId = 99; ExecutablePath = 'D:\other\elohim-agent.exe' }
      # Windows doesn't always say what a process runs.
      $unknownProcess = [pscustomobject]@{ ProcessId = 100; ExecutablePath = $null }
      $machine.Processes += $otherProcess, $unknownProcess
    }

    It 'is ended once its service is deleted, and no other program of its name' {
      $output = Invoke-Removal

      $machine.Calls[0..3] | Should -Be @(
        'Stop-Service -Name <elohim-agent> -NoWait'
        'Wait-Process -ErrorAction <SilentlyContinue> -Id <4321> -Timeout <30>'
        'Invoke-CimMethod -InputObject <elohim-agent> -MethodName <Delete>'
        'Stop-Process -Force -Id <4321>'
      )
      $machine.Processes | Should -Be $otherProcess, $unknownProcess
      $output[-1] | Should -Be $removedLine
      # Windows keeps the service until then, and is asked only once.
      @($output | Where-Object { $_ -eq "elohim: removed $serviceLabel" }) | Should -HaveCount 1
      @($output | Where-Object { $_ -eq "elohim: removed $processLabel" }) | Should -HaveCount 1
      @($machine.Calls | Where-Object { $_.StartsWith('Invoke-CimMethod') }) | Should -HaveCount 1
      @($machine.Calls | Where-Object { $_.StartsWith('Start-Sleep') }) | Should -HaveCount 1
    }

    It 'is left alone when its service can not be deleted' {
      $machine.DeleteResult = 2

      $output = Invoke-Removal

      $machine.Calls -join "`n" | Should -Not -BeLike '*Stop-Process*'
      $output[-4..-1] | Should -Be @(
        $leftoversLine
        "WARNING: elohim: $serviceLabel. Windows refused to remove it: Win32_Service.Delete returned 2."
        "WARNING: elohim: $processLabel. It was not ended, because Windows would start it again as long as the service is there."
        $againLine
      )
      $machine.Paths | Should -BeNullOrEmpty
    }

    It 'is left alone when nothing says whether its service is there' {
      $machine.UnreadableThing = 'Win32_Service'
      $output = Invoke-Removal
      $machine.Calls -join "`n" | Should -Not -BeLike '*Stop-Process*'
      $output | Should -Contain "WARNING: elohim: $processLabel. Win32_Service can't be read"
    }

    It 'is ended when Windows goes on listing its service (Win32_Service.Delete returns <DeleteResult>)' -ForEach @(
      @{ DeleteResult = 0 }
      @{ DeleteResult = 16 }
    ) {
      $machine.ServiceIsMarked = $DeleteResult -eq 16
      $machine.ServiceIsOpen = $true

      $output = Invoke-Removal

      $machine.Processes | Should -Be $otherProcess, $unknownProcess
      $output[-3..-1] | Should -Be @(
        $leftoversLine
        $keptServiceLine
        $againLine
      )
      @($machine.Calls | Where-Object { $_ -eq 'Start-Sleep -Seconds <1>' }) | Should -HaveCount 4
    }
  }

  Context 'AC-15: a step that fails' {
    It 'does not keep the rest from being removed: <Call>' -ForEach @(
      @{ Call = 'Invoke-CimMethod'; Left = 'the service elohim-agent'; Reason = 'Invoke-CimMethod failed' }
      @{ Call = 'Remove-NetFirewallRule'; Left = 'the firewall rule elohim-agent'; Reason = 'Remove-NetFirewallRule failed' }
      @{ Call = 'Remove-Item'; Left = 'the source elohim-agent of the Application log'; Reason = 'Remove-Item failed' }
      @{ Call = 'Directory.Delete C:\Program Files\Elohim\state'; Left = 'C:\Program Files\Elohim\state'; Reason = '*Directory.Delete * failed*' }
      @{ Call = 'File.Delete'; Left = 'C:\Program Files\Elohim\elohim-agent.exe'; Reason = '*File.Delete * failed*' }
    ) {
      Add-InstalledAgent
      $machine.FailingCall = $Call

      $output = Invoke-Removal

      $output[-3] | Should -Be $leftoversLine
      $output[-2] | Should -BeLike "WARNING: elohim: $Left. $Reason"
      $output[-1] | Should -Be $againLine
      $expectedPaths = if ($Left.StartsWith('C:')) { @($binaryFolder, $Left) + [FakeFile]::PathsIn($Left) } else { $Left }
      Get-WhatIsThere | Should -Be $expectedPaths
      @($machine.Calls | Where-Object { $_.StartsWith($Call) }) | Should -HaveCount 5

      $machine.FailingCall = ''
      (Invoke-Removal)[-1] | Should -Be $removedLine
      Get-WhatIsThere | Should -BeNullOrEmpty
    }

    It 'is tried again when a scanner holds a file for a moment' {
      Add-InstalledAgent
      $machine.FailingCall = 'File.Delete'
      $machine.FailuresLeft = 4

      (Invoke-Removal)[-1] | Should -Be $removedLine

      Get-WhatIsThere | Should -BeNullOrEmpty
      @($machine.Calls | Where-Object { $_ -eq 'Start-Sleep -Seconds <1>' }) | Should -HaveCount 4
    }

    It 'is said when it is stopping the service, whose process is then ended' {
      Add-InstalledAgent
      $machine.FailingCall = 'Stop-Service'

      $output = Invoke-Removal

      $output[1] | Should -Be 'WARNING: elohim: the service elohim-agent could not be stopped: Stop-Service failed'
      $machine.Calls | Should -Contain 'Stop-Process -Force -Id <4321>'
      $output[-1] | Should -Be $removedLine
    }

    It 'is listed when it is ending the process' {
      Add-InstalledAgent
      $machine.IgnoresStop = $true
      $machine.FailingCall = 'Stop-Process'
      (Invoke-Removal)[-4..-1] | Should -Be $leftoversLine, $keptServiceLine, "WARNING: elohim: $processLabel. Stop-Process failed", $againLine
    }
  }

  It "AC-15: does not take what it can't look up for removed: <What>" -ForEach @(
    @{ What = 'the service elohim-agent'; Prepare = { $machine.UnreadableThing = 'Win32_Service' }; Reason = "Win32_Service can't be read" }
    @{ What = "the agent's process"; Prepare = { $machine.UnreadableThing = 'Win32_Process' }; Reason = "Win32_Process can't be read" }
    @{ What = 'the firewall rule elohim-agent'; Prepare = { $machine.UnreadableThing = 'the firewall' }; Reason = "the firewall can't be read" }
    @{ What = 'the source elohim-agent of the Application log'; Prepare = { $machine.UnreadableThing = 'the registry' }; Reason = "the registry can't be read" }
    @{ What = 'C:\Program Files\Elohim\state'; Prepare = { $machine.UnreadablePaths = , $stateFolder }; Reason = 'access to C:\Program Files\Elohim\state is denied' }
    @{ What = 'C:\Program Files\Elohim'; Prepare = { $machine.UnreadablePaths = , $binaryFolder }; Reason = 'access to C:\Program Files\Elohim is denied' }
  ) {
    & $Prepare

    $output = Invoke-Removal

    $output | Should -Not -Contain "elohim: not there: $What"
    $output[-3] | Should -Be $leftoversLine
    $output[-2] | Should -Be "WARNING: elohim: perhaps $What, which could not be looked up. $Reason"
    $output[-1] | Should -Be $againLine
  }

  Context 'AC-15: a state folder that is a link' {
    BeforeEach {
      Add-InstalledAgent
      [void]$machine.Paths.Remove("$stateFolder\agent-state.json")
      $fullFolder = { 'C:\Program Files\Elohim\state\agent-state.json' }
      $linkItem = { [pscustomobject]@{ Target = [System.Collections.Generic.List[string]]@('D:\kept') } }
      $emptyFolder = { , @() }
      $keptKeyLine = "elohim: $stateFolder led to D:\kept. The agent's key may still be there, if that is on a disk that isn't connected now."
    }

    It 'is removed when it leads <Where>' -ForEach @(
      @{ Where = 'nowhere'; GetEntries = { throw [System.IO.DirectoryNotFoundException]::new('it is not there') } }
      @{ Where = 'to an empty folder' }
    ) {
      $machine.Links[$stateFolder] = @{ GetEntries = $_['GetEntries'] ?? $emptyFolder; GetItem = $linkItem }

      $output = Invoke-Removal

      $output[$output.IndexOf("elohim: removed $stateFolder") + 1] | Should -Be $keptKeyLine
      $output[-1] | Should -Be $removedLine
      # Not with $true, which deletes what is in a folder.
      $machine.Calls | Should -Contain "Directory.Delete $stateFolder False"
      Get-WhatIsThere | Should -BeNullOrEmpty
    }

    It 'is said once to have led somewhere when removing it takes several attempts' {
      $machine.Links[$stateFolder] = @{ GetEntries = $emptyFolder; GetItem = $linkItem }
      $machine.FailingCall = "Directory.Delete $stateFolder"
      $machine.FailuresLeft = 3

      $output = Invoke-Removal

      @($output | Where-Object { $_ -eq $keptKeyLine }) | Should -HaveCount 1
      $output[-1] | Should -Be $removedLine
    }

    It 'is not said to have led somewhere when it can not be removed' {
      $machine.Links[$stateFolder] = @{ GetEntries = $emptyFolder; GetItem = $linkItem }
      $machine.FailingCall = "Directory.Delete $stateFolder"

      $output = Invoke-Removal

      $output -join "`n" | Should -Not -BeLike '* led to *'
      $output[-1] | Should -Be $againLine
    }

    It 'is said to have led somewhere unknown when Windows PowerShell can not name that' {
      $machine.Links[$stateFolder] = @{ GetEntries = $emptyFolder; GetItem = { throw 'access is denied' } }
      $output = Invoke-Removal
      $output | Should -Contain $keptKeyLine.Replace('D:\kept', 'a folder that Windows PowerShell could not name')
      $output[-1] | Should -Be $removedLine
    }

    It 'stays and is listed when <When>' -ForEach @(
      @{ When = 'it leads to a folder with something in it'; Reason = "This is a link to D:\kept. That folder is not empty, so the agent's key may be in there." }
      @{ When = 'the folder can not be read'; GetEntries = { throw [System.UnauthorizedAccessException]::new('access is denied') }; Reason = "This is a link to D:\kept. That folder could not be read (*access is denied*), so the agent's key may be in there." }
      @{ When = 'Windows PowerShell does not know this kind of link'; GetItem = { [pscustomobject]@{ Target = [System.Collections.Generic.List[string]]::new() } }; Reason = "This is a link to a folder that Windows PowerShell could not name. That folder is not empty, so the agent's key may be in there." }
      @{ When = 'the link can not be read'; GetItem = { throw 'access is denied' }; Reason = "This is a link to a folder that Windows PowerShell could not name. That folder is not empty, so the agent's key may be in there." }
    ) {
      $machine.Links[$stateFolder] = @{ GetEntries = $_['GetEntries'] ?? $fullFolder; GetItem = $_['GetItem'] ?? $linkItem }

      $output = Invoke-Removal

      $output[-3] | Should -Be $leftoversLine
      $output[-2] | Should -BeLike "WARNING: elohim: $stateFolder. $Reason Delete that folder, if you need nothing else in it, then paste this again."
      $output[-1] | Should -Be $againLine
      Get-WhatIsThere | Should -Be $binaryFolder, $stateFolder
      $machine.Calls -join "`n" | Should -Not -BeLike '*Directory.Delete*'
    }
  }

  It 'AC-15: works in a session with strict mode on, also when something stays without an error' {
    # As Invoke-Script runs every script in these tests.
    { Invoke-Script -Script '$ErrorActionPreference = "Stop"; @{}.Missing' } | Should -Throw "*'Missing' cannot be found*"
    Add-InstalledAgent
    $machine.RemoveRule = { }

    (Invoke-Removal)[-3..-1] | Should -Be $leftoversLine, "WARNING: elohim: $ruleLabel. Windows reported no error.", $againLine
  }

  It 'AC-15: lists a process that someone starts in the meantime' {
    Add-InstalledAgent
    $startedProcess = $machine.Processes[0]
    $machine.RemoveRule = { $machine.HasRule = $false; $machine.Processes = @($startedProcess) }

    (Invoke-Removal)[-3..-1] | Should -Be $leftoversLine, "WARNING: elohim: $processLabel. It was not there at first.", $againLine
  }

  Context 'AC-15: what a machine must have' {
    It 'refuses <Name> before it removes anything' -ForEach @(
      @{ Name = 'PowerShell 7'; Prepare = { $machine.PowerShellEdition = 'Core' }; Reason = 'This is PowerShell *. Open Windows PowerShell with "Run as administrator" and paste it there.' }
      @{ Name = '32-bit PowerShell'; Prepare = { $env:PROCESSOR_ARCHITECTURE = 'x86' }; Reason = 'This needs 64-bit PowerShell*' }
      @{ Name = 'a user without administrator rights'; Prepare = { [FakeIdentity]::IsAdministrator = $false }; Reason = 'This needs an administrator.*' }
      @{ Name = 'a Windows that does not know its Program Files folder'; Prepare = { [FakeEnvironment]::ProgramFiles = '' }; Reason = 'Windows did not say where its Program Files folder is.' }
    ) {
      Add-InstalledAgent
      $before = Get-WhatIsThere
      & $Prepare

      $output = Invoke-Removal

      $output | Should -HaveCount 2
      $output[0] | Should -BeLike "WARNING: elohim: $Reason"
      $output[1] | Should -Be 'WARNING: elohim: nothing was removed.'
      $machine.Calls | Should -BeNullOrEmpty
      Get-WhatIsThere | Should -Be $before
    }

    It 'refuses Constrained Language Mode' {
      $warnings = @(Get-ConstrainedWarning -Script $removalBlock)
      $warnings | Should -HaveCount 2
      $warnings[0] | Should -BeLike 'elohim: PowerShell is in ConstrainedLanguage mode here*'
    }
  }

  It "AC-15: uses Windows' own folder when the environment names another" {
    Add-InstalledAgent
    $env:ProgramFiles = $env:ProgramW6432 = 'C:\Users\someone\planted'
    try { $output = Invoke-Removal }
    finally { $env:ProgramW6432 = $null }

    $output[-1] | Should -Be $removedLine
    $machine.Calls -join "`n" | Should -Not -BeLike '*planted*'
    Get-WhatIsThere | Should -BeNullOrEmpty
  }
}
