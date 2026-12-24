# Trials on real machines: m1/install-bundles

What the tests can't show, because they use containers and stand-ins. Each run on a real machine needs the user's OK first. The spec is [install-bundles](install-bundles.md).

*(Amended by [m2/ci](../m2/ci.md), 2026-12-24: GitHub's Windows machine now tests a part of the Windows list with every push to `main` and every pull request: the permissions in steps 3 and 4, the service in step 5 but for its restart times, the firewall rule in step 6, the second install in step 9, the killed agent in step 11, the wrong hash in step 12, and in steps 15 and 16 the removal, run once and then a second time. The test runs the blocks from files, so pasting them into a console is still tried by hand. So is the rest of the list: that machine has no hub, no restart and no other machine beside it, Microsoft Defender is off, and it runs Windows Server 2025.)*

## Windows installer

On a throwaway Windows first (Windows Sandbox). Note beforehand whether `C:\Program Files\Elohim` exists.

1. The whole paste runs in the Windows PowerShell 5.1 console, with no prompts and nothing run early.
2. The download works with the machine's TLS and proxy settings. Defender or Smart App Control leaves the binary alone.
3. After a first install, and again after a rerun, `(Get-Acl 'C:\Program Files\Elohim\state').Sddl` shows:
   - the owner `BA` or `SY`;
   - a `D:` part whose flags include `P` (`AI` beside it is fine);
   - exactly `(A;OICI;FA;;;SY)` and `(A;OICI;FA;;;BA)`, in either order. The group (`G:`) doesn't matter.

   With anything else, the installer refuses its own folder.
4. `icacls 'C:\Program Files\Elohim'` lets ordinary users read and run, and nothing more. Nothing is left in `C:\ProgramData`.
5. `sc.exe qc elohim-agent` shows the quoted path, automatic start and LocalSystem; `sc.exe qfailure elohim-agent` shows 5 s, 5 s and 60 s.
6. `Get-NetFirewallRule -Name elohim-agent`, with `Get-NetFirewallAddressFilter` and `Get-NetFirewallPortFilter`, shows one rule: the port, from the hub's address only.
7. The hub shows the machine as up, and a third machine can't reach the port.
8. `Get-WinEvent -FilterHashtable @{ LogName = 'Application'; ProviderName = 'elohim-agent' }` shows readable text.
9. Pasting a new bundle leaves one service and one rule, and the agent enrolls again.
10. With `C:\Program Files\Elohim\state` made by hand on a clean machine, the installer refuses and leaves the folder as it was.
11. Windows restarts the agent after its process is killed. Also start the service with its port in use.
12. Nothing changes when one digit of the hash is different, without administrator rights, or in PowerShell 7 with an agent running.
13. The agent comes back after a reboot.
14. `$env:ProgramFiles = 'C:\x'; $env:ProgramW6432 = 'C:\x'; $env:SystemRoot = 'C:\x'; [Environment]::GetFolderPath('ProgramFiles'); [Environment]::SystemDirectory` prints Windows' own folders, not `C:\x`. The same holds in an elevated window after setting `ProgramFiles` under `HKCU\Environment` and signing in again. If not, the installer has to read `ProgramFilesDir` under `HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion` instead.
15. The undo block below removes everything:
    - the service, the process, the firewall rule, the event source and `C:\Program Files\Elohim` are gone, and still gone after a reboot;
    - the port is closed, and the hub shows the machine as down;
    - pasting a new bundle afterwards installs the agent again.
16. The undo block in awkward cases:
    - pasted a second time, it finds nothing to remove;
    - with the service already deleted by hand (`sc.exe delete elohim-agent`), once after stopping it and once with the agent running, it removes the rest and says so;
    - with the Services window open, it says if the service is left, and a second paste after closing the window finishes;
    - with `C:\Program Files\Elohim\state` replaced by a junction to a folder with files in it, the junction and the folder stay and are named;
    - after a half-finished install it removes what is there;
    - old entries in Event Viewer stay readable.
17. After `Set-StrictMode -Version Latest` in the same window, both blocks still work.
18. With the state folder deleted and the service started, the agent doesn't create the folder again, and its log says to install it again.

**Undo** with the block for Windows in [removing-the-agent.md](../../removing-the-agent.md#windows).

## Linux installer and Docker

On a machine with systemd and Docker, with a trial hub, download server and image registry on the machine itself.

1. A first install, and a second one over it: the service starts with the machine, only root can open the state folder, and the hub gets metrics.
2. The agent runs again after it is killed, and after its port was in use.
3. Nothing changes with one wrong digit in the hash, or without root.
4. The removal leaves nothing, pasted once or twice. The same with the service deleted by hand, stopped or running.
5. With the state folder replaced by a link, the removal names what is left, and finishes once the link is gone.
6. In Docker: `docker compose up`, a killed agent, and `docker compose down --volumes --rmi all` after the compose file moved.
7. After a restart the agent runs, and the hub connects again with no new token.
8. The removal pasted by hand into a root shell. Services, programs, containers, images, volumes and networks are then as before.

## TrueNAS

1. The custom app accepts the compose text, its `name:` included, and the agent enrolls.
2. Deleting the app with its images and volumes removes the container, the image and the volume `elohim-agent-state`. If not, `docs/removing-the-agent.md` needs another way.

From TrueNAS's source, read on 2026-12-19 and not tried:

- Versions 25.10.10 and 27.0.1 take any text that `docker compose config` accepts. They start it under their own project name, `ix-` and the app's name. Deleting the app always deletes its volumes, and its images only if that is chosen.
- **Version 28 will refuse the app on a machine with an SMB or NFS share:** it checks an app's host paths against the shares ([truenas/middleware#20298](https://github.com/truenas/middleware/pull/20298)), and ours is `/`. It can be overridden, so far only through the API; a way in the UI is planned. An app that is already installed gets an alert.

## Results

**2026-12-19, Windows Sandbox (Windows 11, build 26100), first install, with the state still in `C:\ProgramData\Elohim\agent`:** steps 1, 3, 5, 6 and 8 as expected, and the hub showed the machine as up within five seconds of the download.

- Both folders got exactly `D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)` with the owner `BA`.
- Ordinary users may create folders in `C:\ProgramData` and get write access to them, as the security review assumed.
- Windows comes with folders that have exactly these permissions, such as `C:\PerfLogs\Admin` and `C:\Windows\SystemTemp`. A race that the spec had accepted needed one, so the state moved to `C:\Program Files` afterwards.
- Not shown here: whether Microsoft Defender or Smart App Control leaves the binary alone (step 2), and steps 7 and 9 to 13.

**2026-12-19, a Windows 11 PC in daily use, step 14 only:** with the three variables overridden in the session, both lookups gave Windows' own folders, in Windows PowerShell 5.1 (the one the installer runs in) and in PowerShell 7.6. An override under `HKCU\Environment` reaches a program only as such a variable, so that part needn't be tried separately.

**2026-12-19, Windows Sandbox (Windows 11, build 26100), with the state in `C:\Program Files\Elohim\state` and the undo block:** steps 1, 3 to 6 and 8 to 18 as expected, except as noted below. The first install and one removal were pasted by hand; a script ran the other cases and checked each one.

- The state folder got exactly `D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)` with the owner `BA`, and ordinary users may only read and run what is in `C:\Program Files\Elohim`.
- A killed agent ran again after 4 seconds. With its port in use, Windows tried again after 5 and then 60 seconds, and it ran once the port was free.
- Windows accepts a stop for a service that `sc.exe delete` has marked while the agent runs, and the removal then finishes without a warning.
- `.Target` names where a junction leads, also when that folder is gone.
- With the Services window open, the service went at once. So nothing here has shown the message for a service that Windows keeps.
- After the removal, old log entries stay, without a message text but with the text in their data, as the docs say.
- After a restart the agent ran again with its enrollment, and after a removal and a restart nothing was back. **Not shown:** that the hub connects again after a restart, because the sandbox got a new address.
- **Also not shown:** whether Microsoft Defender or Smart App Control leaves the binary alone (step 2), and that a third machine can't reach the port (step 7).

**2026-12-19, a Raspberry Pi 5 in daily use (Debian 13, arm64, systemd 257, Docker 29.10), Linux installer and Docker:** all steps as expected. This was the first run on ARM. A script ran the cases and checked each one; the restart and the last removal were done by hand.

- The Pi's own containers kept running during the trial and came back after the restart.
- A first try stopped at step 6, because of the trial's own image registry: Docker falls back to a connection without TLS only if the answer looks like HTTP, and Python 3.13's server answers with a bare page. With TLS in the registry it worked. The bundle wasn't involved.
- **Not shown:** a hub, download or image on another machine, a firewall on the machine, and amd64 outside of containers.

**2026-12-19, a TrueNAS 25.10.8 in daily use, with a stand-in for the agent:** the compose text of a bundle, with a public busybox image in place of the agent's, which isn't published yet.

- The custom app accepted the text unchanged, its `name:` included.
- The container saw the host's processes and host name, read the host's disk without being able to write to it, found both sockets, and could write to its volume.
- Deleting the app with its images left no container, image or volume.
- TrueNAS names itself Debian 12 in `/etc/os-release`, so the hub will show it as that.
- **Not shown:** the agent itself enrolling and sending metrics from TrueNAS. That comes with the first published image.
