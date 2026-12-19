# Trials on real machines: m1/install-bundles

What the tests can't show, because they use containers and stand-ins. Each run on a real machine needs the user's OK first. The spec is [install-bundles](install-bundles.md).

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
15. The undo commands below remove everything:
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

**Undo,** in Windows PowerShell as administrator, leaving out a folder that was there before. Then remove the machine in Elohim.

```powershell
Stop-Service elohim-agent
sc.exe delete elohim-agent
Remove-NetFirewallRule -Name elohim-agent
Remove-Item -Recurse 'HKLM:\SYSTEM\CurrentControlSet\Services\EventLog\Application\elohim-agent'
Remove-Item -Recurse 'C:\Program Files\Elohim'
```

## TrueNAS

1. The custom app accepts the compose text, its `name:` included, and the agent enrolls.
2. Deleting the app with its images and volumes removes the container, the image and the volume `elohim-agent-state`. If not, `docs/removing-the-agent.md` needs another way.

## Results

**2026-12-19, Windows Sandbox (Windows 11, build 26100), first install, with the state still in `C:\ProgramData\Elohim\agent`:** steps 1, 3, 5, 6 and 8 as expected, and the hub showed the machine as up within five seconds of the download.

- Both folders got exactly `D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)` with the owner `BA`.
- Ordinary users may create folders in `C:\ProgramData` and get write access to them, as the security review assumed.
- Windows comes with folders that have exactly these permissions, such as `C:\PerfLogs\Admin` and `C:\Windows\SystemTemp`. A race that the spec had accepted needed one, so the state moved to `C:\Program Files` afterwards.
- Not shown here: whether Microsoft Defender or Smart App Control leaves the binary alone (step 2), and steps 7 and 9 to 13.

**2026-12-19, a Windows 11 PC in daily use, step 14 only:** with the three variables overridden in the session, both lookups gave Windows' own folders, in Windows PowerShell 5.1 (the one the installer runs in) and in PowerShell 7.6. An override under `HKCU\Environment` reaches a program only as such a variable, so that part needn't be tried separately.
