# Prints, as JSON, everything of Elohim's agent that is on this Windows machine,
# and what has to do with either of two TCP ports. For the test of the real
# installation (installation_windows_test.go). It only reads, and it shares nothing
# with the installer, whose mistakes it would otherwise repeat.
param([int]$FirstPort, [int]$SecondPort)
# Not every command sees this one: those for the firewall and for connections get
# their own -ErrorAction. Any error ends the script, since a part that couldn't be
# read would look like one that isn't there.
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
$testPorts = $FirstPort, $SecondPort
# Whether a firewall rule's port is, or its range of ports holds, one of the two.
function Test-Port {
  param([string]$Port)
  foreach ($testPort in $testPorts) {
    if ($Port -eq "$testPort") { return $true }
    if ($Port -match '^(\d+)-(\d+)$' -and [int]$Matches[1] -le $testPort -and $testPort -le [int]$Matches[2]) { return $true }
  }
  return $false
}
# The access list with accounts as identifiers and rights as numbers: the names of
# both depend on Windows' language or leave something out.
function Get-Access {
  param([string]$Path)
  $permissions = Get-Acl -LiteralPath $Path
  $identifierType = [System.Security.Principal.SecurityIdentifier]
  @{
    Owner = $permissions.GetOwner($identifierType).Value
    IsProtected = $permissions.AreAccessRulesProtected
    Entries = @(foreach ($rule in $permissions.GetAccessRules($true, $true, $identifierType)) {
      @{
        Holder = $rule.IdentityReference.Value
        IsAllowed = $rule.AccessControlType -eq [System.Security.AccessControl.AccessControlType]::Allow
        Rights = [int]$rule.FileSystemRights
        Inheritance = [int]$rule.InheritanceFlags
        Propagation = [int]$rule.PropagationFlags
      }
    })
  }
}
$folder = "$([System.Environment]::GetFolderPath('ProgramFiles'))\Elohim"
$files = @()
if (Test-Path -LiteralPath $folder) {
  $files = @(foreach ($file in @(Get-Item -LiteralPath $folder -Force) + @(Get-ChildItem -LiteralPath $folder -Recurse -Force)) {
    $sha256 = ''
    if (-not $file.PSIsContainer) { $sha256 = (Get-FileHash -LiteralPath $file.FullName -Algorithm SHA256 -ErrorAction Stop).Hash.ToLowerInvariant() }
    @{ Path = $file.FullName; Sha256 = $sha256; ChangedAt = $file.LastWriteTimeUtc.ToString('o'); Access = Get-Access -Path $file.FullName }
  })
}
$services = @(foreach ($service in Get-CimInstance -ClassName Win32_Service) {
  if ("$($service.Name) $($service.DisplayName) $($service.PathName)" -notmatch 'elohim') { continue }
  @{
    Name = $service.Name; State = $service.State; StartMode = $service.StartMode; Account = $service.StartName
    Command = $service.PathName; ProcessId = $service.ProcessId
  }
})
$processes = @(foreach ($process in Get-CimInstance -ClassName Win32_Process) {
  if ($process.Name -notlike 'elohim-agent*' -and "$($process.ExecutablePath)" -notlike "$folder\*") { continue }
  @{ Id = $process.ProcessId; Program = "$($process.ExecutablePath)" }
})
$listeners = @(foreach ($connection in Get-NetTCPConnection -State Listen -ErrorAction Stop) {
  if (-not (Test-Port -Port $connection.LocalPort)) { continue }
  @{ Address = $connection.LocalAddress; Port = $connection.LocalPort; ProcessId = $connection.OwningProcess }
})
# By its unique name, since a rule can be found in both ways.
$matchingRules = @{}
foreach ($rule in Get-NetFirewallRule -ErrorAction Stop) {
  if ("$($rule.Name) $($rule.DisplayName) $($rule.DisplayGroup) $($rule.Description)" -match 'elohim') { $matchingRules[$rule.Name] = $rule }
}
foreach ($portFilter in Get-NetFirewallPortFilter -ErrorAction Stop) {
  $hasPort = $false
  foreach ($port in $portFilter.LocalPort) { if (Test-Port -Port $port) { $hasPort = $true } }
  if (-not $hasPort) { continue }
  foreach ($rule in Get-NetFirewallRule -AssociatedNetFirewallPortFilter $portFilter -ErrorAction Stop) { $matchingRules[$rule.Name] = $rule }
}
$firewallRules = @(foreach ($name in $matchingRules.Keys | Sort-Object) {
  $rule = $matchingRules[$name]
  $portFilter = Get-NetFirewallPortFilter -AssociatedNetFirewallRule $rule -ErrorAction Stop
  $addressFilter = Get-NetFirewallAddressFilter -AssociatedNetFirewallRule $rule -ErrorAction Stop
  @{
    Name = $name; Enabled = "$($rule.Enabled)"; Direction = "$($rule.Direction)"; Action = "$($rule.Action)"; Profile = "$($rule.Profile)"
    Protocol = "$($portFilter.Protocol)"; LocalPorts = @($portFilter.LocalPort); RemoteAddresses = @($addressFilter.RemoteAddress)
  }
})
$applicationLog = [Microsoft.Win32.Registry]::LocalMachine.OpenSubKey('SYSTEM\CurrentControlSet\Services\EventLog\Application')
try {
  $eventSources = @(foreach ($name in $applicationLog.GetSubKeyNames()) { if ($name -match 'elohim') { $name } })
} finally {
  $applicationLog.Close()
}
ConvertTo-Json -Compress -Depth 6 -InputObject @{
  Files = $files; Services = $services; Processes = $processes; Listeners = $listeners; FirewallRules = $firewallRules; EventSources = $eventSources
}
