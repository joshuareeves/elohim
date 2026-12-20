& {
  # Removes the Elohim agent from this machine: what the installer made there,
  # and nothing else. Paste it into Windows PowerShell, opened with "Run as
  # administrator". Pasting it again is safe: what is gone already is skipped.
  # It's one block that ends on the last line, so half a paste does nothing.
  # The name of the service, the firewall rule and the source of log entries.
  $agentName = 'elohim-agent'
  $removal = @{ ServiceDeleted = $false; FolderContents = @() }
  # These don't reach the commands for the firewall, which Windows PowerShell
  # has as functions of a module: they get their own -ErrorAction.
  $ErrorActionPreference = 'Stop'
  $WarningPreference = 'Continue'
  function Write-Line {
    param([string]$Text)
    Write-Information "elohim: $Text" -InformationAction Continue
  }
  function Get-AgentService {
    Get-CimInstance -ClassName Win32_Service -Filter "Name = '$agentName'"
  }
  # Returns the processes that run exactly our program, not others of its name.
  function Get-AgentProcess {
    foreach ($process in Get-CimInstance -ClassName Win32_Process -Filter "Name = 'elohim-agent.exe'") {
      if ($process.ExecutablePath -eq $binary) { $process }
    }
  }
  # Runs a command that gets something, and returns $false only if it says that
  # this isn't there. Any other error is passed on.
  function Test-Gettable {
    param([scriptblock]$Command)
    try { & $Command | Out-Null }
    catch {
      if ($_.CategoryInfo.Category -ne 'ObjectNotFound') { throw }
      return $false
    }
    return $true
  }
  # Unlike Test-Path, this fails when Windows can't tell. A link is there
  # wherever it leads.
  function Test-FileOrFolder {
    param([string]$Path)
    try { [System.IO.File]::GetAttributes($Path) | Out-Null }
    catch [System.IO.FileNotFoundException], [System.IO.DirectoryNotFoundException] { return $false }
    return $true
  }
  # Returns where the link leads, in words that fit in a message.
  function Get-LinkTarget {
    param([string]$Link)
    # Windows PowerShell gives a list, which is empty for a kind of link that it
    # doesn't know.
    try { $target = @((Get-Item -LiteralPath $Link -Force).Target) -join ', ' } catch { $target = '' }
    if ($target) { $target } else { 'a folder that Windows PowerShell could not name' }
  }
  # Fails unless the link leads nowhere or to an empty folder. The agent's key
  # may be where it leads, and removing the link would hide that.
  function Assert-EmptyTarget {
    param([string]$Link)
    try {
      if ([System.IO.Directory]::GetFileSystemEntries($Link).Length -eq 0) { return }
      $finding = 'That folder is not empty'
    }
    catch [System.IO.FileNotFoundException], [System.IO.DirectoryNotFoundException] { return }
    catch { $finding = "That folder could not be read ($($_.Exception.Message))" }
    throw "This is a link to $(Get-LinkTarget -Link $Link). $finding, so the agent's key may be in there. Delete that folder, if you need nothing else in it, then paste this again."
  }
  # Returns There, Absent or Unknown for one of $installedParts.
  function Get-Presence {
    param([hashtable]$Part)
    try { if (& $Part.Find $Part) { return 'There' } else { return 'Absent' } }
    catch { $Part.Problem = $_.Exception.Message }
    return 'Unknown'
  }
  try {
    # First, because this mode refuses most of what follows.
    if ($ExecutionContext.SessionState.LanguageMode -ne 'FullLanguage') {
      throw "PowerShell is in $($ExecutionContext.SessionState.LanguageMode) mode here, by a policy of this machine, and can't remove the agent."
    }
    if ($PSVersionTable.PSEdition -ne 'Desktop') {
      throw "This is PowerShell $($PSVersionTable.PSVersion). Open Windows PowerShell with ""Run as administrator"" and paste it there."
    }
    if ($env:PROCESSOR_ARCHITECTURE -ne 'AMD64') {
      throw "This needs 64-bit PowerShell on an x64 processor, as the installer does, and this one is $env:PROCESSOR_ARCHITECTURE."
    }
    $identity = [System.Security.Principal.WindowsIdentity]::GetCurrent()
    $principal = [System.Security.Principal.WindowsPrincipal]$identity
    if (-not $principal.IsInRole([System.Security.Principal.WindowsBuiltInRole]::Administrator)) {
      throw 'This needs an administrator. Open Windows PowerShell with "Run as administrator" and paste it there.'
    }
    # Not from $env:ProgramFiles, which any program this administrator runs can
    # override for later sessions: this would then delete somewhere else.
    $programFiles = [System.Environment]::GetFolderPath('ProgramFiles')
    if (-not $programFiles) { throw 'Windows did not say where its Program Files folder is.' }
  } catch {
    Write-Warning "elohim: $($_.Exception.Message)"
    Write-Warning 'elohim: nothing was removed.'
    return
  }
  $binaryFolder = "$programFiles\Elohim"
  $binary = "$binaryFolder\elohim-agent.exe"
  $stateFolder = "$binaryFolder\state"
  $eventSource = "HKLM:\SYSTEM\CurrentControlSet\Services\EventLog\Application\$agentName"
  # What to remove, in this order: how to find it, which is also how to see
  # that it's gone, how to remove it, and a hint for when it stays after that.
  $installedParts = @(
    @{
      Name = "the service $agentName"
      Find = { [bool](Get-AgentService) }
      Remove = {
        $answer = Invoke-CimMethod -InputObject (Get-AgentService) -MethodName Delete
        # 16: it's being removed already.
        if ($answer.ReturnValue -notin 0, 16) { throw "Windows refused to remove it: Win32_Service.Delete returned $($answer.ReturnValue)." }
        $removal.ServiceDeleted = $true
      }
      Hint = 'Windows keeps it until its process has ended and no program has it open. Close the Services window, or restart Windows.'
    }
    @{
      Name = "the agent's process"
      Find = { [bool](Get-AgentProcess) }
      Remove = {
        if (-not $removal.ServiceDeleted -and (Get-AgentService)) { throw 'It was not ended, because Windows would start it again as long as the service is there.' }
        foreach ($process in Get-AgentProcess) { Stop-Process -Id $process.ProcessId -Force }
      }
    }
    @{
      Name = "the firewall rule $agentName"
      Find = { Test-Gettable { Get-NetFirewallRule -Name $agentName -ErrorAction Stop } }
      Remove = { Remove-NetFirewallRule -Name $agentName -ErrorAction Stop }
    }
    @{
      Name = "the source $agentName of the Application log"
      Find = { Test-Gettable { Get-Item -LiteralPath $eventSource } }
      Remove = { Remove-Item -LiteralPath $eventSource -Recurse }
    }
    @{
      Name = $stateFolder
      Find = { Test-FileOrFolder -Path $stateFolder }
      # It removes links in the folder, and doesn't go through them.
      Remove = {
        param([hashtable]$Part)
        $isLink = [bool]([System.IO.File]::GetAttributes($stateFolder) -band [System.IO.FileAttributes]::ReparsePoint)
        if ($isLink) {
          Assert-EmptyTarget -Link $stateFolder
          # An empty folder can be where a disk is mounted at other times.
          $Part.RemarkWhenGone = "$stateFolder led to $(Get-LinkTarget -Link $stateFolder). The agent's key may still be there, if that is on a disk that isn't connected now."
        }
        [System.IO.Directory]::Delete($stateFolder, -not $isLink)
      }
    }
    # The program, and what an interrupted install or update leaves beside it.
    foreach ($file in $binary, "$binary.new", "$binary.old") {
      @{
        Name = $file
        Find = { param([hashtable]$Part) Test-FileOrFolder -Path $Part.Name }
        Remove = { param([hashtable]$Part) [System.IO.File]::Delete($Part.Name) }
      }
    }
    @{
      Name = $binaryFolder
      # With anything in it, it isn't ours to remove.
      Find = {
        $removal.FolderContents = @()
        if (-not (Test-FileOrFolder -Path $binaryFolder)) { return $false }
        $removal.FolderContents = [System.IO.Directory]::GetFileSystemEntries($binaryFolder)
        $removal.FolderContents.Length -eq 0
      }
      # Without $true it fails on a folder that isn't empty.
      Remove = { [System.IO.Directory]::Delete($binaryFolder) }
    }
  )
  # Before the stop, which ends the process, and with it a service that someone
  # deleted while it ran.
  foreach ($part in $installedParts) {
    $part.Problem = 'It was not there at first.'
    $part.WasFound = (Get-Presence -Part $part) -eq 'There'
  }
  try {
    $service = Get-AgentService
    if ($service -and $service.State -ne 'Stopped') {
      Write-Line "stopping the service $agentName"
      # Without -NoWait it can wait forever.
      Stop-Service -Name $agentName -NoWait
      # The error ignored here is that the process is gone already. If it's
      # still there after this, it's ended below.
      Wait-Process -Id $service.ProcessId -Timeout 30 -ErrorAction SilentlyContinue
    }
  } catch { Write-Warning "elohim: the service $agentName could not be stopped: $($_.Exception.Message)" }
  # Once for everything in turn, and then again for what is still there:
  # Windows keeps a deleted service until its process has ended, and virus
  # scanners hold files for a moment.
  for ($attempt = 1; $attempt -le 5; $attempt++) {
    if ($attempt -gt 1) { Start-Sleep -Seconds 1 }
    $isAnythingLeft = $false
    foreach ($part in $installedParts) {
      if ((Get-Presence -Part $part) -ne 'There') { continue }
      $part.WasFound = $true
      try {
        & $part.Remove $part
        # Not $part.Hint, an error in strict mode where there is none.
        $part.Problem = "Windows reported no error. $($part['Hint'])".TrimEnd()
      } catch { $part.Problem = $_.Exception.Message }
      if ((Get-Presence -Part $part) -ne 'Absent') { $isAnythingLeft = $true }
    }
    if (-not $isAnythingLeft) { break }
  }
  # What is there now is what is left, whatever the steps above said.
  $leftovers = @(foreach ($part in $installedParts) {
    $presence = Get-Presence -Part $part
    if ($presence -eq 'There') { "$($part.Name). $($part.Problem)" }
    elseif ($presence -eq 'Unknown') { "perhaps $($part.Name), which could not be looked up. $($part.Problem)" }
    elseif ($part.Name -eq $binaryFolder -and $removal.FolderContents) {
      Write-Line "$binaryFolder stays, because it isn't empty: $($removal.FolderContents -join ', ')"
    }
    elseif ($part.WasFound) {
      Write-Line "removed $($part.Name)"
      if ($part['RemarkWhenGone']) { Write-Line $part.RemarkWhenGone }
    }
    else { Write-Line "not there: $($part.Name)" }
  })
  if ($leftovers) {
    Write-Warning 'elohim: NOT everything was removed. What is left:'
    foreach ($leftover in $leftovers) { Write-Warning "elohim: $leftover" }
    Write-Warning 'elohim: once the cause is gone, paste this again.'
  } elseif ($installedParts.WasFound -contains $true) {
    Write-Line 'done. The agent is removed. Elohim goes on listing the machine, as down.'
  } else {
    Write-Line 'there was nothing to remove. An agent in Docker is removed with "docker compose down --volumes --rmi all", beside its compose.yaml, and then "docker image prune --all --force --filter label=elohim.component=agent".'
  }
}
