sh <<'ElohimInstaller'
# Installs the Elohim agent as root on a Linux machine with systemd. It's
# tested on Debian. Pasting it again is safe: every step can be repeated.
# Only the last line runs anything, so half a paste does nothing.

elohimInstall() {
  hubPin='sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa'
  token='1111111111111111111111111111111111111111111111111111111111111111'
  agentPort='7475'
  amd64Url='https://example.com/releases/v0.3.0/elohim-agent-linux-amd64'
  amd64Sha256='aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa'
  arm64Url='https://example.com/releases/v0.3.0/elohim-agent-linux-arm64'
  arm64Sha256='bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb'

  binary='/usr/local/bin/elohim-agent'
  unit='/etc/systemd/system/elohim-agent.service'
  stateFolder='/var/lib/elohim-agent'
  # Files that aren't in place yet, which finish removes.
  newBinary=''
  newUnit=''
  # Also for finish: the step under way, whether anything was changed, and
  # whether an agent that was running has to be started again.
  step='starting'
  machineChanged='no'
  agentStopped='no'

  set -eu
  umask 077
  trap finish EXIT
  # Without these, some shells end on a signal without running finish.
  trap 'exit 129' HUP
  trap 'exit 130' INT
  trap 'exit 143' TERM

  begin 'checking this machine'
  [ "$(id -u)" -eq 0 ] || fail 'This needs root. Open a root shell (su -, or sudo -i) and paste it there.'
  [ -d /run/systemd/system ] || fail 'This machine is not running systemd, which the agent needs to run as a service.'
  case "$(uname -m)" in
    x86_64) url=$amd64Url sha256=$amd64Sha256 ;;
    aarch64 | arm64) url=$arm64Url sha256=$arm64Sha256 ;;
    *) fail "There is no agent for this processor ($(uname -m)), only for x86_64 and aarch64." ;;
  esac
  if command -v curl >/dev/null; then
    downloader='curl'
  elif command -v wget >/dev/null; then
    downloader='wget'
  else
    fail 'This needs curl or wget, and there is neither. Install one and paste this again.'
  fi

  begin "downloading $url"
  # Beside the binary, so that moving it into place later is one rename.
  newBinary=$(mktemp "$binary.new.XXXXXX")
  (
    # At most 200 MiB, whatever the server sends.
    ulimit -f 409600
    # Both stop after 30 seconds without a connection or without data; curl
    # also when there is next to none, which wget can't tell.
    if [ "$downloader" = 'curl' ]; then
      # --proto holds for redirects too.
      curl --fail --silent --show-error --globoff --location --proto '=https' \
        --connect-timeout 30 --speed-limit 1000 --speed-time 30 --output "$newBinary" "$url"
    else
      wget --no-verbose --timeout=30 --tries=1 --output-document="$newBinary" "$url"
    fi
  )

  begin 'checking the downloaded file'
  downloadedSha256=$(sha256sum "$newBinary")
  downloadedSha256=${downloadedSha256%% *}
  [ "$downloadedSha256" = "$sha256" ] ||
    fail "Its SHA-256 is $downloadedSha256, but this release's is $sha256. It is not the agent, so it was not installed."

  begin "writing $unit"
  newUnit=$(mktemp "$unit.new.XXXXXX")
  cat >"$newUnit" <<Unit
[Unit]
Description=Elohim agent
After=network.target

[Service]
ExecStart=$binary run --state-dir $stateFolder --listen :$agentPort
Restart=on-failure
RestartSec=5

[Install]
WantedBy=multi-user.target
Unit
  chown root:root "$newUnit"
  chmod 0644 "$newUnit"
  machineChanged='yes'
  mv -f "$newUnit" "$unit"
  systemctl daemon-reload

  begin 'stopping the agent, if it is running'
  case "$(systemctl is-active elohim-agent.service)" in
    # systemd says activating while it waits to restart an agent that failed.
    active | activating | reloading) agentStopped='yes' ;;
  esac
  systemctl stop elohim-agent.service

  begin "installing $binary"
  chown root:root "$newBinary"
  chmod 0755 "$newBinary"
  mv -f "$newBinary" "$binary"

  begin "preparing $stateFolder"
  mkdir -p "$stateFolder"
  chown root:root "$stateFolder"
  chmod 0700 "$stateFolder"

  begin 'enabling the service'
  systemctl enable --quiet elohim-agent.service

  begin 'enrolling the agent'
  # In the environment, because every user can list the arguments of a command.
  ELOHIM_AGENT_HUB_PIN="$hubPin" ELOHIM_AGENT_TOKEN="$token" "$binary" enroll --state-dir "$stateFolder"

  begin 'starting the service'
  systemctl restart elohim-agent.service
  # From here on systemd restarts the agent if it fails.
  agentStopped='no'

  begin 'checking that the service stays active'
  for _ in 1 2 3 4 5; do
    sleep 1
    systemctl is-active --quiet elohim-agent.service ||
      fail 'It stopped again. Its log says why: journalctl --unit elohim-agent.service'
  done
  printf '%s\n' 'elohim: done. The agent is running. Elohim connects to it within about a minute and enrolls it.' \
    "elohim: if this machine has a firewall, it must let Elohim in on TCP port $agentPort."
}

# begin names the step that starts now.
begin() {
  step=$1
  printf 'elohim: %s\n' "$step"
}

# fail ends the install with a reason.
fail() {
  printf 'elohim: %s\n' "$1" >&2
  exit 1
}

# finish runs on every exit of elohimInstall, whatever the reason.
finish() {
  exitCode=$?
  trap '' HUP INT TERM
  set +e
  rm -f "$newBinary" "$newUnit"
  if [ "$exitCode" -ne 0 ]; then
    printf 'elohim: FAILED while %s.\n' "$step" >&2
    if [ "$machineChanged" = 'no' ]; then
      printf 'elohim: nothing on this machine was changed.\n' >&2
    fi
    if [ "$agentStopped" = 'yes' ]; then
      printf 'elohim: starting the agent that was running before.\n' >&2
      systemctl start elohim-agent.service
    fi
    printf '%s\n' 'elohim: once the cause is fixed, paste the whole bundle again.' \
      'elohim: its token works for 15 minutes; after that, get a new one in Elohim.' >&2
  fi
  exit "$exitCode"
}

elohimInstall
ElohimInstaller
