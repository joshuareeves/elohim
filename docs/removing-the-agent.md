# Removing the agent from a machine

This takes Elohim's agent off a machine again. It works without the hub, and downloads nothing. It removes the agent's key too, so installing the agent again later needs a new token from Elohim. The blocks for Linux and Windows are also right for a machine where someone deleted the service already: they remove the rest.

Elohim goes on listing the machine, as down. It can't delete a machine yet.

If you opened the agent's port in a firewall yourself, close it yourself too.

## Docker

Run these in the folder with the **agent's** `compose.yaml`. The hub's folder has a `compose.yaml` too: there, the first command would delete the hub, with its data and its master key.

```sh
docker compose down --volumes --rmi all
docker image prune --all --force --filter label=elohim.component=agent
```

The first command removes the container, the volume with the agent's key, and the image that `compose.yaml` names. The second one removes the images that [updates](updating-agents.md#docker) left; it touches only images of Elohim's agent that nothing uses, and finding none is fine. Then delete `compose.yaml` yourself.

If the agent was being updated just then, something may be left: the first command may complain that something is still in use, or the agent may even run again. Wait a minute, remove the update's helper container if it's still there, and then run both commands above again:

```sh
docker rm --force elohim-agent-update
```

On TrueNAS, delete the app instead, and choose to delete its images too. Its volume, with the agent's key, always goes with it. If Elohim ever updated that agent, run the second command above as well, in a shell of TrueNAS (System > Shell) and with `sudo` in front.

## Linux

Open a root shell (`su -`, or `sudo -i`) and paste the whole block. It removes the service, the program and the agent's state, and says at the end if something is left. Pasting it twice does no harm.

- The agent's log entries stay in the journal.
- If the state folder `/var/lib/elohim-agent` is a link to a folder with anything in it, the link stays, and the block names that folder. The agent's key may be in there: delete that folder, if you need nothing else in it, then paste the block again. A link to nowhere or to an empty folder is removed, and the block says where it led: the agent's key may still be there, if that is on a disk that isn't connected now.
- If something is mounted in the state folder, unmount it first.
- If you changed the service's command line to keep the state in another folder, delete that folder yourself. The block doesn't look for it.
- A program started from `/usr/local/bin/elohim-agent` other than by the service isn't ended, but listed with its process ID.
- The block disables the service, which removes every link to `elohim-agent.service`, also those you added.
- Your own settings for the service, in `/etc/systemd/system/elohim-agent.service.d`, stay.

