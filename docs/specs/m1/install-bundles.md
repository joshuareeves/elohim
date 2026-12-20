# Spec m1/install-bundles

**Status:** Done · **Milestone:** M1 · **Depends on:** [m1/agent-enrollment](agent-enrollment.md), [m1/release-manifest](release-manifest.md) · [M1 index](README.md)

What the Add host flow gives you to paste on a machine, and what that sets up there: the agent installed from the distribution point, enrolled, running as a service, and reachable only from the hub. It ends in a bundle that, pasted on a Docker host, a systemd host or a Windows machine, leaves an enrolled agent the hub shows as up.

## Decisions

- **Arcane-style paste, shown once** ([ARCHITECTURE §7](../../ARCHITECTURE.md#registration-and-enrollment)): the hub generates the bundle text for the machine's platform, with the hub pin and the one-time token in it. It's shown once, at registration or when a new token is issued.
  - **Docker hosts and container-based appliances** (including TrueNAS custom apps): a `compose.yaml`, with the agent image pinned by digest.
  - **systemd hosts:** a shell install command. **Windows:** a PowerShell install command.
- **The agent comes from the distribution point** (ARCHITECTURE §4), a registry holding signed builds that every zone may reach, configured in the hub as two settings, the release files URL and the agent image repository ([m1/release-manifest](release-manifest.md)). For the reference deployment it's GitHub Releases and public GHCR (ARCHITECTURE §17).
- **Integrity comes from the signed release manifest:** the hub has verified it ([m1/release-manifest](release-manifest.md)), and the bundle pins the image digest or the binary's SHA-256 from it. A compromised distribution point can make installs fail, but can't substitute an agent.
- **Every bundle is complete as pasted.** The install command is the whole script, with every value written into it; nothing is piped from a download into a shell. Only strictly formatted values go in (pin, token, hashes, URL, port, hub address), each validated first; the display name and other free text never do.
- **The installers change only what the agent needs.** No Linux firewall changes (a firewall there is the user's to configure). On Windows, where the firewall is on by default, a rule allows the agent port from the hub's address only.
- **The hub's address as agents see it is a setting**, not detected: from inside a container the hub can't reliably know the address its connections arrive from.
- **Platform locations:**
  - **Linux:** binary `/usr/local/bin/elohim-agent`, state `/var/lib/elohim-agent` (root only), a systemd service running as root.
  - **Windows:** binary under `C:\Program Files\Elohim`, state `C:\Program Files\Elohim\state` (SYSTEM and Administrators only; moved out of `C:\ProgramData` after the first real install, ruled by the owner, 2026-12-19, see task e below), a Windows service running as LocalSystem.
  - **Docker:** state in a named volume.
- **Amended after agreement (2026-12-16):** the single distribution point URL became two settings, owned by `m1/release-manifest`, because Forgejo serves files and images at different addresses. AC 1 changed to match. AC 8's systemd unit now restarts the agent on failure, which agent updates rely on (`m1/agent-update`).
- **Removing the agent from a machine is part of this spec** (added by the owner, 2026-12-19; ACs 13–15). Doing it from Elohim's UI, and deleting the machine in the hub, come in a later milestone; until then a removed machine stays in the hub as down.
  - **Linux and Windows: one fixed block to paste,** the same for every machine and release: no token, no address, nothing from the hub, and nothing is downloaded. So it works when the hub or the agent is broken or gone. Not a command of the agent, which couldn't do that, and which can't delete its own running program on Windows.
  - **Docker: one documented command,** since Compose knows what belongs to the agent.
  - **It removes only what the installers create,** by its exact names, and prints each thing it removes. What isn't there is skipped, so it can be pasted twice and cleans up after a failed install. A folder shared with anything else is removed only if it's empty.
  - **Log entries stay** (the journal, the Application log): they belong to the machine's history.
  - **The texts live beside the installers** (`internal/hub/bundles`), where the same checks run on them, and are shown in [removing-the-agent.md](../../removing-the-agent.md); a test keeps the two the same. A later UI shows the same files.
  - **On Windows the agent doesn't create a missing state folder** (from the review of task e's follow-up, built with task f): Go ignores a folder's mode there, so after someone deletes the folder the agent would make one that every user can read, and store its key in it. It fails with a message that says to install it again.
- **Settled before building task f (ACs 13–15)** *(pre-build question pass, 2026-12-19)*:
  - **Compose file:** it gets the project name `elohim-agent`. Compose otherwise names the project after the folder, and from a moved or renamed folder `down` misses the container or leaves the volume with the agent's key, without failing. The docs add: delete `compose.yaml` yourself; on TrueNAS delete the app with its images and volumes (checked in the trial there); installing again needs a new token.
  - **Both scripts:**
    - They're one block, so half a paste does nothing. The Linux one has its own heredoc word, so that it can't end a half-pasted installer.
    - A step that fails doesn't stop the rest. At the end the script looks at everything again, lists what's left and why, and fails if anything is. "Removed", "wasn't there" and "couldn't be looked up" are told apart.
    - If nothing was there, it says so, and that an agent in Docker is removed with the Compose command. It doesn't look for Docker itself.
    - Nothing is ended by name, only by service or by the exact path of our program.
  - **Linux:**
    - Root and systemd are required, as for installing. systemd ends the service's processes, after its usual timeout by force.
    - The installer's temporary files get the endings `.new.XXXXXX`, so the removal can't hit someone's `elohim-agent.backup`.
    - A state folder that's a link isn't followed (see below). On a mount point only the contents go, never across into another file system.
    - A drop-in folder `elohim-agent.service.d` isn't ours: it stays and is named.
  - **Windows:**
    - The installer's checks come first: language mode, Windows PowerShell, 64-bit, administrator.
    - The stop is requested without waiting (`-NoWait`), then the process gets 30 seconds. The installer does the same from now on, because `Stop-Service` can wait forever.
    - The service is deleted before a process that's still there is ended, or Windows would start it again. Only a process running from exactly our path is ended.
    - A service that Windows keeps until a window closes is listed as left, with the advice to close Services or restart.
    - The state folder is deleted without going through links; the outer folder only if it's empty. Of files there, only `elohim-agent.exe`, `.exe.new` and `.exe.old` (the planned update's) are ours. Deleting is tried again for a few seconds, since scanners hold files briefly.
    - The event source goes too, so Event Viewer shows the old entries with a note that it has no description for them. The docs say so.
  - **Not cleaned up, and in the docs:** a download left in the temporary folder by an install whose window was closed.
  - *Settled while building task f:*
    - **Something mounted inside the Linux state folder:** only the files directly in the folder go, the agent's key among them, because `rm` would also empty a folder of the same file system that's mounted there. The folder is listed as left until that's unmounted. If the state folder is itself a mount point, its contents go and the empty folder is listed as left.
    - **A state folder that's a link to a folder with anything in it stays, on both systems,** and is listed as left: the agent's key is in there, and "removed" would be wrong. The message names the folder it leads to and says to delete that, then paste again. A link that leads nowhere or to an empty folder is removed. The block then says where it led, and that the key may still be there if that's on a disk that isn't connected. Both docs sections say so.
    - **On Linux, a process that runs our binary outside the service** is listed as left with its process ID, and not ended. It's found by the exact path of its program.
    - **Disabling removes every link to our unit,** also one that someone added, since it would lead nowhere. The docs say so.
    - **A state folder someone moved by changing the service's command line isn't looked for.** The docs say to delete it yourself.
    - **The block also finishes a removal that someone began by hand** (added by the owner, 2026-12-19): say they deleted the service themselves, with the agent stopped or still running, and only later see in the hub that there's a block for this. It then removes the rest and says so; a missing service isn't a problem to report. For the later milestone: the hub offers the block for a machine that's down too, and says that it's also right for one where the service is gone already.
    - **What others added isn't a failure:** files in `C:\Program Files\Elohim` that aren't ours, and a drop-in folder on Linux, stay and are named.
    - **The Windows block reports a failure in warnings,** as the installer does, so the window stays open. The Linux one also ends with an error code.
    - **If Windows refuses to delete the service,** a process that won't stop is left running and listed, since Windows would start it again.
- **Known gap: no real Windows install is tested.** CI is Linux, so the PowerShell installer is tested by static analysis and with Windows cmdlets mocked. Its first real run is on a real Windows host. Windows Sandbox (built into Windows 11 Pro) is a possible later check that needs no VM. Raise this before the first Windows deployment.
- **Build order** *(2026-12-18)*: task a (ACs 5–6), b (ACs 1–4, with the compose text), c (AC 7), d (ACs 8–9) and e (ACs 10–12). a and b run in parallel; d follows b and builds the container harness; c and e follow a, and c reuses that harness. Task f (ACs 13–15) follows e. Task b's API knows only the platform `docker`; d adds `linux` and e adds `windows`, each with its part of ACs 1, 3 and 4, so no unfinished installer is ever on `main`.
- **Settled before building, for every task** *(pre-build question passes, 2026-12-18)*:
  - **Writing values into a bundle** is the one place where values go into executable text, against `security.md`'s general rule, on these terms: the generator checks every value itself against an allowlist without characters that mean something to a shell, PowerShell or YAML, and never trusts what's stored; each value is a quoted literal, in the scripts assigned once in a block at the top; the rest is fixed text. A hostile value for each is tested to be refused.
  - **Values:** pin, token, hashes, image digest, image repository, download URLs (release files URL, `v<version>`, the manifest's file name), the machine's registered agent port (always written, 7475 included) and, for Windows, the hub address. Never the machine's ID, address or name, or a time.
  - **The release files URL's rule is narrowed** (amends `m1/release-manifest`): the host may hold only letters, digits, `.`, `_` and `-` (or be an IPv6 address in brackets), then an optional port, then a path of letters, digits and `.`, `_`, `~`, `-`, `/`. As validated before, it could carry a quote or `$(…)` into a script that runs as root. A stored value outside the rule counts as a missing setting everywhere the settings are read, the API included; it stays in the database until it's changed, so the audit entry shows it.
  - **The pasted text:** shell, a quoted heredoc into a child `sh`, with the body in a function called on its last line; PowerShell, one `& { … }` block. So a failure never closes the user's shell or lets the remaining lines run, and half a paste runs nothing. Compose is only file content, so it also works as a TrueNAS custom app. All are ASCII with LF and end in one newline; the PowerShell text has no blank lines and no tabs.
  - **The token is never an argument of a command,** which other users could list: the installers pass it to `enroll` as `ELOHIM_AGENT_TOKEN`. It does stay in the shell's history and in `compose.yaml`; accepted, since it works once and for 15 minutes.
  - **Enrolling is the last step before starting the service,** after binary, service and firewall rule. `enroll` ends the old identity, so a failure in any earlier step leaves a working agent's identity whole.
  - **No rollback:** every step can be repeated, and a failure says which step failed and to run the bundle again. A rerun stops the service before it changes anything; if a later step fails, it tries to start the service again.
  - **Templates** are files embedded by `internal/hub/bundles`, with the expected files beside them. `deploy/` holds only the agent's Dockerfile.
  - **Container tests** have the build tag `integration` and a task of their own that `task check` runs. They fail, not skip, without Docker; drive the `docker` command without a new library; pin images by digest; and remove what they created by ID, with no fixed host ports, so worktrees can run side by side. The hub runs in the test process, through the seam `m1/release-manifest` built for this, and dials the container's own address.
- **Settled before building task a (ACs 5–6)** *(2026-12-18)*:
  - **When `run` enrolls by itself:**

    | State folder | Variables | What happens |
    |---|---|---|
    | no state file | both | enrolls |
    | pending | same pin and token | kept as it is, nothing written |
    | pending | another pin or token | enrolls again with a new key |
    | enrolled | the token it used | kept; a pin that differs gets a warning |
    | enrolled | another token | enrolls again, logged as a warning |
    | enrolled, no recorded token hash | both | kept, with a warning |
    | invalid or unreadable | any | exits with today's error, never overwritten |
    | any | one missing, or one malformed | configuration error that quotes no value |

  - **`elohim-agent enroll` with the token the agent already used changes nothing** (ruled by the owner, 2026-12-19; amends `m1/agent-enrollment` AC 8): it says so and succeeds, so pasting the same bundle twice is harmless and the rest of the installer runs as usual. The same goes for a pending enrollment with the same pin and token. Any other token still replaces the old identity at once. Unlike `run`, `enroll` also replaces a state that is invalid or has no recorded token hash: it's the way to repair one.
  - **Never overwriting an invalid state** matters after an old compose file puts an older agent back: it would read a newer state file as invalid and wipe a good identity.
  - **Known limit:** starting an *older* bundle's compose file after a later re-enrollment re-enrolls with its spent token and takes the machine offline until a new token is issued. One stored hash can't tell older from newer.
  - **Variables only:** `run` gets no `--hub-pin` or `--token` flag.
  - **The state folder stays without a default in the binary;** the image, the unit and the Windows service each pass it.
  - **Exit codes:** 0 only after a requested stop, 1 for an error, 2 for wrong usage, as today. `m1/agent-update` picks its own from 3 up.
  - **Windows service:** recognised by `svc.IsWindowsService()`, for `run` only, with no flag. Start pending at once; running once the listener is bound. Stop and system shutdown are both a requested stop, reported as stop pending while the agent finishes. Any other end, also before it was running, exits the process with a non-zero code **without reporting "stopped"**: that is what Windows counts as a failure and restarts. `m1/agent-update` AC 7 has to end the same way.
  - **A Windows service logs to the Event Log** (ruled by the owner, 2026-12-19), since Windows drops what a service prints: the Application log, source `elohim-agent`, one event per log record with the same JSON text, except that `%` is written as its JSON escape `\u0025` (Event Viewer would expand a `%1` in the text), its level as information, warning or error, event ID 1. A log that can't be written never stops the agent.
  - *Settled while building task a:* `enroll` with the used token but another pin changes nothing and warns, as `run` does. An error after a stop was requested is reported as stopped, with its exit code, so Windows doesn't restart an agent it was told to stop. Enrolling comes before binding the listener, so with a new token and the port in use the old identity is already gone; the agent keeps retrying with the new one. The service handles no signals: Go turns Windows' "a user logged off" into SIGTERM, which would stop the agent.
  - **Known limits on Windows:** ordinary users of the machine can read the Application log and write entries under the agent's source name, so the agent's log is neither confidential nor proof of anything, and nothing may read it as trusted input (accepted: no secret is ever logged); a crash of the Go runtime is restarted but not logged; an event over 31,839 characters is lost. Whether Windows also restarts an agent that ends before it reported running isn't documented: the first real install checks it, by starting the service with its port in use.
  - **Tested on Linux,** as the Windows collector is: the logic is a function without a build tag, taking the service manager's requests and returning its statuses; only a thin adapter to `golang.org/x/sys/windows/svc` (already a dependency) is untested, part of the known gap.
- **Settled before building task b (ACs 1–4)** *(2026-12-18)*:
  - **A bundle that can't be made never blocks the machine or the token:** `m1/host-screens` already decided that a missing setting doesn't block Save. Both endpoints always return pin, token and expiry, plus either `bundle` or `bundleProblem`, a problem-details object with status 409. That also keeps a hub built from source usable for development: it has no release, so never a bundle.
  - **The one exception:** a value of the hub's own that isn't in its format (pin, token, port, digest) is a defect, not a problem to report, and answers with a 500, also after the machine was stored. The settings are read before anything is stored, so failing to read them costs no token.
  - **`bundleProblem`** has a `code` (`settingMissing`, `noVerifiedRelease`, `artifactMissing`) and, for the first, every missing setting by its API name. Checked in that order. Compose needs the release files URL only through the release: without a verified release, an unset URL is the missing setting, except on a development build, which no setting helps. *Settled in review of task b:* a URL that was just set isn't missing, even while the release status still says `notConfigured`: until the first fetch ends, that's `noVerifiedRelease` without a reason. `noVerifiedRelease` carries the release status' reason code.
  - **`platform` is required** on both endpoints. The machine keeps the last one, in a nullable column, and the machine list returns it: `m1/host-screens` filters by it and needs it to issue a new token. It joins both audit entries' details.
  - **Not returned again:** no endpoint repeats a bundle, and neither bundle nor token reaches a log or an audit entry.
  - **The hub address** (`hubAddress`) is one IP address, v4 or v6, in canonical form; loopback is allowed; unspecified, multicast and zoned addresses are refused, and names too: Windows Firewall rules take only addresses. Changing it later doesn't change the rules on installed Windows machines, which need a new bundle pasted: the setting's description in the API says so, and the screen that edits it has to.
  - **No artifact for the platform** can't happen with a manifest that parses, so it's tested on the generator with a release built by hand. A Linux bundle needs both architectures.
- **Settled before building task c (AC 7)** *(2026-12-18)*:
  - **Hosts with systemd only in M1** (Debian, Ubuntu, Raspberry Pi OS, TrueNAS): Docker refuses `rslave` when `/` isn't a shared mount, which systemd makes it. The file's header comment says so.
  - **The file:** Compose v2, long mount syntax, `create_host_path: false` so a missing socket fails instead of leaving a folder on the host; sockets at their usual paths; the host root at `/host`; `restart: unless-stopped`; a volume with the fixed name `elohim-agent-state`, so moving the file doesn't lose the identity; no container name (the project got the fixed name `elohim-agent` with task f, see below); every value double-quoted.
  - **No `security_opt` or capabilities:** M1 needs none. For M7's Services module: AppArmor on Ubuntu may refuse D-Bus calls from the container.
  - **Known limits:** before kernel 5.12 Docker can't make the filesystems below `/` read-only too, and on any kernel a filesystem the host mounts later is writable through the agent's mount (accepted: the agent is root and holds the Docker socket, so read-only guards against mistakes, not against the agent); rootless Docker, Podman and hosts enforcing SELinux are unsupported.
  - **This task creates `deploy/agent.Dockerfile`:** `scratch` plus the release's own binary, copied rather than compiled in the image, so the image holds the bytes the manifest hashes. `docs/process/release.md` changes to match. The image sets the command and the state folder, mode `0700`.
  - **The connection report reads through the host root too,** or every Docker host would report the image's OS and a Raspberry Pi no model. The device-tree model is read below `sys/firmware/devicetree`, since the usual link leads out of the host root. The hostname stays the container's, which with host networking is the host's.
  - **The test's host is a Docker-in-Docker container,** never the developer's machine: the compose file runs inside it, with a registry on the same network. Besides enrolling, the test checks the running container's mounts, propagation, namespaces and restart policy, and that the report names that host's OS.
  - **TrueNAS:** its docs don't say whether host namespaces work in custom apps. They do, as the [trial](install-bundles-trials.md#results) showed.
  - *Settled while building task c:* the compose file ran unchanged on its first real run. The test's Docker host isn't `--privileged`, but needs `CAP_SYS_ADMIN`, `CAP_NET_ADMIN`, and Docker's system call filter and AppArmor off. That makes it no security boundary: root in it could change the development machine's kernel settings, so only our own code runs in it. An empty file stands in for the D-Bus socket, which the agent doesn't use yet.
- **Settled before building task d (ACs 8–9)** *(2026-12-18)*:
  - **Root:** no `sudo` in the bundle (Debian may not have it); without root it stops and says to open a root shell. Pasting is supported in bash, zsh, dash and ksh.
  - **Download:** `curl`, or `wget` where there is none (a standard Debian has only `wget`), else it stops; nothing is installed. Redirects are followed only to known servers (since m1/agent-update AC 14); the hash is what protects the install. No switch turns certificate checks off.
  - **Order:** checks, download to a temporary file beside the binary, hash, unit, stop, binary moved into place by rename, state folder, enable, enroll, restart, then a check that the service stays active. The temporary file is removed on every exit and doesn't count as a change.
  - **Unit:** `/etc/systemd/system/elohim-agent.service`; `Restart=on-failure` with `RestartSec=5`, which never reaches systemd's start limit, so a failing agent keeps being retried; no token, no pin, and no sandboxing, which would block agent updates and later modules.
  - **Modes are set on every run:** binary `0755`, unit `0644`, state folder `0700`, all owned by root, under `umask 077`.
  - **`uname -m`:** `x86_64` is amd64, `aarch64` and `arm64` are arm64, anything else stops.
  - **Tests** generate the bundle through the real API. The rerun uses a second build and a new token and checks hash, process, certificate and that there's one unit. The mismatch runs on a clean host and over a working agent. Only Debian is tested; the docs say so.
  - **`shellcheck`** checks the script's body, since it doesn't look inside a quoted heredoc.
  - *Settled while building task d:* the script always needs the release files URL, so a development build without one reports the missing setting here. The unit is written before the old agent is stopped, in one rename. After a failure the old agent is started again if it was running, or if systemd was about to restart it. The download stops at 200 MiB, and after 30 seconds without a connection or with next to no data (`wget` only notices none at all, and doesn't try again), so a hostile distribution point can't fill the disk or hang the install, and the last line names the port a firewall has to let in.
  - **Test containers** run systemd without `--privileged`: `CAP_SYS_ADMIN` only to make the container's own cgroups writable, dropped before systemd starts, and AppArmor off for the container, since Docker's profile refuses every mount. GitHub's runners haven't run them yet; the first CI run shows whether that's enough there.
- **Settled before building task e (ACs 10–12)** *(2026-12-18)*:
  - **The state folder is locked before any secret is written:** only SYSTEM and Administrators may open it, by SID, since the names are translated. A test checks this comes before `enroll`. Where the folder is and how it's locked was settled again while building, see below.
  - **Checked first:** Administrator, 64-bit, and not Constrained Language Mode. Windows 10 and Server 2016 or later.
  - **Download** to the administrator's temporary folder, with TLS 1.2 added to what the session allows and `-UseBasicParsing`, without which an updated Windows PowerShell stops to ask. Redirects are followed only to known servers (since m1/agent-update AC 14); the hash protects the install.
  - **Order:** checks, download, hash, stop, folder and permissions, binary, service, firewall rule, enroll, start, then a check that it runs. The exit code of every native command is checked.
  - **Service** `elohim-agent`: created, or brought in line if it exists, never deleted; state folder and port are in its command line; on failure it restarts after 5 s, 5 s, then every 60 s.
  - **Event source:** the installer registers `elohim-agent` in the Application log with Windows' own message file (`EventCreate.exe`), and its failure messages give the `Get-WinEvent` command that shows the agent's entries.
  - **Firewall rule** with the fixed name `elohim-agent`, on all profiles, replaced as a whole so a rerun resets it. The installer doesn't look at other rules: a block rule, or a policy that ignores local rules, wins over ours; the installer's last line says so.
  - **An unsigned binary** may be stopped by Defender or Smart App Control. The installer adds no exclusions and names security software when it can't read or run the file.
  - **Tests** run on the expected bundle, so on what's pasted. PSScriptAnalyzer fails on any finding, with its rules for compatibility with 5.1 on; Pester replaces Windows' commands with stand-ins, so a wrong parameter name can still pass. That belongs to the known gap. Versions are pinned, and a missing tool fails `task check`.
  - *Settled while building task e,* in place of what's said above where they differ:
    - **The download uses .NET's `HttpWebRequest`,** not `Invoke-WebRequest`, which in 5.1 limits neither size nor time: at most 200 MiB and 10 minutes, and 30 seconds of silence. It doesn't parse pages, so it can't stop to ask either.
    - **The state folder is in `C:\Program Files\Elohim`, beside the binary** (ruled by the owner, 2026-12-19). In `C:\ProgramData` every user may create folders, and whoever makes `C:\ProgramData\Elohim` first can swap it for a link, back and forth, while the installer checks it. The link needs a folder with exactly the installer's permissions to point at, and the first real install showed that Windows comes with several. PowerShell can't check a folder in a way that holds. In `C:\Program Files` only administrators can create anything, so nobody can prepare a folder or a link there.
    - **It's created with its final owner and permissions in one step** (.NET's `Directory.CreateDirectory` with a `DirectorySecurity`), never created and locked afterwards: everyone may read what's in `C:\Program Files`, and the agent's key must never be readable. `C:\Program Files\Elohim` is created first, with the permissions it inherits.
    - **The installer never takes over or changes a state folder that's already there.** After creating, it checks the folder and goes on only if it's owned by LocalSystem or the Administrators group, and gives full access to those two and nothing to anyone else, with nothing inherited. That's what an earlier install leaves. Anything else is refused with a message saying so. Links aren't looked for, and what's inside a folder that passes isn't checked: only administrators could have put either there. How an administrator set up `C:\Program Files\Elohim` itself isn't checked either. Nothing moves or removes a state folder in the old place: the only install that had one was in Windows Sandbox, and is gone.
    - **Windows' folders are looked up through .NET** (`Environment.GetFolderPath` and `Environment.SystemDirectory`), not through `$env:ProgramFiles` and `$env:SystemRoot`: any program of the same administrator can override those for later sessions, elevated ones included.
    - **Programs running as the same administrator without elevation aren't a boundary we can hold** (they can change what that administrator's PowerShell loads), but the installer doesn't rely on them where that's cheap: the hash check in place below, and no folder owned by the administrator's own account.
    - **The hash is checked again on the copy in `C:\Program Files`,** before it's renamed into place: the temporary folder is open to every program of that administrator, elevated or not.
    - **PowerShell 7 is refused first thing,** with a message to use Windows PowerShell: it can't create a folder with its permissions, and it would fail only after stopping the agent.
    - **x64 only;** ARM64 and 32-bit PowerShell are refused. The check is on PowerShell itself: the emulated x64 one on an ARM machine passes and gets the emulated agent, which is untested. Failures print what went wrong and end the block without closing the window. With script block logging on, Windows logs the token too (accepted: it works once, for 15 minutes).
    - **The generator checks the hub address as strictly as the setting does:** canonical text, not IPv4-mapped, no zone, not unspecified, not multicast.
    - **The agent that was running is started again after any failure,** also when restarting it is what failed, as on Linux.
    - **A wrong parameter name is caught** after all, by PSScriptAnalyzer's profiles of two systems with 5.1. What no test here can show is on the [checklist for the first real install](install-bundles-trials.md).

## Acceptance criteria

### Hub

1. A hub setting, set through the API and audited: the hub address agents see. Generating a bundle fails with a problem-details error naming the missing setting when one it needs is unset: the release files URL for shell and PowerShell bundles, the agent image repository for compose bundles (both from `m1/release-manifest`), and the hub address for Windows bundles. The machine is still registered and the token still issued; the error comes beside them (see Decisions).
2. Registering a machine and issuing a new token (`m1/agent-enrollment` ACs 4–5) take a platform (`docker`, `linux`, `windows`) and return the bundle text for it, alongside the token and only then.
3. Bundles pin the agent from the hub's current verified release (`m1/release-manifest`): the compose file references the image by digest, and the scripts carry each binary's SHA-256 (both Linux architectures in the shell script, which picks one by `uname -m`). If that release has no artifact for the platform, or there is no verified release, generation fails with 409, in the same place.
4. Every value written into a bundle is validated for its format first. Generated bundles are tested against expected files, and a test shows that a machine's display name never appears in any bundle.

### Agent

5. When `elohim-agent run` starts with an empty state folder and `ELOHIM_AGENT_HUB_PIN` and `ELOHIM_AGENT_TOKEN` set, it enrolls first, exactly as `elohim-agent enroll` does. On later starts it ignores a token it has already used; a different token re-enrolls it. Decisions has the full table.
6. The agent stops cleanly on SIGTERM and on a Windows service stop request, and runs as a Windows service when started by the service manager.

### Docker

7. The compose file runs the agent with the host's network and process namespaces, the host root mounted read-only (with `rslave`, so filesystems the host mounts later are seen, and `ELOHIM_AGENT_HOST_ROOT` set to it), the Docker socket and the D-Bus system socket, its state in a named volume, and automatic restart. An integration test brings it up in containers against a test hub and a test registry, and the agent enrolls.

### Linux

8. The shell installer is POSIX `sh`, passes `shellcheck`, and requires root and systemd. It downloads the binary to a temporary file and checks its SHA-256. On a mismatch it stops without changing anything. Otherwise it installs the binary and state folder at the decided locations, runs `elohim-agent enroll`, and installs, enables and starts a systemd unit that restarts the agent on failure.
9. Running it again replaces the binary and re-enrolls, without leaving a second unit behind. Tests in a Debian container with systemd cover a clean install, a rerun and a hash mismatch.

### Windows

10. The PowerShell installer runs on Windows PowerShell 5.1 and requires Administrator. It downloads the binary, checks its SHA-256 with `Get-FileHash` and stops without changing anything on a mismatch. Otherwise it installs to the decided locations, restricts the state folder's permissions to SYSTEM and Administrators (inheritance removed), runs `elohim-agent enroll`, and registers an automatic-start service as LocalSystem that restarts on failure.
11. It creates or updates one inbound firewall rule: TCP on the agent port, from the hub address only. Running it again replaces the binary, re-enrolls and updates the rule rather than adding a second one.
12. The installer passes PSScriptAnalyzer with no errors, and Pester tests with Windows cmdlets mocked check every step and its arguments, including the hash mismatch. Both run in `task check` on Linux (`pwsh`).

### Removal

13. `docker compose down --volumes --rmi all`, run beside the `compose.yaml`, removes the agent's container, its state volume and its image. (Amended by [m1/agent-update](agent-update.md): a second command removes the images of an updated agent.) The documentation gives the command, and the integration test of AC 7 ends with it.
14. The Linux removal block is POSIX `sh`, passes `shellcheck` and requires root. It stops and disables the service and removes the unit, the binary and the state folder. Tests in the Debian container cover removal after an install, a second paste, removal after an install that failed halfway, and a new install afterwards.
15. The Windows removal block runs on Windows PowerShell 5.1 and requires Administrator. It stops the service and waits for its process to end, then removes the service, the firewall rule, the event source, the state folder and the binary, and `C:\Program Files\Elohim` if nothing else is in it. If something can't be removed it goes on with the rest, and says at the end what is left. It passes PSScriptAnalyzer, and Pester tests with stand-ins cover a full removal, a second paste, a half-finished install and a step that fails.

## Out of scope

- Removing an agent from the UI, deleting a machine in the hub, Linux firewall rules, and macOS/FreeBSD.
- The Add host UI itself (`m1/host-screens`).
- Updating installed agents ([m1/agent-update](agent-update.md)).
- A real Windows install in CI (see the known gap).
