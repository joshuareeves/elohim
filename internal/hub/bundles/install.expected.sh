sh <<'ElohimInstaller'
# Installs the Elohim agent as root on a Linux machine with systemd. It's
# tested on Debian. Pasting it again is safe: every step can be repeated.
# Only the last line runs anything, so half a paste does nothing.

elohimInstall() {
  hubPin='sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa'
  token='1111111111111111111111111111111111111111111111111111111111111111'
  agentPort='7475'
  # The servers that the download may be redirected to.
  allowedServers='example.com release-assets.githubusercontent.com'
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
  # In a shell of its own, which is all that its limits are for.
  (saveDownload)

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

# saveDownload fetches $url into $newBinary.
saveDownload() {
  # At most 200 MiB, whatever the server sends.
  ulimit -f 409600
  # An IPv6 address in allowedServers is not a pattern for file names.
  set -f
  redirectCount=0
  location=$url
  while [ -n "$location" ]; do
    [ "$redirectCount" -le 10 ] || fail 'The server redirected the download more than 10 times.'
    checkLocation
    requestFile
    redirectCount=$((redirectCount + 1))
  done
}

# checkLocation makes $location the $url to ask next, if that's allowed. No
# tool can limit redirects to a list of servers, so they're followed here.
checkLocation() {
  case $location in
    //*) url=$location ;;
    # A path on the server that sent it.
    /*) url="https://$sendingServer$location" ;;
    *) url=$location ;;
  esac
  # Printable ASCII without the backslash, with which wget writes the rest.
  if consistsOf '\041-\133\135-\176' "$url"; then
    for server in $allowedServers; do
      case $url in
        "https://$server/"*)
          # For the next redirect, which may be only a path.
          sendingServer=$server
          return 0
          ;;
      esac
    done
  fi
  # Only the server is named: the rest can hold a credential.
  refusedServer=''
  case $url in
    http://* | https://* | //*)
      refusedServer=${url#*//}
      refusedServer=${refusedServer%%/*}
      ;;
  esac
  consistsOf 'A-Za-z0-9._:[]-' "$refusedServer" || refusedServer=''
  fail "Refused a redirect to ${refusedServer:-a URL without a proper server name}. Only HTTPS to the servers that Elohim allows is followed. If it is the right one, add it to Redirect servers in Elohim, under Settings, Agent distribution, and get a new bundle."
}

# consistsOf says whether a text has only the characters of a set for tr,
# which has to include the underscore.
consistsOf() {
  [ "$(printf '%s' "$2" | LC_ALL=C tr -c "$1" '_')" = "$2" ]
}

# requestFile asks for $url once, into $newBinary. Where a redirect leads is in
# $location then, and after any other answer that is empty.
requestFile() {
  downloaded='yes'
  # Both stop after 30 seconds without a connection or without data; curl
  # also when there is next to none, which wget can't tell.
  if [ "$downloader" = 'curl' ]; then
    # It has a path in a redirect made into a whole URL already.
    answer=$(curl --fail --silent --show-error --globoff --no-location --proto '=https' \
      --connect-timeout 30 --speed-limit 1000 --speed-time 30 \
      --write-out '%{http_code} %{redirect_url}' --output "$newBinary" "$url")
    statusCode=${answer%% *}
    location=${answer#* }
  else
    # The answer's headers have two spaces before them, wget's own words don't.
    answer=$(LC_ALL=C wget --no-verbose --max-redirect=0 --server-response \
      --timeout=30 --tries=1 --output-document="$newBinary" "$url" 2>&1) || downloaded='no'
    statusCode=$(printf '%s\n' "$answer" | sed -n 's|^  HTTP/[0-9.]* \([0-9]*\).*|\1|p' | tail -n 1)
    location=$(printf '%s\n' "$answer" | sed -n 's/^  [Ll][Oo][Cc][Aa][Tt][Ii][Oo][Nn]: *//p')
    [ "$(printf '%s\n' "$answer" | grep -c -i '^  location:')" -eq 1 ] || location=''
  fi
  case $statusCode in
    301 | 302 | 303 | 307 | 308)
      [ -n "$location" ] || fail 'The server redirected the download, but not to exactly one URL.'
      ;;
    *)
      location=''
      # Without the line that has the URL, which can hold a credential.
      [ "$downloaded" = 'yes' ] || printf '%s\n' "$answer" | sed -e '/^  /d' -e '/^https:/d' >&2
      [ -n "$statusCode" ] ||
        fail 'There was no answer that can be read here. If wget gives no reason above, it is not GNU wget: install curl and paste this again.'
      [ "$downloaded" = 'yes' ] || exit 1
      ;;
  esac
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
