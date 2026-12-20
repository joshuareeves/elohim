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
