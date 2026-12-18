# Spec m1/install-bundles

**Status:** In build · **Milestone:** M1 · **Depends on:** [m1/agent-enrollment](agent-enrollment.md), [m1/release-manifest](release-manifest.md) · [M1 index](README.md)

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
  - **Windows:** binary under `C:\Program Files\Elohim`, state `C:\ProgramData\Elohim\agent` (SYSTEM and Administrators only), a Windows service running as LocalSystem.
  - **Docker:** state in a named volume.
- **Amended after agreement (2026-12-16):** the single distribution point URL became two settings, owned by `m1/release-manifest`, because Forgejo serves files and images at different addresses. AC 1 changed to match. AC 8's systemd unit now restarts the agent on failure, which agent updates rely on (`m1/agent-update`).
- **Known gap: no real Windows install is tested.** CI is Linux, so the PowerShell installer is tested by static analysis and with Windows cmdlets mocked. Its first real run is on a real Windows host. Windows Sandbox (built into Windows 11 Pro) is a possible later check that needs no VM. Raise this before the first Windows deployment.

## Acceptance criteria

### Hub

1. A hub setting, set through the API and audited: the hub address agents see. Generating a bundle fails with a problem-details error naming the missing setting when one it needs is unset: the release files URL for shell and PowerShell bundles, the agent image repository for compose bundles (both from `m1/release-manifest`), and the hub address for Windows bundles.
2. Registering a machine and issuing a new token (`m1/agent-enrollment` ACs 4–5) take a platform (`docker`, `linux`, `windows`) and return the bundle text for it, alongside the token and only then.
3. Bundles pin the agent from the hub's current verified release (`m1/release-manifest`): the compose file references the image by digest, and the scripts carry each binary's SHA-256 (both Linux architectures in the shell script, which picks one by `uname -m`). If that release has no artifact for the platform, generation fails with 409.
4. Every value written into a bundle is validated for its format first. Generated bundles are tested against expected files, and a test shows that a machine's display name never appears in any bundle.

### Agent

5. When `elohim-agent run` starts with an empty state folder and `ELOHIM_AGENT_HUB_PIN` and `ELOHIM_AGENT_TOKEN` set, it enrolls first, exactly as `elohim-agent enroll` does. On later starts it ignores a token it has already used; a different token re-enrolls it.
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

## Out of scope

- Uninstall commands, Linux firewall rules, and macOS/FreeBSD.
- The Add host UI itself (`m1/host-screens`).
- Updating installed agents ([m1/agent-update](agent-update.md)).
- A real Windows install in CI (see the known gap).
