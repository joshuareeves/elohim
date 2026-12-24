& {
  # Installs the Elohim agent as a service on 64-bit Windows 10, Windows Server
  # 2016 or later. Paste it into Windows PowerShell, opened with "Run as
  # administrator". Pasting it again is safe: every step can be repeated.
  # It's one block that ends on the last line, so half a paste does nothing.
  $hubPin = 'sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa'
  $token = '1111111111111111111111111111111111111111111111111111111111111111'
  $agentPort = '7475'
  $hubAddress = '192.0.2.10'
  $agentUrl = 'https://example.com/releases/v0.3.0/elohim-agent-windows-amd64.exe'
  $agentSha256 = 'cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc'
  # The servers that the download may be redirected to.
  $allowedServers = 'example.com release-assets.githubusercontent.com'
  # The name of the service, the firewall rule and the source of log entries.
  $agentName = 'elohim-agent'
  # Files that aren't in place yet, which are removed at the end.
  $downloadedFile = $null
  $newBinary = $null
  # For a failure: the step under way with a hint for it, whether anything was
  # changed, and whether an agent that was running has to be started again.
  $install = @{ Step = 'starting'; Hint = ''; MachineChanged = $false; AgentStopped = $false }
  $blockedHint = 'If Windows could not read or run the file, security software may have blocked it, such as Microsoft Defender or Smart App Control: the agent is not signed yet.'
  $logHint = "The agent's log may say why: Get-WinEvent -FilterHashtable @{ LogName = 'Application'; ProviderName = '$agentName' } -MaxEvents 20"
  # These don't reach commands that Windows PowerShell has as functions of a
  # module, such as Get-FileHash and those for the firewall: they get their own
  # -ErrorAction. Nor do they make a program's exit code an error.
  $ErrorActionPreference = 'Stop'
  $WarningPreference = 'Continue'
  # Names the step that starts now, with what to say if it fails.
  function Enter-Step {
    param([string]$Name, [string]$Hint = '')
    $install.Step = $Name
    $install.Hint = $Hint
    Write-Information "elohim: $Name" -InformationAction Continue
  }
  # Returns the server of a URL that may be asked. Windows can't limit redirects
  # to a list of servers, so they're followed here.
  function Get-AllowedServer {
    param([string]$Url)
    if ($Url -cnotmatch '[^!-~]') {
      foreach ($server in $allowedServers.Split(' ')) {
        if ($Url.StartsWith("https://$server/", [System.StringComparison]::Ordinal)) { return $server }
      }
    }
    # Only the server is named: the rest can hold a credential.
    $refusedServer = 'a URL without a proper server name'
    if ($Url -cmatch '^(https?:)?//(?<server>[A-Za-z0-9._:\[\]-]+)(/|$)') { $refusedServer = $Matches['server'] }
    throw "Refused a redirect to $refusedServer. Only HTTPS to the servers that Elohim allows is followed. If it is the right one, add it to Redirect servers in Elohim, under Settings, Agent distribution, and get a new bundle."
  }
  # Invoke-WebRequest isn't used because it can't limit how large a download
  # gets, nor how long it takes once it has begun: a hostile server could fill
  # the disk or hang the install.
  function Save-Download {
    param([string]$Url, [string]$Path)
    $deadline = (Get-Date).AddMinutes(10)
    $file = [System.IO.File]::Create($Path)
    try {
      for ($redirectCount = 0; $redirectCount -le 10; $redirectCount++) {
        $server = Get-AllowedServer -Url $Url
        $request = [System.Net.WebRequest]::Create($Url)
        $request.AllowAutoRedirect = $false
        # Milliseconds: until the answer begins, and for each read of it.
        $request.Timeout = 30000
        $request.ReadWriteTimeout = 30000
        $response = $null
        try {
          $response = $request.GetResponse()
          if ([int]$response.StatusCode -notin 301, 302, 303, 307, 308) {
            Save-Content -Content $response.GetResponseStream() -File $file -Deadline $deadline
            return
          }
          $locations = @(foreach ($location in $response.Headers.GetValues('Location')) { $location })
        } finally {
          # Ends the connection, also with data still to come. One that stays
          # open counts towards the two that .NET allows to a server.
          $request.Abort()
          if ($response) { $response.Close() }
        }
        if ($locations.Count -ne 1 -or -not $locations[0]) { throw 'The server redirected the download, but not to exactly one URL.' }
        $Url = $locations[0]
        # A path on the server that sent it.
        if ($Url -cmatch '^/(?!/)') { $Url = "https://$server$Url" }
      }
      throw 'The server redirected the download more than 10 times.'
    } finally {
      $file.Dispose()
    }
  }
  function Save-Content {
    param([System.IO.Stream]$Content, [System.IO.Stream]$File, [System.DateTime]$Deadline)
    $buffer = New-Object -TypeName byte[] -ArgumentList 65536
    $totalSize = 0
    while ($true) {
      $readSize = $Content.Read($buffer, 0, $buffer.Length)
      if ($readSize -eq 0) { break }
      $totalSize += $readSize
      if ($totalSize -gt 200MB) { throw 'It is larger than 200 MiB, far more than the agent is.' }
      if ((Get-Date) -gt $Deadline) { throw 'It took longer than 10 minutes.' }
      $File.Write($buffer, 0, $readSize)
    }
  }
  # Fails unless the folder has the permissions this installer creates one with,
  # which is what an earlier install left: any other may let more accounts read
  # the agent's key. The owner matters because it may change the permissions.
  function Assert-LockedFolder {
    param([string]$Path)
    $advice = 'Find out why, then move it somewhere else.'
    $permissions = Get-Acl -LiteralPath $Path
    # LocalSystem and the Administrators group.
    $allowedHolders = 'S-1-5-18', 'S-1-5-32-544'
    $owner = $permissions.GetOwner([System.Security.Principal.SecurityIdentifier]).Value
    if ($owner -notin $allowedHolders) { throw "The owner of $Path is $owner, not LocalSystem or the Administrators group. $advice" }
    if (-not $permissions.AreAccessRulesProtected) { throw "$Path inherits permissions from the folder it is in. $advice" }
    # Rules as text, since two with the same meaning aren't equal as objects.
    $ruleFormat = '{0} {1} to {2} (inheritance {3}, propagation {4})'
    $expectedRules = foreach ($holder in $allowedHolders) {
      $ruleFormat -f 'Allow', 'FullControl', $holder, 'ContainerInherit, ObjectInherit', 'None'
    }
    $rules = @(foreach ($rule in $permissions.GetAccessRules($true, $true, [System.Security.Principal.SecurityIdentifier])) {
      $ruleFormat -f $rule.AccessControlType, $rule.FileSystemRights, $rule.IdentityReference.Value, $rule.InheritanceFlags, $rule.PropagationFlags
    })
    if ($rules.Count -ne 2 -or $expectedRules[0] -notin $rules -or $expectedRules[1] -notin $rules) {
      throw "The permissions of $Path are not full access for LocalSystem and the Administrators group only, but: $($rules -join '; '). $advice"
    }
  }
  # Makes the Administrators group the owner of a folder or file of ours, and
  # leaves it only the permissions it inherits. Windows can make the account that
  # runs this the owner of what it creates, and gives the owner full access in
  # Program Files. That account could then replace the agent, which runs as
  # LocalSystem, or read its key, also once it isn't an administrator any more.
  # Fails if anybody but LocalSystem, the Administrators group and Windows' own
  # installer then has more than $RightsOfOthers.
  function Protect-Path {
    param([string]$Path, [int]$RightsOfOthers = 0)
    # The owner first, since it decides what is inherited. The number is the
    # group's, whose name depends on the language. With /l a link is changed
    # itself, not what it leads to. What else is in a folder keeps its owner and
    # the permissions of its own.
    $ownerOutput = & $permissionTool $Path /setowner '*S-1-5-32-544' /l
    if ($LASTEXITCODE -ne 0) { throw "icacls.exe /setowner for $Path ended with exit code ${LASTEXITCODE}: $ownerOutput" }
    $resetOutput = & $permissionTool $Path /reset /l
    if ($LASTEXITCODE -ne 0) { throw "icacls.exe /reset for $Path ended with exit code ${LASTEXITCODE}: $resetOutput" }
    # Microsoft doesn't say when icacls.exe ends with another code than 0, so
    # what counts is read back. That takes both: an owner may change the
    # permissions whatever they are, and an earlier owner keeps its entry until
    # the reset, marked as inherited like all the others.
    $permissions = Get-Acl -LiteralPath $Path
    $owner = $permissions.GetOwner([System.Security.Principal.SecurityIdentifier]).Value
    if ($owner -ne 'S-1-5-32-544') { throw "The owner of $Path is still $owner, not the Administrators group." }
    # The last one is CREATOR OWNER. It stands for whoever creates something in
    # the folder, which only the others here can.
    $trustedHolders = 'S-1-5-18', 'S-1-5-32-544', 'S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464', 'S-1-3-0'
    foreach ($rule in $permissions.GetAccessRules($true, $true, [System.Security.Principal.SecurityIdentifier])) {
      $holder = $rule.IdentityReference.Value
      if ($rule.AccessControlType -ne 'Allow' -or $holder -in $trustedHolders) { continue }
      if ([int]$rule.FileSystemRights -band -bnot $RightsOfOthers) {
        throw "Only administrators may change the agent or read its key, but $holder has the rights $($rule.FileSystemRights) on $Path. If the folder it is in gives them, take them away there."
      }
    }
  }
  try {
    Enter-Step 'checking this machine'
    # First, because this mode refuses most of what follows.
    if ($ExecutionContext.SessionState.LanguageMode -ne 'FullLanguage') {
      throw "PowerShell is in $($ExecutionContext.SessionState.LanguageMode) mode here, by a policy of this machine, and can't install the agent."
    }
    # PowerShell 7 is the Core edition. It can't create a folder with its
    # permissions, and would fail only after the agent was stopped.
    if ($PSVersionTable.PSEdition -ne 'Desktop') {
      throw "This is PowerShell $($PSVersionTable.PSVersion), which can't install the agent. Open Windows PowerShell with ""Run as administrator"" and paste it there."
    }
    if ($env:PROCESSOR_ARCHITECTURE -ne 'AMD64') {
      throw "This needs 64-bit PowerShell on an x64 processor, and this one is $env:PROCESSOR_ARCHITECTURE. There is no agent for others."
    }
    $windowsVersion = (Get-CimInstance -ClassName Win32_OperatingSystem).Version
    if ([Version]$windowsVersion -lt [Version]'10.0') {
      throw "This needs Windows 10, Windows Server 2016 or later, and this is version $windowsVersion."
    }
    $identity = [System.Security.Principal.WindowsIdentity]::GetCurrent()
    $principal = [System.Security.Principal.WindowsPrincipal]$identity
    if (-not $principal.IsInRole([System.Security.Principal.WindowsBuiltInRole]::Administrator)) {
      throw 'This needs an administrator. Open Windows PowerShell with "Run as administrator" and paste it there.'
    }
    # Not from $env:ProgramFiles and $env:SystemRoot: any program this
    # administrator runs can override those for later sessions, elevated ones
    # too, with a folder it can write to.
    $programFiles = [System.Environment]::GetFolderPath('ProgramFiles')
    if (-not $programFiles) { throw 'Windows did not say where its Program Files folder is.' }
    $serviceController = "$([System.Environment]::SystemDirectory)\sc.exe"
    $permissionTool = "$([System.Environment]::SystemDirectory)\icacls.exe"
    $binaryFolder = "$programFiles\Elohim"
    $binary = "$binaryFolder\elohim-agent.exe"
    $newBinary = "$binary.new"
    $stateFolder = "$binaryFolder\state"
    # ReadAndExecute with Synchronize, and the general rights to read and to
    # execute, which Program Files passes on to what is created in it.
    $readAndRunRights = 0xa01200a9
    # The path is in quotes because it has a space: Windows would otherwise try
    # C:\Program.exe first.
    $serviceCommand = '"{0}" run --state-dir "{1}" --listen :{2}' -f $binary, $stateFolder, $agentPort
    Enter-Step "downloading $agentUrl"
    # 0 leaves the choice to Windows, which has TLS 1.2 on. Older settings may
    # allow no more than TLS 1.0.
    if ([int][System.Net.ServicePointManager]::SecurityProtocol -ne 0) {
      [System.Net.ServicePointManager]::SecurityProtocol = [System.Net.ServicePointManager]::SecurityProtocol -bor [System.Net.SecurityProtocolType]::Tls12
    }
    $downloadedFile = (New-TemporaryFile -ErrorAction Stop).FullName
    Save-Download -Url $agentUrl -Path $downloadedFile
    Enter-Step 'reading the downloaded file' $blockedHint
    $downloadedSha256 = (Get-FileHash -LiteralPath $downloadedFile -Algorithm SHA256 -ErrorAction Stop).Hash
    Enter-Step 'checking the downloaded file'
    if ($downloadedSha256 -ne $agentSha256) {
      throw "Its SHA-256 is $downloadedSha256, but this release's is $agentSha256. It is not the agent, so it was not installed."
    }
    Enter-Step 'stopping the agent, if it is running'
    $service = Get-CimInstance -ClassName Win32_Service -Filter "Name = '$agentName'"
    if ($service -and $service.State -ne 'Stopped') {
      $install.MachineChanged = $true
      $install.AgentStopped = $true
      # Without -NoWait it can wait forever.
      Stop-Service -Name $agentName -NoWait
      # Only once its process has ended is its file free. The error ignored
      # here is that the process is gone already; if it's still there after
      # this, installing the binary fails.
      Wait-Process -Id $service.ProcessId -Timeout 30 -ErrorAction SilentlyContinue
    }
    Enter-Step "preparing $stateFolder"
    $stateFolderExists = Test-Path -LiteralPath $stateFolder
    # Before anything is changed.
    if ($stateFolderExists) { Assert-LockedFolder -Path $stateFolder }
    $install.MachineChanged = $true
    # The folder it goes in comes first, with the permissions it inherits:
    # CreateDirectory would create a missing one with the state folder's.
    New-Item -Path $binaryFolder -ItemType Directory -Force | Out-Null
    # Also one that is there, since earlier installers didn't do this.
    Protect-Path -Path $binaryFolder -RightsOfOthers $readAndRunRights
    if (-not $stateFolderExists) {
      # Everyone may read what is in Program Files, but must never be able to
      # read the agent's key. So the state folder gets its owner and
      # permissions as it is created, not afterwards.
      # Owned by Administrators (BA), nothing inherited (P), and full access for
      # LocalSystem (SY) and Administrators only, also to what is in it.
      $permissions = [System.Security.AccessControl.DirectorySecurity]::new()
      $permissions.SetSecurityDescriptorSddlForm('O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)', 'Owner, Access')
      [System.IO.Directory]::CreateDirectory($stateFolder, $permissions) | Out-Null
      Assert-LockedFolder -Path $stateFolder
    }
    Enter-Step "copying the agent to $binaryFolder" $blockedHint
    # Copied, because a moved file keeps the permissions it had in the
    # temporary folder, where programs of this user may change it.
    Copy-Item -LiteralPath $downloadedFile -Destination $newBinary -Force
    Protect-Path -Path $newBinary -RightsOfOthers $readAndRunRights
    # Checked again, because such a program may have changed the file since the
    # first check. The copy can only be changed with administrator rights.
    $copiedSha256 = (Get-FileHash -LiteralPath $newBinary -Algorithm SHA256 -ErrorAction Stop).Hash
    Enter-Step 'checking the copied file'
    if ($copiedSha256 -ne $agentSha256) {
      throw "Its SHA-256 is $copiedSha256, but this release's is $agentSha256. Something on this machine changed the file after it was downloaded, so it was not installed."
    }
    Enter-Step "installing $binary" "The old file may still be in use. $blockedHint"
    Move-Item -LiteralPath $newBinary -Destination $binary -Force
    Enter-Step 'setting up the service'
    if ($service) {
      $change = Invoke-CimMethod -InputObject $service -MethodName Change -Arguments @{
        DisplayName = 'Elohim agent'
        PathName = $serviceCommand
        StartMode = 'Automatic'
        StartName = 'LocalSystem'
        StartPassword = ''
      }
      if ($change.ReturnValue -ne 0) { throw "Windows refused to change it: Win32_Service.Change returned $($change.ReturnValue)." }
    } else {
      # Without a credential it runs as LocalSystem.
      New-Service -Name $agentName -DisplayName 'Elohim agent' -BinaryPathName $serviceCommand -StartupType Automatic | Out-Null
    }
    # Milliseconds; the last one is repeated. A day without a failure starts
    # over with the first.
    $failureOutput = & $serviceController failure $agentName reset= 86400 actions= restart/5000/restart/5000/restart/60000
    if ($LASTEXITCODE -ne 0) { throw "sc.exe failure ended with exit code ${LASTEXITCODE}: $failureOutput" }
    # Windows' own EventCreate.exe has a message for the agent's event ID that
    # is just the event's text.
    $eventSource = "HKLM:\SYSTEM\CurrentControlSet\Services\EventLog\Application\$agentName"
    New-Item -Path $eventSource -Force | Out-Null
    New-ItemProperty -LiteralPath $eventSource -Name EventMessageFile -PropertyType ExpandString -Value '%SystemRoot%\System32\EventCreate.exe' -Force | Out-Null
    Enter-Step "letting $hubAddress in on TCP port $agentPort"
    # A rule that blocks, or a policy that ignores this machine's own rules,
    # wins over this one. The error ignored here is that there is no rule yet:
    # if an old one can't be removed, its name is taken and creating the new
    # one fails.
    Remove-NetFirewallRule -Name $agentName -ErrorAction SilentlyContinue
    New-NetFirewallRule -Name $agentName -DisplayName 'Elohim agent' -Direction Inbound -Action Allow -Profile Any -Protocol TCP -LocalPort $agentPort -RemoteAddress $hubAddress -ErrorAction Stop | Out-Null
    Enter-Step 'enrolling the agent' $blockedHint
    # In the environment, because other users can list a command's arguments.
    $env:ELOHIM_AGENT_HUB_PIN = $hubPin
    $env:ELOHIM_AGENT_TOKEN = $token
    & $binary enroll --state-dir $stateFolder
    if ($LASTEXITCODE -ne 0) { throw "elohim-agent enroll ended with exit code $LASTEXITCODE. What it wrote above says why." }
    # It inherits from the state folder, so from nobody but the two accounts.
    Protect-Path -Path "$stateFolder\agent-state.json"
    Enter-Step 'starting the service' $logHint
    # Not Start-Service, which leaves a running service alone: Windows may have
    # restarted an agent that failed, and it wouldn't see the new enrollment.
    Restart-Service -Name $agentName
    # From here on Windows restarts the agent if it fails.
    $install.AgentStopped = $false
    Enter-Step 'checking that the service stays running' $logHint
    for ($check = 1; $check -le 5; $check++) {
      Start-Sleep -Seconds 1
      if ((Get-Service -Name $agentName).Status -ne 'Running') { throw 'It stopped again.' }
    }
    Write-Information 'elohim: done. The agent is running. Elohim connects to it within about a minute and enrolls it.' -InformationAction Continue
    Write-Information "elohim: if it doesn't, another firewall rule or a policy may keep $hubAddress out on TCP port $agentPort." -InformationAction Continue
  } catch {
    Write-Warning "elohim: FAILED while $($install.Step). $($_.Exception.Message)"
    if ($install.Hint) { Write-Warning "elohim: $($install.Hint)" }
    if (-not $install.MachineChanged) { Write-Warning 'elohim: nothing on this machine was changed.' }
    if ($install.AgentStopped) { Write-Warning 'elohim: starting the agent that was running before.' }
    Write-Warning 'elohim: once the cause is fixed, paste the whole bundle again.'
    Write-Warning 'elohim: its token works for 15 minutes; after that, get a new one in Elohim.'
  } finally {
    # Also after Ctrl+C, which skips the catch block.
    $env:ELOHIM_AGENT_HUB_PIN = $null
    $env:ELOHIM_AGENT_TOKEN = $null
    if ($install.AgentStopped) { Start-Service -Name $agentName -ErrorAction Continue }
    foreach ($unusedFile in $downloadedFile, $newBinary) {
      if ($unusedFile -and (Test-Path -LiteralPath $unusedFile)) { Remove-Item -LiteralPath $unusedFile -Force -ErrorAction Continue }
    }
  }
}
