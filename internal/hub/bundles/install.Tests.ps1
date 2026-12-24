# Tests of the Windows installer (spec m1/install-bundles; AC numbers refer to
# it), run on the expected bundle, so on what is pasted, by PowerShell on
# Linux (task powershell-scripts). Everything the installer uses of Windows
# has a stand-in here that records how it's called, and if one is missing the
# installer isn't run at all. What a stand-in does is what Microsoft documents,
# so these tests can't show that the installer works on a real Windows. The test
# in installation_windows_test.go does, on GitHub's Windows machine.

BeforeAll {
  Set-StrictMode -Version Latest
  . (Join-Path $PSScriptRoot 'standins.ps1')
  $installer = Get-Content -Raw -LiteralPath (Join-Path $PSScriptRoot 'install.expected.ps1')
  $hubPin = 'sha256:{0}' -f ('a' * 64)
  $token = '1' * 64
  $agentSha256 = 'c' * 64
  $agentUrl = 'https://example.com/releases/v0.3.0/elohim-agent-windows-amd64.exe'
  $binary = 'C:\Program Files\Elohim\elohim-agent.exe'
  $binaryFolder = 'C:\Program Files\Elohim'
  $stateFolder = 'C:\Program Files\Elohim\state'
  $stateFile = "$stateFolder\agent-state.json"
  # The administrator who runs the installer.
  $installingAccount = 'S-1-5-21-1-2-3-1001'
  # Windows' own installer.
  $trustedInstaller = 'S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464'

  # More .NET types the installer uses that only work on Windows, or that would
  # reach the network.
  # A folder's owner and rules, as Get-Acl returns them or as the installer
  # writes them, of which only the form it uses is understood.
  class FakePermissions {
    [string] $Owner
    [bool] $AreAccessRulesProtected
    [object[]] $Rules = @()
    static [object] NewRule([string]$holder, [System.Security.AccessControl.FileSystemRights]$rights, [bool]$isInherited) {
      return [pscustomobject]@{
        AccessControlType = [System.Security.AccessControl.AccessControlType]::Allow
        FileSystemRights = $rights
        IdentityReference = [pscustomobject]@{ Value = $holder }
        InheritanceFlags = [System.Security.AccessControl.InheritanceFlags]'ContainerInherit, ObjectInherit'
        PropagationFlags = [System.Security.AccessControl.PropagationFlags]::None
        IsInherited = $isInherited
      }
    }
    # An entry that is only for what is created in the folder.
    static [object] NewPassedOnRule([string]$holder, [int]$rights) {
      $rule = [FakePermissions]::NewRule($holder, [FakePermissions]::ToRights($rights), $true)
      $rule.PropagationFlags = [System.Security.AccessControl.PropagationFlags]::InheritOnly
      return $rule
    }
    # PowerShell refuses to convert a number that has a right without a name,
    # but Windows' own entries have such.
    static [System.Security.AccessControl.FileSystemRights] ToRights([int]$rights) {
      return [System.Enum]::ToObject([System.Security.AccessControl.FileSystemRights], $rights)
    }
    [object] GetOwner([type]$form) {
      if ($form.Name -ne 'SecurityIdentifier') { throw "the owner was asked for as $form" }
      return [pscustomobject]@{ Value = $this.Owner }
    }
    [object[]] GetAccessRules([bool]$includeExplicit, [bool]$includeInherited, [type]$form) {
      if ($form.Name -ne 'SecurityIdentifier') { throw "the rules were asked for with $form" }
      return @($this.Rules | Where-Object { if ($_.IsInherited) { $includeInherited } else { $includeExplicit } })
    }
    [void] SetSecurityDescriptorSddlForm([string]$text, [System.Security.AccessControl.AccessControlSections]$sections) {
      if ($sections -ne 'Owner, Access' -or $text -notmatch '^O:(?<owner>\w\w)D:(?<protected>P?)(?<rules>(\(A;OICI;F[AR];;;\w\w\))*)$') {
        throw "no stand-in for the permissions $text ($sections)"
      }
      $identifiers = @{ SY = 'S-1-5-18'; BA = 'S-1-5-32-544'; BU = 'S-1-5-32-545' }
      $this.Owner = $identifiers[$Matches['owner']]
      $this.AreAccessRulesProtected = $Matches['protected'] -eq 'P'
      $rights = @{ FA = 'FullControl'; FR = 'Read' }
      $this.Rules = @(foreach ($rule in [regex]::Matches($Matches['rules'], '(F[AR]);;;(\w\w)')) {
        [FakePermissions]::NewRule($identifiers[$rule.Groups[2].Value], $rights[$rule.Groups[1].Value], $false)
      })
    }
  }
  # .NET Framework's, which PowerShell on Linux doesn't have with permissions.
  class FakeDirectory {
    static [hashtable] $Machine
    static [object] CreateDirectory([string]$path, [FakePermissions]$permissions) {
      $call = "CreateDirectory $path"
      [FakeDirectory]::Machine.Calls.Add($call)
      if ([FakeDirectory]::Machine.FailingCall -and $call.StartsWith([FakeDirectory]::Machine.FailingCall)) { throw 'CreateDirectory failed' }
      # One that is there stays as it is, without an error. A missing one it
      # goes in is created too, with the same permissions.
      foreach ($folder in $path.Substring(0, $path.LastIndexOf('\')), $path) {
        if (-not [FakeDirectory]::Machine.Folders.ContainsKey($folder)) { [FakeDirectory]::Machine.Folders[$folder] = $permissions }
      }
      return 'the folder'
    }
  }
  # What the distribution point sends. It ends after 256 MiB, so that an
  # installer without a limit can't fill the disk.
  class FakeContent : System.IO.MemoryStream {
    [long] $RemainingSize
    FakeContent([long]$size) { $this.RemainingSize = [Math]::Min($size, 256MB) }
    [int] Read([byte[]]$buffer, [int]$offset, [int]$count) {
      $returnedSize = [int][Math]::Min($this.RemainingSize, $count)
      $this.RemainingSize -= $returnedSize
      return $returnedSize
    }
  }
  # Also its own answer, and that answer's headers.
  class FakeRequest {
    static [object] $Last
    static [System.Collections.Generic.List[object]] $All
    # By URL: the Location headers that it's redirected with, and the status
    # code, which is 302 unless the URL has one here.
    static [hashtable] $Redirects
    static [hashtable] $StatusCodes
    static [long] $ContentSize
    static [string] $Failure
    # How long each answer takes.
    static [timespan] $AnswerTime
    [string] $Url
    [int] $Timeout
    [int] $ReadWriteTimeout
    [bool] $AllowAutoRedirect = $true
    [System.Net.HttpStatusCode] $StatusCode = 'OK'
    [object] $Headers = $this
    [bool] $IsAborted
    [bool] $IsClosed
    static [object] Create([string]$address) {
      [FakeRequest]::Last = [FakeRequest]@{ Url = $address }
      [FakeRequest]::All.Add([FakeRequest]::Last)
      return [FakeRequest]::Last
    }
    [object] GetResponse() {
      if ([FakeRequest]::Failure) { throw [FakeRequest]::Failure }
      [FakeDirectory]::Machine.Now += [FakeRequest]::AnswerTime
      if ($this.AllowAutoRedirect) { throw 'this would follow any redirect' }
      if ([FakeRequest]::Redirects.ContainsKey($this.Url)) {
        $this.StatusCode = if ([FakeRequest]::StatusCodes.ContainsKey($this.Url)) { [FakeRequest]::StatusCodes[$this.Url] } else { 302 }
      }
      return $this
    }
    # Null if there is none, as .NET's.
    [string[]] GetValues([string]$name) {
      if ($name -ne 'Location') { throw "no stand-in for the header $name" }
      return [FakeRequest]::Redirects[$this.Url]
    }
    [void] Close() { $this.IsClosed = $true }
    [object] GetResponseStream() { return [FakeContent]::new([FakeRequest]::ContentSize) }
    [void] Abort() { $this.IsAborted = $true }
  }
  $fakeTypes = @{
    'System.Security.Principal.WindowsIdentity' = [FakeIdentity]
    'System.Security.Principal.WindowsPrincipal' = [FakePrincipal]
    'System.Net.WebRequest' = [FakeRequest]
    'System.Environment' = [FakeEnvironment]
    'System.IO.Directory' = [FakeDirectory]
    'System.Security.AccessControl.DirectorySecurity' = [FakePermissions]
  }
  foreach ($typeName in $fakeTypes.Keys) { [void]$typeAccelerators::Add($typeName, $fakeTypes[$typeName]) }

  function Get-CimInstance {
    [CmdletBinding()] param([string]$ClassName, [string]$Filter)
    Add-Call Get-CimInstance $PSBoundParameters
    if ($ClassName -eq 'Win32_OperatingSystem') { return [pscustomobject]@{ Version = $machine.WindowsVersion } }
    if ($ClassName -eq 'Win32_Service' -and $Filter -eq "Name = 'elohim-agent'") { return $machine.Service }
    throw "no stand-in for the class $ClassName with the filter $Filter"
  }
  function Invoke-CimMethod {
    [CmdletBinding()] param([object]$InputObject, [string]$MethodName, [System.Collections.IDictionary]$Arguments)
    Add-Call Invoke-CimMethod @{ InputObject = $InputObject.Name; MethodName = $MethodName; Arguments = $Arguments }
    return [pscustomobject]@{ ReturnValue = $machine.ChangeResult }
  }
  function New-TemporaryFile {
    [CmdletBinding()] param()
    Add-Call New-TemporaryFile $PSBoundParameters -IsModuleFunction
    return [System.IO.FileInfo]::new($machine.DownloadedFile)
  }
  function Get-Date {
    $machine.Now = $machine.Now + $machine.TimePerRead
    return $machine.Now
  }
  function Get-FileHash {
    [CmdletBinding()] param([string]$LiteralPath, [string]$Algorithm)
    Add-Call Get-FileHash $PSBoundParameters -IsModuleFunction
    if ($machine.Files.ContainsKey($LiteralPath)) { return [pscustomobject]@{ Hash = $machine.Files[$LiteralPath] } }
    $machine.HashedSize = [System.IO.FileInfo]::new($LiteralPath).Length
    $sha256 = $machine.DownloadedSha256
    if ($machine.SwappedSha256) { $machine.DownloadedSha256 = $machine.SwappedSha256 }
    return [pscustomobject]@{ Hash = $sha256 }
  }
  function Stop-Service { [CmdletBinding()] param([string]$Name, [switch]$NoWait) Add-Call Stop-Service $PSBoundParameters }
  function Start-Service { [CmdletBinding()] param([string]$Name) Add-Call Start-Service $PSBoundParameters }
  function Restart-Service { [CmdletBinding()] param([string]$Name) Add-Call Restart-Service $PSBoundParameters }
  function Get-Service {
    [CmdletBinding()] param([string]$Name)
    Add-Call Get-Service $PSBoundParameters
    $machine.ServiceChecks++
    $status = if ($machine.ServiceChecks -eq $machine.FailingCheckNumber) { 'Stopped' } else { 'Running' }
    return [pscustomobject]@{ Status = $status }
  }
  function New-Service {
    [CmdletBinding()] param([string]$Name, [string]$DisplayName, [string]$BinaryPathName, [string]$StartupType)
    Add-Call New-Service $PSBoundParameters
    return 'the new service'
  }
  function Wait-Process { [CmdletBinding()] param([int]$Id, [int]$Timeout) Add-Call Wait-Process $PSBoundParameters }
  function Start-Sleep { [CmdletBinding()] param([int]$Seconds) Add-Call Start-Sleep $PSBoundParameters }
  function Test-Path {
    [CmdletBinding()] param([string]$LiteralPath)
    if ($LiteralPath -eq $machine.AppearingFolder) {
      $machine.Folders[$LiteralPath] = $machine.AppearingPermissions
      return $false
    }
    return $machine.Folders.ContainsKey($LiteralPath) -or $machine.Files.ContainsKey($LiteralPath) -or [System.IO.File]::Exists($LiteralPath)
  }
  function New-Item {
    [CmdletBinding()] param([string]$Path, [string]$ItemType, [switch]$Force)
    Add-Call New-Item $PSBoundParameters
    if ($ItemType -eq 'Directory') {
      if (-not $machine.Folders.ContainsKey($Path)) { $machine.Folders[$Path] = New-InheritedPermissions }
      elseif (-not $Force) { throw "$Path already exists" }
    }
    return 'the new item'
  }
  function New-ItemProperty {
    [CmdletBinding()] param([string]$LiteralPath, [string]$Name, [string]$PropertyType, [object]$Value, [switch]$Force)
    Add-Call New-ItemProperty $PSBoundParameters
    return 'the new property'
  }
  function Get-Acl {
    [CmdletBinding()] param([string]$LiteralPath)
    if ($machine.Folders.ContainsKey($LiteralPath)) { return $machine.Folders[$LiteralPath] }
    if ($machine.FilePermissions.ContainsKey($LiteralPath)) { return $machine.FilePermissions[$LiteralPath] }
    Write-Error "$LiteralPath does not exist"
  }
  function Copy-Item {
    [CmdletBinding()] param([string]$LiteralPath, [string]$Destination, [switch]$Force)
    Add-Call Copy-Item $PSBoundParameters
    $machine.Files[$Destination] = $machine.DownloadedSha256
    $machine.FilePermissions[$Destination] = New-InheritedPermissions
  }
  function Move-Item {
    [CmdletBinding()] param([string]$LiteralPath, [string]$Destination, [switch]$Force)
    Add-Call Move-Item $PSBoundParameters
    $machine.Files.Remove($LiteralPath)
  }
  function Remove-Item {
    [CmdletBinding()] param([string]$LiteralPath, [switch]$Force)
    Add-Call Remove-Item $PSBoundParameters
    if ($machine.Files.ContainsKey($LiteralPath)) { $machine.Files.Remove($LiteralPath) } else { [System.IO.File]::Delete($LiteralPath) }
  }
  function Remove-NetFirewallRule {
    [CmdletBinding()] param([string]$Name)
    Add-Call Remove-NetFirewallRule $PSBoundParameters -IsModuleFunction
  }
  function New-NetFirewallRule {
    [CmdletBinding()] param(
      [string]$Name, [string]$DisplayName, [string]$Direction, [string]$Action, [string]$Profile, [string]$Protocol, [string]$LocalPort, [string]$RemoteAddress)
    Add-Call New-NetFirewallRule $PSBoundParameters -IsModuleFunction
    return 'the new rule'
  }
  # Programs, which get their arguments as they are and have an exit code.
  function Invoke-ServiceController {
    $machine.Calls.Add("sc.exe $args")
    $global:LASTEXITCODE = $machine.ServiceControllerExitCode
    'what sc.exe wrote'
  }
  # As Windows does, it maps the entry for the owner to whoever owns the folder
  # when the inherited ones are worked out.
  function Invoke-PermissionTool {
    $call = "icacls.exe $args"
    $machine.Calls.Add($call)
    $isFailing = $call -eq $machine.FailingPermissionChange
    if (-not $isFailing -and $call -ne $machine.SilentPermissionChange) {
      $permissions = Get-Acl -LiteralPath $args[0]
      if ($args[1] -eq '/setowner') { $permissions.Owner = $args[2].TrimStart('*') }
      if ($args[1] -eq '/reset') {
        $inheritedPermissions = if ($args[0] -eq $stateFile) { New-StateFilePermissions -Owner $permissions.Owner } else { New-InheritedPermissions -Owner $permissions.Owner }
        $permissions.AreAccessRulesProtected = $false
        $permissions.Rules = $inheritedPermissions.Rules
      }
    }
    $global:LASTEXITCODE = if ($isFailing) { 5 } else { 0 }
    'what icacls.exe wrote'
  }
  function Invoke-Agent {
    $machine.Calls.Add("elohim-agent.exe $args")
    $machine.AgentEnvironment = '{0} {1}' -f $env:ELOHIM_AGENT_HUB_PIN, $env:ELOHIM_AGENT_TOKEN
    if ($machine.IsAgentBlocked) { throw 'Operation did not complete successfully because the file contains a virus' }
    # A token that the agent has used already leaves its file as it is.
    if (-not $machine.FilePermissions.ContainsKey($stateFile)) { $machine.FilePermissions[$stateFile] = New-StateFilePermissions }
    $global:LASTEXITCODE = $machine.EnrollExitCode
    'what the agent wrote'
  }
  Set-Alias -Name 'C:\Windows\System32\sc.exe' -Value Invoke-ServiceController
  Set-Alias -Name 'C:\Windows\System32\icacls.exe' -Value Invoke-PermissionTool
  Set-Alias -Name $binary -Value Invoke-Agent

  # Nothing below runs unless everything the installer uses is either one of
  # these or has a stand-in above.
  $harmlessCommands = 'Out-Null', 'New-Object', 'Write-Information', 'Write-Warning', 'Enter-Step', 'Get-AllowedServer', 'Save-Download', 'Save-Content', 'Assert-LockedFolder', 'Protect-Path'
  $harmlessTypes = 'string', 'int', 'Version', 'System.DateTime', 'System.StringComparison', 'System.IO.File', 'System.IO.Stream', 'System.Net.ServicePointManager',
    'System.Net.SecurityProtocolType', 'System.Security.Principal.SecurityIdentifier', 'System.Security.Principal.WindowsBuiltInRole'
  Assert-StandIn -Script $installer -HarmlessCommands $harmlessCommands -HarmlessTypes $harmlessTypes -StandInTypes $fakeTypes `
    -CalledVariables '$binary', '$serviceController', '$permissionTool'

  function Invoke-Installer { return , (Invoke-Script -Script $installer) }

  # The folders as an earlier install left them. The state folder has the
  # permissions it was created with, which Windows may list in another order,
  # here with LocalSystem as the owner, which is accepted too.
  function Add-InstalledFolders {
    $machine.Folders[$binaryFolder] = New-InheritedPermissions
    $machine.Folders[$stateFolder] = [FakePermissions]@{
      Owner = 'S-1-5-18'
      AreAccessRulesProtected = $true
      Rules = @(foreach ($holder in 'S-1-5-32-544', 'S-1-5-18') { [FakePermissions]::NewRule($holder, 'FullControl', $false) })
    }
  }
  # What a folder in Program Files gets unless it's told otherwise, as GitHub's
  # Windows machine showed it: full access for its owner, which is the account
  # that creates it, and all users and application packages (S-1-15-2) may read
  # and run what is in it. A file gets the same, without the entries that are
  # only for what is created in a folder.
  function New-InheritedPermissions {
    param([string]$Owner = $installingAccount)
    return [FakePermissions]@{
      Owner = $Owner
      Rules = @(
        if ($Owner -ne 'S-1-5-32-544') { [FakePermissions]::NewRule($Owner, 'FullControl', $true) }
        foreach ($holder in $trustedInstaller, 'S-1-5-18', 'S-1-5-32-544') {
          [FakePermissions]::NewRule($holder, 'FullControl', $true)
          [FakePermissions]::NewPassedOnRule($holder, 0x10000000)
        }
        # CREATOR OWNER.
        [FakePermissions]::NewPassedOnRule('S-1-3-0', 0x10000000)
        foreach ($holder in 'S-1-5-32-545', 'S-1-15-2-1', 'S-1-15-2-2') {
          [FakePermissions]::NewRule($holder, 'ReadAndExecute, Synchronize', $true)
          [FakePermissions]::NewPassedOnRule($holder, 0xa0000000)
        }
      )
    }
  }
  # What a file in the state folder gets.
  function New-StateFilePermissions {
    param([string]$Owner = $installingAccount)
    return [FakePermissions]@{
      Owner = $Owner
      Rules = @(foreach ($holder in 'S-1-5-18', 'S-1-5-32-544') { [FakePermissions]::NewRule($holder, 'FullControl', $true) })
    }
  }

  # The program's folder has only what it inherits, and nothing for the account
  # that ran the installer.
  function Assert-ProgramFolder {
    $permissions = $machine.Folders[$binaryFolder]
    $permissions.Owner | Should -Be 'S-1-5-32-544'
    $permissions.AreAccessRulesProtected | Should -BeFalse
    $permissions.Rules | Where-Object { -not $_.IsInherited } | Should -BeNullOrEmpty
    $permissions.Rules.IdentityReference.Value | Sort-Object -Unique |
      Should -Be (@('S-1-5-18', 'S-1-5-32-544', 'S-1-5-32-545', 'S-1-3-0', 'S-1-15-2-1', 'S-1-15-2-2', $trustedInstaller) | Sort-Object)
  }

  # The calls that every install makes, up to the first that changes anything.
  $callsUntilHash = @(
    'Get-CimInstance -ClassName <Win32_OperatingSystem>'
    'New-TemporaryFile -ErrorAction <Stop>'
    'Get-FileHash -Algorithm <SHA256> -ErrorAction <Stop> -LiteralPath <TEMPORARY>'
  )
  $retryLines = @(
    'WARNING: elohim: once the cause is fixed, paste the whole bundle again.'
    'WARNING: elohim: its token works for 15 minutes; after that, get a new one in Elohim.'
  )
  function Get-ExpectedCalls {
    param([string[]]$Calls)
    foreach ($call in $Calls) { $call.Replace('TEMPORARY', $machine.DownloadedFile) }
  }
}

AfterAll {
  foreach ($typeName in $fakeTypes.Keys) { [void]$typeAccelerators::Remove($typeName) }
}

Describe 'the Windows installer' {
  BeforeEach {
    # Not set, so that an installer that used them would fail.
    $env:ProgramFiles = $null
    $env:SystemRoot = $null
    $env:PROCESSOR_ARCHITECTURE = 'AMD64'
    $env:ELOHIM_AGENT_HUB_PIN = $null
    $env:ELOHIM_AGENT_TOKEN = $null
    [System.Net.ServicePointManager]::SecurityProtocol = 0
    [FakeIdentity]::IsAdministrator = $true
    [FakeEnvironment]::ProgramFiles = 'C:\Program Files'
    [FakeRequest]::Last = $null
    [FakeRequest]::All = [System.Collections.Generic.List[object]]::new()
    [FakeRequest]::Redirects = @{}
    [FakeRequest]::StatusCodes = @{}
    [FakeRequest]::ContentSize = 100000
    [FakeRequest]::Failure = ''
    [FakeRequest]::AnswerTime = [timespan]::Zero
    # A supported machine that never had an agent, and how it answers.
    $machine = @{
      Calls = [System.Collections.Generic.List[string]]::new()
      FailingCall = ''
      # Windows PowerShell's, not that of the PowerShell that runs these tests.
      PowerShellEdition = 'Desktop'
      WindowsVersion = '10.0.14393'
      Service = $null
      ChangeResult = 0
      DownloadedFile = Join-Path $TestDrive 'downloaded.tmp'
      DownloadedSha256 = $agentSha256.ToUpperInvariant()
      # What the downloaded file is swapped for once it has been checked.
      SwappedSha256 = ''
      HashedSize = 0
      Now = [datetime]::new(2026, 12, 19)
      TimePerRead = [timespan]::Zero
      ServiceChecks = 0
      # Which of the installer's checks finds the service stopped, 0 for none.
      FailingCheckNumber = 0
      # By path: the permissions of the folders in Program Files.
      Folders = @{}
      # A folder that someone makes just after the installer looked for it.
      AppearingFolder = ''
      AppearingPermissions = $null
      # By path: the SHA-256 of what is in Program Files and not in place yet.
      Files = @{}
      # By path: the permissions of the files in Program Files.
      FilePermissions = @{}
      ServiceControllerExitCode = 0
      # The call of icacls.exe that fails, '' for none.
      FailingPermissionChange = ''
      # The one that changes nothing and ends with 0 all the same, '' for none.
      SilentPermissionChange = ''
      EnrollExitCode = 0
      IsAgentBlocked = $false
      AgentEnvironment = ''
    }
    [FakeDirectory]::Machine = $machine
    $runningService = [pscustomobject]@{ Name = 'elohim-agent'; State = 'Running'; ProcessId = 4321 }
  }

  Context 'what it is made of' {
    It 'does nothing when only a part of it is pasted' {
      Get-RunnablePart -Script $installer | Should -BeNullOrEmpty
    }
  }

  It 'AC-10, AC-11: installs the agent on a machine without one' {
    $output = Invoke-Installer

    # The state folder is there, and locked, before enroll writes a secret.
    $machine.Calls | Should -Be (Get-ExpectedCalls ($callsUntilHash + @(
          "Get-CimInstance -ClassName <Win32_Service> -Filter <Name = 'elohim-agent'>"
          'New-Item -Force -ItemType <Directory> -Path <C:\Program Files\Elohim>'
          "icacls.exe $binaryFolder /setowner *S-1-5-32-544 /l"
          "icacls.exe $binaryFolder /reset /l"
          'CreateDirectory C:\Program Files\Elohim\state'
          "Copy-Item -Destination <$binary.new> -Force -LiteralPath <TEMPORARY>"
          "icacls.exe $binary.new /setowner *S-1-5-32-544 /l"
          "icacls.exe $binary.new /reset /l"
          "Get-FileHash -Algorithm <SHA256> -ErrorAction <Stop> -LiteralPath <$binary.new>"
          "Move-Item -Destination <$binary> -Force -LiteralPath <$binary.new>"
          'New-Service -BinaryPathName <"C:\Program Files\Elohim\elohim-agent.exe" run --state-dir "C:\Program Files\Elohim\state" --listen :7475> -DisplayName <Elohim agent> -Name <elohim-agent> -StartupType <Automatic>'
          'sc.exe failure elohim-agent reset= 86400 actions= restart/5000/restart/5000/restart/60000'
          'New-Item -Force -Path <HKLM:\SYSTEM\CurrentControlSet\Services\EventLog\Application\elohim-agent>'
          'New-ItemProperty -Force -LiteralPath <HKLM:\SYSTEM\CurrentControlSet\Services\EventLog\Application\elohim-agent> -Name <EventMessageFile> -PropertyType <ExpandString> -Value <%SystemRoot%\System32\EventCreate.exe>'
          'Remove-NetFirewallRule -ErrorAction <SilentlyContinue> -Name <elohim-agent>'
          'New-NetFirewallRule -Action <Allow> -Direction <Inbound> -DisplayName <Elohim agent> -ErrorAction <Stop> -LocalPort <7475> -Name <elohim-agent> -Profile <Any> -Protocol <TCP> -RemoteAddress <192.0.2.10>'
          'elohim-agent.exe enroll --state-dir C:\Program Files\Elohim\state'
          "icacls.exe $stateFolder\agent-state.json /setowner *S-1-5-32-544 /l"
          "icacls.exe $stateFolder\agent-state.json /reset /l"
          'Restart-Service -Name <elohim-agent>'
          ('Start-Sleep -Seconds <1>', 'Get-Service -Name <elohim-agent>') * 5
          'Remove-Item -ErrorAction <Continue> -Force -LiteralPath <TEMPORARY>'
        ) | ForEach-Object { $_ }))
    $output | Should -Be @(
      'elohim: checking this machine'
      "elohim: downloading $agentUrl"
      'elohim: reading the downloaded file'
      'elohim: checking the downloaded file'
      'elohim: stopping the agent, if it is running'
      'elohim: preparing C:\Program Files\Elohim\state'
      'elohim: copying the agent to C:\Program Files\Elohim'
      'elohim: checking the copied file'
      "elohim: installing $binary"
      'elohim: setting up the service'
      'elohim: letting 192.0.2.10 in on TCP port 7475'
      'elohim: enrolling the agent'
      'what the agent wrote'
      'elohim: starting the service'
      'elohim: checking that the service stays running'
      'elohim: done. The agent is running. Elohim connects to it within about a minute and enrolls it.'
      "elohim: if it doesn't, another firewall rule or a policy may keep 192.0.2.10 out on TCP port 7475."
    )
    [FakeRequest]::Last.Url | Should -Be $agentUrl
    $machine.HashedSize | Should -Be 100000
    Test-Path -LiteralPath $machine.DownloadedFile | Should -BeFalse
    $permissions = $machine.Folders[$stateFolder]
    $permissions.Owner | Should -Be 'S-1-5-32-544'
    $permissions.AreAccessRulesProtected | Should -BeTrue
    $permissions.Rules | ForEach-Object { '{0} {1}' -f $_.IdentityReference.Value, $_.FileSystemRights } | Should -Be 'S-1-5-18 FullControl', 'S-1-5-32-544 FullControl'
    Assert-ProgramFolder
  }

  It 'AC-10, AC-11: replaces the binary, the service settings and the rule of an agent that is there' {
    $machine.Service = $runningService
    Add-InstalledFolders

    $output = Invoke-Installer

    $machine.Calls | Should -Be (Get-ExpectedCalls ($callsUntilHash + @(
          "Get-CimInstance -ClassName <Win32_Service> -Filter <Name = 'elohim-agent'>"
          'Stop-Service -Name <elohim-agent> -NoWait'
          'Wait-Process -ErrorAction <SilentlyContinue> -Id <4321> -Timeout <30>'
          'New-Item -Force -ItemType <Directory> -Path <C:\Program Files\Elohim>'
          "icacls.exe $binaryFolder /setowner *S-1-5-32-544 /l"
          "icacls.exe $binaryFolder /reset /l"
          "Copy-Item -Destination <$binary.new> -Force -LiteralPath <TEMPORARY>"
          "icacls.exe $binary.new /setowner *S-1-5-32-544 /l"
          "icacls.exe $binary.new /reset /l"
          "Get-FileHash -Algorithm <SHA256> -ErrorAction <Stop> -LiteralPath <$binary.new>"
          "Move-Item -Destination <$binary> -Force -LiteralPath <$binary.new>"
          'Invoke-CimMethod -Arguments <DisplayName=<Elohim agent> PathName=<"C:\Program Files\Elohim\elohim-agent.exe" run --state-dir "C:\Program Files\Elohim\state" --listen :7475> StartMode=<Automatic> StartName=<LocalSystem> StartPassword=<>> -InputObject <elohim-agent> -MethodName <Change>'
          'sc.exe failure elohim-agent reset= 86400 actions= restart/5000/restart/5000/restart/60000'
          'New-Item -Force -Path <HKLM:\SYSTEM\CurrentControlSet\Services\EventLog\Application\elohim-agent>'
          'New-ItemProperty -Force -LiteralPath <HKLM:\SYSTEM\CurrentControlSet\Services\EventLog\Application\elohim-agent> -Name <EventMessageFile> -PropertyType <ExpandString> -Value <%SystemRoot%\System32\EventCreate.exe>'
          'Remove-NetFirewallRule -ErrorAction <SilentlyContinue> -Name <elohim-agent>'
          'New-NetFirewallRule -Action <Allow> -Direction <Inbound> -DisplayName <Elohim agent> -ErrorAction <Stop> -LocalPort <7475> -Name <elohim-agent> -Profile <Any> -Protocol <TCP> -RemoteAddress <192.0.2.10>'
          'elohim-agent.exe enroll --state-dir C:\Program Files\Elohim\state'
          "icacls.exe $stateFolder\agent-state.json /setowner *S-1-5-32-544 /l"
          "icacls.exe $stateFolder\agent-state.json /reset /l"
          'Restart-Service -Name <elohim-agent>'
          ('Start-Sleep -Seconds <1>', 'Get-Service -Name <elohim-agent>') * 5
          'Remove-Item -ErrorAction <Continue> -Force -LiteralPath <TEMPORARY>'
        ) | ForEach-Object { $_ }))
    $output | Should -Contain 'elohim: done. The agent is running. Elohim connects to it within about a minute and enrolls it.'
  }

  It 'AC-10: leaves a service that has stopped alone until it starts it' {
    $runningService.State = 'Stopped'
    $machine.Service = $runningService
    $machine.EnrollExitCode = 1

    $output = Invoke-Installer

    $machine.Calls -join "`n" | Should -Not -BeLike '*Stop-Service*'
    $output -join "`n" | Should -BeLike '*FAILED while enrolling the agent.*'
    $machine.Calls -join "`n" | Should -Not -BeLike "*`nStart-Service*" -Because 'it was not running before'
  }

  It 'AC-10: changes nothing when the hash is another one' {
    $machine.Service = $runningService
    $machine.DownloadedSha256 = 'D' * 64

    $output = Invoke-Installer

    $machine.Calls | Should -Be (Get-ExpectedCalls ($callsUntilHash + 'Remove-Item -ErrorAction <Continue> -Force -LiteralPath <TEMPORARY>'))
    $output[-4..-1] | Should -Be (@(
        "WARNING: elohim: FAILED while checking the downloaded file. Its SHA-256 is $('D' * 64), but this release's is $agentSha256. It is not the agent, so it was not installed."
        'WARNING: elohim: nothing on this machine was changed.'
      ) + $retryLines)
  }

  It 'AC-10: keeps the old binary when the file is swapped between the first check and the copy' {
    $machine.Service = $runningService
    $machine.SwappedSha256 = 'E' * 64

    $output = Invoke-Installer

    $output -join "`n" | Should -BeLike "*WARNING: elohim: FAILED while checking the copied file. Its SHA-256 is $('E' * 64), but this release's is $agentSha256.*"
    $machine.Calls[-7..-1] | Should -Be (Get-ExpectedCalls @(
        "Copy-Item -Destination <$binary.new> -Force -LiteralPath <TEMPORARY>"
        "icacls.exe $binary.new /setowner *S-1-5-32-544 /l"
        "icacls.exe $binary.new /reset /l"
        "Get-FileHash -Algorithm <SHA256> -ErrorAction <Stop> -LiteralPath <$binary.new>"
        'Start-Service -ErrorAction <Continue> -Name <elohim-agent>'
        'Remove-Item -ErrorAction <Continue> -Force -LiteralPath <TEMPORARY>'
        "Remove-Item -ErrorAction <Continue> -Force -LiteralPath <$binary.new>"
      ))
  }

  It 'AC-10: gives the agent its token in its environment only, and removes it after' -ForEach @(
    @{ EnrollExitCode = 0 }
    @{ EnrollExitCode = 1 }
  ) {
    $machine.EnrollExitCode = $EnrollExitCode

    $output = Invoke-Installer

    $machine.AgentEnvironment | Should -Be "$hubPin $token"
    $env:ELOHIM_AGENT_HUB_PIN | Should -BeNullOrEmpty
    $env:ELOHIM_AGENT_TOKEN | Should -BeNullOrEmpty
    ($machine.Calls + $output) -join "`n" | Should -Not -BeLike "*$token*"
  }

  Context 'AC-10: what a machine must have' {
    It 'refuses <Name> before it downloads anything' -ForEach @(
      @{ Name = 'PowerShell 7'; Prepare = { $machine.PowerShellEdition = 'Core' }; Reason = 'This is PowerShell *. Open Windows PowerShell with "Run as administrator" and paste it there.' }
      @{ Name = '32-bit PowerShell'; Prepare = { $env:PROCESSOR_ARCHITECTURE = 'x86' }; Reason = 'This needs 64-bit PowerShell*' }
      @{ Name = 'an ARM processor'; Prepare = { $env:PROCESSOR_ARCHITECTURE = 'ARM64' }; Reason = 'This needs 64-bit PowerShell*' }
      @{ Name = 'Windows 8.1'; Prepare = { $machine.WindowsVersion = '6.3.9600' }; Reason = 'This needs Windows 10*' }
      @{ Name = 'a user without administrator rights'; Prepare = { [FakeIdentity]::IsAdministrator = $false }; Reason = 'This needs an administrator.*' }
      @{ Name = 'a Windows that does not know its Program Files folder'; Prepare = { [FakeEnvironment]::ProgramFiles = '' }; Reason = 'Windows did not say where its Program Files folder is.' }
    ) {
      & $Prepare

      $output = Invoke-Installer

      $output[1] | Should -BeLike "WARNING: elohim: FAILED while checking this machine. $Reason"
      $output[2..4] | Should -Be (@('WARNING: elohim: nothing on this machine was changed.') + $retryLines)
      $machine.Calls -join "`n" | Should -BeIn '', 'Get-CimInstance -ClassName <Win32_OperatingSystem>'
      [FakeRequest]::Last | Should -BeNullOrEmpty
    }

    It 'refuses Constrained Language Mode' {
      $warnings = @(Get-ConstrainedWarning -Script $installer)
      $warnings | Should -HaveCount 4
      $warnings[0] | Should -BeLike 'elohim: FAILED while checking this machine. PowerShell is in ConstrainedLanguage mode here*'
    }
  }

  Context 'AC-10: a state folder that is there already' {
    It 'is refused when <Problem>, without changing it or enrolling' -ForEach @(
      @{ Problem = 'an ordinary user owns it'; Reason = 'The owner of C:\Program Files\Elohim\state is S-1-5-21-1-2-3-1002,*'; Prepare = { $permissions.Owner = 'S-1-5-21-1-2-3-1002' } }
      @{ Problem = 'the administrator who runs this owns it'; Reason = 'The owner of C:\Program Files\Elohim\state is S-1-5-21-1-2-3-1001,*'; Prepare = { $permissions.Owner = 'S-1-5-21-1-2-3-1001' } }
      @{ Problem = 'it is not protected'; Reason = 'C:\Program Files\Elohim\state inherits permissions *'; Prepare = { $permissions.AreAccessRulesProtected = $false } }
      @{ Problem = 'it inherits a rule for users'; Reason = 'C:\Program Files\Elohim\state inherits permissions *'; Prepare = {
          $permissions.AreAccessRulesProtected = $false
          $permissions.Rules += [FakePermissions]::NewRule('S-1-5-32-545', 'ReadAndExecute', $true)
        }
      }
      @{ Problem = 'it has a rule for users'; Reason = 'The permissions of C:\Program Files\Elohim\state are not *Allow Write to S-1-5-32-545 *'; Prepare = { $permissions.Rules += [FakePermissions]::NewRule('S-1-5-32-545', 'Write', $false) } }
      @{ Problem = 'a rule for users takes the place of one of the two'; Reason = 'The permissions of C:\Program Files\Elohim\state are not *'; Prepare = { $permissions.Rules = $permissions.Rules[0], [FakePermissions]::NewRule('S-1-5-32-545', 'FullControl', $false) } }
      @{ Problem = 'LocalSystem may only read it'; Reason = 'The permissions of C:\Program Files\Elohim\state are not *'; Prepare = {
          $permissions.Rules = [FakePermissions]::NewRule('S-1-5-18', 'Read', $false), [FakePermissions]::NewRule('S-1-5-32-544', 'FullControl', $false)
        }
      }
      @{ Problem = 'its rules are not for what is in it'; Reason = 'The permissions of C:\Program Files\Elohim\state are not *'; Prepare = { $permissions.Rules[0].InheritanceFlags = [System.Security.AccessControl.InheritanceFlags]::None } }
      @{ Problem = 'its rules are only for what is in it'; Reason = 'The permissions of C:\Program Files\Elohim\state are not *'; Prepare = { $permissions.Rules[0].PropagationFlags = [System.Security.AccessControl.PropagationFlags]::InheritOnly } }
      @{ Problem = 'a rule denies instead of allows'; Reason = 'The permissions of C:\Program Files\Elohim\state are not *'; Prepare = { $permissions.Rules[0].AccessControlType = [System.Security.AccessControl.AccessControlType]::Deny } }
    ) {
      Add-InstalledFolders
      $permissions = $machine.Folders[$stateFolder]
      & $Prepare

      $output = Invoke-Installer

      $output[6] | Should -BeLike "WARNING: elohim: FAILED while preparing $stateFolder. $Reason*Find out why, then move it somewhere else."
      $output[7] | Should -Be 'WARNING: elohim: nothing on this machine was changed.'
      $machine.Calls | Should -Be (Get-ExpectedCalls ($callsUntilHash + @(
            "Get-CimInstance -ClassName <Win32_Service> -Filter <Name = 'elohim-agent'>"
            'Remove-Item -ErrorAction <Continue> -Force -LiteralPath <TEMPORARY>'
          )))
    }

    It 'is refused, too, when another administrator makes it just before the installer does' {
      $machine.AppearingFolder = $stateFolder
      $machine.AppearingPermissions = [FakePermissions]@{ Owner = 'S-1-5-21-1-2-3-1002'; AreAccessRulesProtected = $true }

      $output = Invoke-Installer

      $output -join "`n" | Should -BeLike "*FAILED while preparing $stateFolder. The owner of $stateFolder is S-1-5-21-1-2-3-1002,*"
      $output -join "`n" | Should -Not -BeLike '*nothing on this machine was changed*' -Because 'the installer can not tell who made it'
      $machine.Calls[-2] | Should -Be "CreateDirectory $stateFolder"
      $machine.Folders[$stateFolder].Owner | Should -Be 'S-1-5-21-1-2-3-1002'
    }
  }

  Context "AC-10 of m2/ci: the program's folder that is there already" {
    It 'is taken from the account that ran an earlier installer, and the state folder stays as it is' {
      Add-InstalledFolders
      $statePermissions = $machine.Folders[$stateFolder]
      $machine.Folders[$binaryFolder].Owner | Should -Be $installingAccount

      (Invoke-Installer)[-2] | Should -BeLike 'elohim: done.*'

      Assert-ProgramFolder
      $machine.Folders[$stateFolder] | Should -Be $statePermissions
      $machine.Calls -join "`n" | Should -Not -BeLike "*icacls.exe $stateFolder /*"
    }

    It 'gets the permissions of a new one, and the state folder in it' {
      $machine.Folders[$binaryFolder] = [FakePermissions]@{
        Owner = $installingAccount
        AreAccessRulesProtected = $true
        Rules = @([FakePermissions]::NewRule('S-1-5-32-545', 'FullControl', $false))
      }

      (Invoke-Installer)[-2] | Should -BeLike 'elohim: done.*'

      Assert-ProgramFolder
      $machine.Calls | Should -Contain "CreateDirectory $stateFolder"
    }
  }

  It 'AC-10: works in a session with strict mode on' {
    # As Invoke-Script runs every script in these tests.
    { Invoke-Script -Script '$ErrorActionPreference = "Stop"; $notSet' } | Should -Throw '*has not been set*'

    (Invoke-Installer)[-2] | Should -BeLike 'elohim: done. The agent is running.*'
  }

  It "AC-10: uses Windows' own folders when the environment names others" {
    foreach ($variableName in 'ProgramFiles', 'ProgramW6432', 'SystemRoot', 'windir') {
      Set-Item -LiteralPath "env:$variableName" -Value 'C:\Users\someone\planted'
    }
    try { $output = Invoke-Installer }
    finally { $env:ProgramW6432 = $env:windir = $null }

    $output[-2] | Should -BeLike 'elohim: done.*'
    ($machine.Calls + $output) -join "`n" | Should -Not -BeLike '*planted*'
    $machine.Folders.Keys | Sort-Object | Should -Be $binaryFolder, $stateFolder
  }

  Context 'AC-10: the download' {
    It 'limits how long it waits for the server, and ends the connection' {
      [void](Invoke-Installer)
      [FakeRequest]::Last.Timeout | Should -Be 30000
      [FakeRequest]::Last.ReadWriteTimeout | Should -Be 30000
      [FakeRequest]::Last.IsAborted | Should -BeTrue
    }

    It 'stops when <Name>' -ForEach @(
      @{ Name = 'the file is larger than 200 MiB'; Prepare = { [FakeRequest]::ContentSize = 1TB }; Reason = 'It is larger than 200 MiB, far more than the agent is.' }
      @{ Name = 'it takes longer than 10 minutes'; Prepare = { $machine.TimePerRead = [timespan]::FromMinutes(6) }; Reason = 'It took longer than 10 minutes.' }
      @{ Name = 'the server refuses'; Prepare = { [FakeRequest]::Failure = 'not found' }; Reason = 'not found' }
    ) {
      & $Prepare

      $output = Invoke-Installer

      $output[2..5] | Should -Be (@(
          "WARNING: elohim: FAILED while downloading $agentUrl. $Reason"
          'WARNING: elohim: nothing on this machine was changed.'
        ) + $retryLines)
      $machine.Calls[2] | Should -Be "Remove-Item -ErrorAction <Continue> -Force -LiteralPath <$($machine.DownloadedFile)>"
      [System.IO.File]::Exists($machine.DownloadedFile) | Should -BeFalse
      [FakeRequest]::Last.IsAborted | Should -BeTrue
    }

    It 'adds TLS 1.2 to a session that allows <AllowedProtocols>' -ForEach @(
      @{ AllowedProtocols = 'Tls'; ExpectedProtocols = 'Tls, Tls12' }
      @{ AllowedProtocols = 'SystemDefault'; ExpectedProtocols = 'SystemDefault' }
    ) {
      [System.Net.ServicePointManager]::SecurityProtocol = $AllowedProtocols
      [void](Invoke-Installer)
      [System.Net.ServicePointManager]::SecurityProtocol | Should -Be $ExpectedProtocols
    }
  }

  # The expected bundle allows example.com and release-assets.githubusercontent.com.
  Context 'AC-14 of m1/agent-update: a redirect' {
    It 'is followed <Name>' -ForEach @(
      @{ Name = 'to a listed server'; Locations = @('https://release-assets.githubusercontent.com/file?sig=secret') }
      @{ Name = 'to a path on the same server'; Locations = @('/assets/file'); FollowedUrls = @('https://example.com/assets/file') }
      @{ Name = 'to a path on the server that sent it'; Locations = 'https://release-assets.githubusercontent.com/first', '/second'
        FollowedUrls = 'https://release-assets.githubusercontent.com/first', 'https://release-assets.githubusercontent.com/second'
      }
      @{ Name = 'ten times'; Locations = 1..10 | ForEach-Object { "https://example.com/$_" } }
    ) {
      if (-not $_.ContainsKey('FollowedUrls')) { $FollowedUrls = $Locations }
      $url = $agentUrl
      foreach ($index in 0..($Locations.Count - 1)) {
        [FakeRequest]::Redirects[$url] = @($Locations[$index])
        $url = $FollowedUrls[$index]
      }

      (Invoke-Installer)[-2] | Should -BeLike 'elohim: done.*'

      [FakeRequest]::All.Url | Should -Be (@($agentUrl) + $FollowedUrls)
      $machine.HashedSize | Should -Be 100000
      # .NET allows two open ones to a server.
      [FakeRequest]::All | Where-Object { -not $_.IsAborted -or -not $_.IsClosed } | Should -BeNullOrEmpty
    }

    It 'is followed with the status code <_>' -ForEach 301, 302, 303, 307, 308 {
      [FakeRequest]::Redirects[$agentUrl] = @('https://example.com/file')
      [FakeRequest]::StatusCodes[$agentUrl] = $_
      (Invoke-Installer)[-2] | Should -BeLike 'elohim: done.*'
      [FakeRequest]::Last.Url | Should -Be 'https://example.com/file'
    }

    It 'is refused <Name>, before anything is sent there' -ForEach @(
      @{ Name = 'to another host'; Location = 'https://nas.example.com/file?sig=secret'; Server = 'nas.example.com' }
      @{ Name = 'to another port'; Location = 'https://example.com:8443/secret'; Server = 'example.com:8443' }
      @{ Name = 'to a name that begins like an allowed one'; Location = 'https://example.com.evil.example/secret'; Server = 'example.com.evil.example' }
      @{ Name = 'to a name that ends like an allowed one'; Location = 'https://evil-example.com/secret'; Server = 'evil-example.com' }
      @{ Name = 'to an allowed name in other case'; Location = 'https://Example.com/secret'; Server = 'Example.com' }
      @{ Name = 'to an allowed server with port 443'; Location = 'https://example.com:443/secret'; Server = 'example.com:443' }
      @{ Name = 'to an allowed name in the path'; Location = 'https://nas.example.com/https://example.com/secret'; Server = 'nas.example.com' }
      @{ Name = 'to HTTP'; Location = 'http://example.com/secret'; Server = 'example.com' }
      @{ Name = 'to a server without a scheme'; Location = '//nas.example.com/secret'; Server = 'nas.example.com' }
      @{ Name = 'to an IPv6 address'; Location = 'https://[2001:db8::1]:8443/secret'; Server = '[2001:db8::1]:8443' }
      @{ Name = 'with a user name'; Location = 'https://example.com@nas.example.com/secret' }
      @{ Name = 'with a user name for an allowed server'; Location = 'https://secret@example.com/file' }
      @{ Name = 'to a file'; Location = 'file:///C:/secret' }
      @{ Name = 'to a file on another machine'; Location = 'file://nas.example.com/secret' }
      @{ Name = 'to a path without a slash'; Location = 'secret/file' }
      @{ Name = 'with a control character in the path'; Location = "https://example.com/$([char]27)[31msecret"; Server = 'example.com' }
      @{ Name = 'with a control character in the name'; Location = "https://nas$([char]27)[31m.example.com/secret" }
      @{ Name = 'with a newline at the end'; Location = "https://example.com/secret`n"; Server = 'example.com' }
      @{ Name = 'with a space'; Location = 'https://example.com/secret file'; Server = 'example.com' }
      # An ASCII k to a comparison that ignores case.
      @{ Name = 'with a Kelvin sign'; Location = "https://example.com/$([char]0x212a)secret"; Server = 'example.com' }
      @{ Name = 'with an invisible character in the name'; Location = "https://exam$([char]0x200d)ple.com/secret" }
    ) {
      [FakeRequest]::Redirects[$agentUrl] = @($Location)
      if (-not $_.ContainsKey('Server')) { $Server = 'a URL without a proper server name' }

      $output = Invoke-Installer

      $output[2] | Should -BeExactly "WARNING: elohim: FAILED while downloading $agentUrl. Refused a redirect to $Server. Only HTTPS to the servers that Elohim allows is followed. If it is the right one, add it to Redirect servers in Elohim, under Settings, Agent distribution, and get a new bundle."
      $output[3] | Should -Be 'WARNING: elohim: nothing on this machine was changed.'
      $output -join "`n" | Should -Not -BeLike '*secret*'
      [FakeRequest]::All.Url | Should -Be @($agentUrl)
      [System.IO.File]::Exists($machine.DownloadedFile) | Should -BeFalse
    }

    It 'is refused when the second one leaves the list' {
      [FakeRequest]::Redirects[$agentUrl] = @('https://release-assets.githubusercontent.com/file')
      [FakeRequest]::Redirects['https://release-assets.githubusercontent.com/file'] = @('https://nas.example.com/file')
      (Invoke-Installer)[2] | Should -BeLike '* Refused a redirect to nas.example.com. *'
      [FakeRequest]::All.Url | Should -Be $agentUrl, 'https://release-assets.githubusercontent.com/file'
    }

    It 'is refused to any other server when the list is empty' {
      [FakeRequest]::Redirects[$agentUrl] = @('https://release-assets.githubusercontent.com/file')
      $installerWithoutList = $installer.Replace("'example.com release-assets.githubusercontent.com'", "'example.com'")
      $installerWithoutList | Should -Not -Be $installer
      (Invoke-Script -Script $installerWithoutList)[2] | Should -BeLike '* Refused a redirect to release-assets.githubusercontent.com. *'
      [FakeRequest]::All | Should -HaveCount 1
    }

    It 'is an ordinary failure <Name>' -ForEach @(
      @{ Name = 'without a Location'; Locations = $null }
      @{ Name = 'with an empty Location'; Locations = @('') }
      @{ Name = 'with two Locations'; Locations = 'https://example.com/file', 'https://nas.example.com/file' }
    ) {
      [FakeRequest]::Redirects[$agentUrl] = $Locations
      (Invoke-Installer)[2] | Should -Be "WARNING: elohim: FAILED while downloading $agentUrl. The server redirected the download, but not to exactly one URL."
      [FakeRequest]::All | Should -HaveCount 1
    }

    It 'is an ordinary failure the eleventh time' {
      [FakeRequest]::Redirects[$agentUrl] = @('https://example.com/1')
      foreach ($number in 1..11) { [FakeRequest]::Redirects["https://example.com/$number"] = @("https://example.com/$($number + 1)") }
      (Invoke-Installer)[2] | Should -Be "WARNING: elohim: FAILED while downloading $agentUrl. The server redirected the download more than 10 times."
      [FakeRequest]::Last.Url | Should -Be 'https://example.com/10'
    }

    It 'shares the one time limit with the download' {
      [FakeRequest]::AnswerTime = [timespan]::FromMinutes(6)
      [FakeRequest]::Redirects[$agentUrl] = @('https://example.com/file')
      (Invoke-Installer)[2] | Should -BeLike '* It took longer than 10 minutes.'
    }
  }

  Context 'AC-10, AC-11: a step that fails' {
    It 'stops at <Call>, says so and starts the old agent again' -ForEach @(
      @{ Call = 'Stop-Service'; Step = 'stopping the agent, if it is running' }
      @{ Call = 'New-Item -Force -ItemType <Directory>'; Step = 'preparing C:\Program Files\Elohim\state' }
      @{ Call = 'CreateDirectory'; Step = 'preparing C:\Program Files\Elohim\state' }
      @{ Call = 'Copy-Item'; Step = 'copying the agent to C:\Program Files\Elohim' }
      @{ Call = 'Get-FileHash -Algorithm <SHA256> -ErrorAction <Stop> -LiteralPath <C:'; Step = 'copying the agent to C:\Program Files\Elohim' }
      @{ Call = 'Move-Item'; Step = 'installing C:\Program Files\Elohim\elohim-agent.exe' }
      @{ Call = 'Invoke-CimMethod'; Step = 'setting up the service' }
      @{ Call = 'New-Item -Force -Path <HKLM:'; Step = 'setting up the service' }
      @{ Call = 'New-ItemProperty'; Step = 'setting up the service' }
      @{ Call = 'New-NetFirewallRule'; Step = 'letting 192.0.2.10 in on TCP port 7475' }
      @{ Call = 'Restart-Service'; Step = 'starting the service' }
    ) {
      $machine.Service = $runningService
      $machine.FailingCall = $Call

      $output = Invoke-Installer

      $output -join "`n" | Should -BeLike "*WARNING: elohim: FAILED while $Step. * failed*WARNING: elohim: starting the agent that was running before.*"
      $output -join "`n" | Should -Not -BeLike '*nothing on this machine was changed*'
      # What comes after the failure is only putting things back.
      $lastCalls = @($machine.Calls)
      while ($lastCalls[-1].StartsWith('Remove-Item')) { $lastCalls = $lastCalls[0..($lastCalls.Count - 2)] }
      $lastCalls[-1] | Should -Be 'Start-Service -ErrorAction <Continue> -Name <elohim-agent>'
      $lastCalls[-2] | Should -BeLike "$Call*"
      $machine.Files.Count | Should -Be 0
      [System.IO.File]::Exists($machine.DownloadedFile) | Should -BeFalse
    }

    It 'stops at <Call> on a machine without an agent' -ForEach @(
      @{ Call = 'New-TemporaryFile'; Step = "downloading $agentUrl" }
      @{ Call = 'Get-FileHash'; Step = 'reading the downloaded file' }
      @{ Call = 'CreateDirectory'; Step = 'preparing C:\Program Files\Elohim\state' }
      @{ Call = 'New-Service'; Step = 'setting up the service' }
      @{ Call = 'Restart-Service'; Step = 'starting the service' }
    ) {
      $machine.FailingCall = $Call
      $output = Invoke-Installer
      $output -join "`n" | Should -BeLike "*WARNING: elohim: FAILED while $Step*. * failed*"
      $machine.Calls -join "`n" | Should -Not -BeLike "*`nStart-Service*"
      @($machine.Calls | Where-Object { -not $_.StartsWith('Remove-Item') })[-1] | Should -BeLike "$Call*"
    }

    It 'says whether anything was changed when it fails at <Call> over an agent that has stopped' -ForEach @(
      @{ Call = 'Get-CimInstance -ClassName <Win32_Service>'; NothingChanged = $true }
      @{ Call = 'Copy-Item'; NothingChanged = $false }
    ) {
      $runningService.State = 'Stopped'
      $machine.Service = $runningService
      Add-InstalledFolders
      $machine.FailingCall = $Call

      $output = Invoke-Installer

      $output -join "`n" | Should -BeLike "*$($Call.Split(' ')[0]) failed*"
      $output -contains 'WARNING: elohim: nothing on this machine was changed.' | Should -Be $NothingChanged
    }

    It 'checks what <Name> answers' -ForEach @(
      @{ Name = 'Win32_Service.Change'; Prepare = { $machine.ChangeResult = 2 }; Want = '*FAILED while setting up the service. Windows refused to change it: Win32_Service.Change returned 2.*' }
      @{ Name = 'sc.exe'; Prepare = { $machine.ServiceControllerExitCode = 5 }; Want = '*FAILED while setting up the service. sc.exe failure ended with exit code 5: what sc.exe wrote*' }
      @{ Name = 'the agent'; Prepare = { $machine.EnrollExitCode = 1 }; Want = '*FAILED while enrolling the agent. elohim-agent enroll ended with exit code 1.*' }
    ) {
      $machine.Service = $runningService
      & $Prepare
      $output = Invoke-Installer
      $output -join "`n" | Should -BeLike $Want
      $machine.Calls | Should -Contain 'Start-Service -ErrorAction <Continue> -Name <elohim-agent>'
      $machine.Calls | Should -Not -Contain 'Restart-Service -Name <elohim-agent>'
    }

    It 'stops at icacls.exe <Change>, and starts the old agent again' -ForEach @(
      @{ Change = 'C:\Program Files\Elohim /setowner *S-1-5-32-544 /l'; Step = 'preparing C:\Program Files\Elohim\state' }
      @{ Change = 'C:\Program Files\Elohim /reset /l'; Step = 'preparing C:\Program Files\Elohim\state' }
      @{ Change = 'C:\Program Files\Elohim\elohim-agent.exe.new /setowner *S-1-5-32-544 /l'; Step = 'copying the agent to C:\Program Files\Elohim' }
      @{ Change = 'C:\Program Files\Elohim\elohim-agent.exe.new /reset /l'; Step = 'copying the agent to C:\Program Files\Elohim' }
      @{ Change = 'C:\Program Files\Elohim\state\agent-state.json /setowner *S-1-5-32-544 /l'; Step = 'enrolling the agent' }
      @{ Change = 'C:\Program Files\Elohim\state\agent-state.json /reset /l'; Step = 'enrolling the agent' }
    ) {
      $machine.Service = $runningService
      $machine.FailingPermissionChange = "icacls.exe $Change"
      $path, $option = $Change -split ' (?=/)' | Select-Object -First 2

      $output = Invoke-Installer

      $output -join "`n" | Should -BeLike "*WARNING: elohim: FAILED while $Step. icacls.exe $($option.Split(' ')[0]) for $path ended with exit code 5: what icacls.exe wrote*"
      $output -join "`n" | Should -Not -BeLike '*nothing on this machine was changed*'
      $machine.Calls | Where-Object { -not $_.StartsWith('Remove-Item') } | Select-Object -Last 2 |
        Should -Be "icacls.exe $Change", 'Start-Service -ErrorAction <Continue> -Name <elohim-agent>'
      $machine.Files.Count | Should -Be 0
    }

    # The state file has an entry that only a reset takes away. The others have
    # one anyway, for the account that ran the installer.
    It 'stops when icacls.exe <Change> says 0 and has changed nothing' -ForEach @(
      @{ Change = 'C:\Program Files\Elohim /setowner *S-1-5-32-544 /l'; Step = 'preparing C:\Program Files\Elohim\state' }
      @{ Change = 'C:\Program Files\Elohim /reset /l'; Step = 'preparing C:\Program Files\Elohim\state' }
      @{ Change = 'C:\Program Files\Elohim\elohim-agent.exe.new /setowner *S-1-5-32-544 /l'; Step = 'copying the agent to C:\Program Files\Elohim' }
      @{ Change = 'C:\Program Files\Elohim\elohim-agent.exe.new /reset /l'; Step = 'copying the agent to C:\Program Files\Elohim' }
      @{ Change = 'C:\Program Files\Elohim\state\agent-state.json /setowner *S-1-5-32-544 /l'; Step = 'enrolling the agent' }
      @{ Change = 'C:\Program Files\Elohim\state\agent-state.json /reset /l'; Step = 'enrolling the agent' }
    ) {
      $machine.Service = $runningService
      $machine.FilePermissions[$stateFile] = New-StateFilePermissions
      $machine.FilePermissions[$stateFile].Rules += [FakePermissions]::NewRule($installingAccount, 'Read', $false)
      $machine.SilentPermissionChange = "icacls.exe $Change"
      $path, $option = $Change -split ' (?=/)' | Select-Object -First 2
      $reason = if ($option -eq '/reset') { "Only administrators may change the agent or read its key, but $installingAccount has the rights * on $path." }
      else { "The owner of $path is still $installingAccount, not the Administrators group." }

      $output = Invoke-Installer

      $output -join "`n" | Should -BeLike "*WARNING: elohim: FAILED while $Step. $reason*"
      $machine.Calls | Where-Object { -not $_.StartsWith('Remove-Item') } | Select-Object -Last 2 |
        Should -Be "icacls.exe $path /reset /l", 'Start-Service -ErrorAction <Continue> -Name <elohim-agent>'
      $machine.Files.Count | Should -Be 0
    }

    It "stops when others than administrators may <Name> the program's folder after the reset" -ForEach @(
      @{ Name = 'create files in'; Rights = 0x2 }
      @{ Name = 'create folders in'; Rights = 0x4 }
      @{ Name = 'change the extended attributes of'; Rights = 0x10 }
      @{ Name = 'delete what is in'; Rights = 0x40 }
      @{ Name = 'change the attributes of'; Rights = 0x100 }
      @{ Name = 'delete'; Rights = 0x10000 }
      @{ Name = 'change the permissions of'; Rights = 0x40000 }
      @{ Name = 'change the owner of'; Rights = 0x80000 }
      @{ Name = 'by a general right do anything with'; Rights = 0x10000000 }
      @{ Name = 'by a general right write to'; Rights = 0x40000000 }
      # What .NET makes of a folder without an access list.
      @{ Name = 'do anything with'; Rights = -1 }
    ) {
      Add-InstalledFolders
      $machine.SilentPermissionChange = "icacls.exe $binaryFolder /reset /l"
      # For the folder itself, and only for what is created in it.
      foreach ($rule in [FakePermissions]::NewRule('S-1-1-0', [FakePermissions]::ToRights($Rights), $true), [FakePermissions]::NewPassedOnRule('S-1-1-0', $Rights)) {
        $machine.Folders[$binaryFolder] = New-InheritedPermissions -Owner 'S-1-5-32-544'
        $machine.Folders[$binaryFolder].Rules += $rule

        (Invoke-Installer) -join "`n" | Should -BeLike "*FAILED while preparing $stateFolder. Only administrators may change the agent or read its key, but S-1-1-0 has the rights * on $binaryFolder.*"
      }
    }

    It 'goes on when something is denied to others' {
      Add-InstalledFolders
      $machine.SilentPermissionChange = "icacls.exe $binaryFolder /reset /l"
      $rule = [FakePermissions]::NewRule('S-1-5-32-545', 'Write', $true)
      $rule.AccessControlType = [System.Security.AccessControl.AccessControlType]::Deny
      $machine.Folders[$binaryFolder] = New-InheritedPermissions -Owner 'S-1-5-32-544'
      $machine.Folders[$binaryFolder].Rules += $rule

      (Invoke-Installer)[-2] | Should -BeLike 'elohim: done.*'
    }

    It 'goes on when there is no firewall rule to remove' {
      $machine.FailingCall = 'Remove-NetFirewallRule'
      (Invoke-Installer)[-2] | Should -BeLike 'elohim: done.*'
    }

    It 'goes on when the process of the old agent has ended already' {
      $machine.Service = $runningService
      $machine.FailingCall = 'Wait-Process'
      (Invoke-Installer)[-2] | Should -BeLike 'elohim: done.*'
    }

    It 'names security software when the file <Name>' -ForEach @(
      @{ Name = "can't be read"; Prepare = { $machine.FailingCall = 'Get-FileHash' } }
      @{ Name = "can't be copied"; Prepare = { $machine.FailingCall = 'Copy-Item' } }
      @{ Name = "can't be run"; Prepare = { $machine.IsAgentBlocked = $true } }
    ) {
      & $Prepare
      Invoke-Installer | Where-Object { $_ -like 'WARNING: elohim: *security software may have blocked it*' } | Should -HaveCount 1
    }

    It 'says where the log is when the service <Name>' -ForEach @(
      @{ Name = "doesn't start"; Prepare = { $machine.FailingCall = 'Restart-Service' } }
      @{ Name = 'stops at the last check'; Prepare = { $machine.FailingCheckNumber = 5 } }
    ) {
      & $Prepare
      $output = Invoke-Installer
      $output -join "`n" | Should -BeLike '*FAILED while *'
      $output | Should -Contain "WARNING: elohim: The agent's log may say why: Get-WinEvent -FilterHashtable @{ LogName = 'Application'; ProviderName = 'elohim-agent' } -MaxEvents 20"
      $output -join "`n" | Should -Not -BeLike '*elohim: done.*'
    }
  }
}