```sh
sh <<'ElohimRemoval'
# Removes the Elohim agent, as root, from a Linux machine with systemd: what
# the installer made there, and nothing else. Pasting it again is safe: what
# is gone already is skipped.
# Only the last line runs anything, so half a paste does nothing.

elohimRemove() {
  service='elohim-agent.service'
  unit='/etc/systemd/system/elohim-agent.service'
  enablingLink='/etc/systemd/system/multi-user.target.wants/elohim-agent.service'
  binary='/usr/local/bin/elohim-agent'
  stateFolder='/var/lib/elohim-agent'
  dockerAdvice='An agent in Docker is removed with "docker compose down --volumes --rmi all", beside its compose.yaml, and then "docker image prune --all --force --filter label=elohim.component=agent".'
  anythingFound='no'
  # What is left at the end and what went wrong before, a line for each.
  leftovers=''
  problems=''

  set -u
  # lookUp reads error messages, which have to be in English.
  export LC_ALL=C

  [ "$(id -u)" -eq 0 ] || refuse 'This needs root. Open a root shell (su -, or sudo -i) and paste it there.'
  [ -d /run/systemd/system ] || refuse "This machine is not running systemd, and the installer works only with it. $dockerAdvice"

  stopService
  disableService
  remove "$unit" -f
  remove "$binary" -f
  removeStateFolder
  # What an interrupted install or removal can leave. mktemp ended the names
  # of the installer's temporary files in six letters and digits.
  set -- "$enablingLink" \
    "$unit".new.[[:alnum:]][[:alnum:]][[:alnum:]][[:alnum:]][[:alnum:]][[:alnum:]] \
    "$binary".new.[[:alnum:]][[:alnum:]][[:alnum:]][[:alnum:]][[:alnum:]][[:alnum:]]
  for remnant in "$@"; do
    lookUp "$remnant"
    [ "$presence" = 'absent' ] || remove "$remnant" -f
  done
  reloadError=$(systemctl daemon-reload 2>&1) ||
    addLeftover "what systemd remembers of $service: systemctl daemon-reload failed: $reloadError"
  # A service that had to be ended by force has failed, and systemd would go on
  # listing it.
  if systemctl is-failed --quiet "$service"; then
    resetError=$(systemctl reset-failed "$service" 2>&1) ||
      addLeftover "what systemd remembers of $service: systemctl reset-failed failed: $resetError"
  fi

  # What is there now is what is left, whatever the steps above said.
  lookUpService
  case "$presence" in
    there) addLeftover "$service, which still runs" ;;
    unknown) addLeftover "perhaps $service, which could not be looked up" ;;
  esac
  lookForProcesses
  for path in "$unit" "$binary" "$stateFolder" "$@"; do
    lookUp "$path"
    case "$presence" in
      there) addLeftover "$path" ;;
      unknown) addLeftover "perhaps $path, which could not be looked up" ;;
    esac
  done
  lookUp "$unit.d"
  [ "$presence" = 'absent' ] || say "$unit.d stays: it holds settings that someone added, not the installer."

  if [ -n "$leftovers" ]; then
    printf 'elohim: NOT everything was removed. What is left:%s\n' "$leftovers" >&2
    [ -z "$problems" ] || printf 'elohim: what went wrong:%s\n' "$problems" >&2
    printf 'elohim: once the cause is gone, paste this again.\n' >&2
    return 1
  fi
  if [ "$anythingFound" = 'no' ]; then
    say "there was nothing to remove. $dockerAdvice"
  else
    say 'done. The agent is removed. Elohim goes on listing the machine, as down.'
  fi
}

say() {
  printf 'elohim: %s\n' "$1"
}

# refuse ends the removal before it has begun.
refuse() {
  printf 'elohim: %s\nelohim: nothing was removed.\n' "$1" >&2
  exit 1
}

addLeftover() {
  leftovers=$(printf '%s\n  %s' "$leftovers" "$1")
}

addProblem() {
  problems=$(printf '%s\n  %s' "$problems" "$1")
}

# lookUp sets presence to there, absent or unknown for a path. A link is there
# wherever it leads. [ -e ] can't tell absent from unknown.
lookUp() {
  presence='there'
  lookUpError=$(ls -d "$1" 2>&1 >/dev/null) && return
  presence='unknown'
  case "$lookUpError" in
    *': No such file or directory') presence='absent' ;;
  esac
}

# lookUpService sets presence to there while the service has processes or
# waits to be restarted, and otherwise to absent or unknown.
lookUpService() {
  presence='unknown'
  serviceProperties=$(systemctl show --property Id --property ActiveState "$service" 2>&1) || return
  presence='there'
  case "$serviceProperties" in
    *ActiveState=inactive* | *ActiveState=failed*) presence='absent' ;;
  esac
  # The unit can be a link to another service, and then that is the one that
  # runs, and the one that stopping this would stop.
  case "$serviceProperties" in
    *"Id=$service"*) ;;
    *) presence='absent' ;;
  esac
}

stopService() {
  lookUpService
  case "$presence" in
    absent) say "not running: $service" ;;
    unknown) addProblem "systemctl show failed: $serviceProperties" ;;
    there)
      anythingFound='yes'
      # systemd ends all processes of the service, after a while by force.
      if stopError=$(systemctl stop "$service" 2>&1); then
        say "stopped $service"
      else
        addProblem "systemctl stop failed: $stopError"
      fi
      ;;
  esac
}

disableService() {
  # Without a unit of ours there is nothing to disable, and systemctl fails.
  [ -L "$unit" ] && return
  [ -f "$unit" ] || return
  # This removes links to the unit that someone added, too, which would lead
  # nowhere without it.
  if disableOutput=$(systemctl disable "$service" 2>&1); then
    say "disabled $service. $disableOutput"
  else
    addLeftover "perhaps links to $unit: systemctl disable failed: $disableOutput"
  fi
}

# remove takes a path and the options to remove it with. Without -r, rm fails
# on a folder. It removes a link, never what the link leads to.
remove() {
  removedPath=$1
  shift
  lookUp "$removedPath"
  case "$presence" in
    absent)
      say "not there: $removedPath"
      return
      ;;
    unknown)
      addProblem "$lookUpError"
      return
      ;;
  esac
  anythingFound='yes'
  description=$removedPath
  [ -L "$removedPath" ] && description="$removedPath, which was a link to $(readlink "$removedPath")"
  if removeError=$(rm "$@" "$removedPath" 2>&1); then
    say "removed $description"
  else
    addProblem "$removeError"
  fi
}

removeStateFolder() {
  if [ -L "$stateFolder" ]; then
    removeStateLink
    return
  fi
  reasonToStay=''
  [ -d "$stateFolder" ] && findMounts
  if [ -n "$reasonToStay" ]; then
    # rm would empty a folder of this file system that is mounted here (mount
    # --bind). The agent's key is in a file directly in the state folder, so it
    # can go in any case.
    anythingFound='yes'
    addProblem "$reasonToStay"
    if removeError=$(find "$stateFolder" -maxdepth 1 -type f -exec rm -f {} + 2>&1); then
      say "removed only the files directly in $stateFolder"
    else
      addProblem "Not all files directly in $stateFolder could be removed: $removeError"
    fi
    return
  fi
  # The mount table doesn't show Btrfs subvolumes, but rm keeps out of them.
  remove "$stateFolder" -r -f --one-file-system
}

# removeStateLink removes the link that the state folder is, but only if it
# leads nowhere or to an empty folder. The agent's key may be where it leads,
# and removing the link would hide that.
removeStateLink() {
  target=$(readlink -f "$stateFolder") || target=$(readlink "$stateFolder")
  # With the slash it's about what the link leads to.
  lookUp "$stateFolder/"
  if [ "$presence" = 'absent' ]; then
    finding=''
  elif targetContents=$(ls -A "$stateFolder/" 2>&1); then
    finding=${targetContents:+'That folder is not empty'}
  else
    finding="That folder could not be read ($targetContents)"
  fi
  if [ -z "$finding" ]; then
    remove "$stateFolder" -f
    lookUp "$stateFolder"
    # An empty folder can be where a disk is mounted at other times.
    [ "$presence" = 'absent' ] &&
      say "$stateFolder led to $target. The agent's key may still be there, if that is on a disk that isn't connected now."
    return
  fi
  addProblem "$stateFolder is a link to $target. $finding, so the agent's key may be in there. Delete that folder, if you need nothing else in it, then paste this again."
}

# findMounts looks for mounts at and in the state folder, and sets reasonToStay
# if there is one in it, or if it can't tell.
findMounts() {
  mountAdvice="Look if something is mounted in there, and delete $stateFolder yourself."
  # Until the two commands below have worked.
  reasonToStay="It could not be found out what is mounted in $stateFolder. $mountAdvice"
  # As the mount table has it, where no folder above it is a link.
  realFolder=$(readlink -f "$stateFolder") || return
  mountPoints=$(cut -d ' ' -f 5 /proc/self/mountinfo) || return
  reasonToStay=''
  # The table has these characters as numbers.
  case "$realFolder" in
    *[[:space:]\\]*)
      reasonToStay="$stateFolder is really $realFolder, and a path with such characters is not looked for in the mount table. $mountAdvice"
      return
      ;;
  esac
  # A mount point is one word, but could look like a pattern for files.
  set -f
  for mountPoint in $mountPoints; do
    case "$mountPoint" in
      "$realFolder") addProblem "$stateFolder is a mount point. Unmount it first." ;;
      "$realFolder"/*) reasonToStay="$mountPoint is mounted in $stateFolder. Unmount it first." ;;
    esac
  done
  set +f
}

# lookForProcesses lists the processes that run our program, which nothing
# ends: the service's are gone by now, unless it could not be stopped.
lookForProcesses() {
  for processFolder in /proc/[0-9]*; do
    # An error is expected here: threads of the kernel run no program, and some
    # processes have ended since the loop began.
    program=$(readlink "$processFolder/exe" 2>/dev/null)
    # Linux adds this to the path of a program whose file is gone.
    case "$program" in
      "$binary" | "$binary (deleted)") ;;
      *) continue ;;
    esac
    processDescription="process ${processFolder#/proc/}, which runs $binary"
    # A container's processes have paths in a file system of its own.
    machineRoot=''
    if processRoot=$(stat -L -c %d:%i "$processFolder/root" 2>&1) && machineRoot=$(stat -c %d:%i / 2>&1); then
      [ "$processRoot" = "$machineRoot" ] && addLeftover "$processDescription and was not ended"
    elif readlink "$processFolder/exe" >/dev/null 2>&1; then
      # It hasn't ended in the meantime.
      addLeftover "perhaps $processDescription, unless it is a container's, which could not be looked up"
      addProblem "${machineRoot:-$processRoot}"
    fi
  done
}

elohimRemove
ElohimRemoval
```

## Windows

Open Windows PowerShell with "Run as administrator" (not PowerShell 7) and paste the whole block. It removes the service, the firewall rule, the program and the agent's state, and says at the end if something is left. Pasting it twice does no harm.

- The agent's entries stay in the Application log. Event Viewer then shows them with a note that it has no description for them.
- If the service is left, close the Services window or restart Windows.
- If the state folder `C:\Program Files\Elohim\state` is a link to a folder with anything in it, the link stays, and the block names that folder if Windows PowerShell can. The agent's key may be in there: delete that folder, if you need nothing else in it, then paste the block again. A link to nowhere or to an empty folder is removed, and the block says where it led: the agent's key may still be there, if that is on a disk that isn't connected now.
- If you changed the service's command line to keep the state in another folder, delete that folder yourself. The block doesn't look for it.
- If you closed the window while an install was downloading, a file `tmp….tmp` of up to 200 MB can still be in your temporary folder (`$env:TEMP`). Nothing cleans it up, and you can delete it.

```powershell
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
```
