# Trials on real machines: m1/agent-update

What the tests can't show, because they use containers and stand-ins. Each run on a real machine needs the user's OK first. The spec is [agent-update](agent-update.md).

## Windows

With a trial hub and two signed trial releases, in Windows Sandbox, before the Windows part is merged:

1. An agent installed from a bundle updates to the second release and reconnects, with its enrollment, and the hub no longer shows an update.
2. `elohim-agent.exe.old` is gone after the start, and `elohim-agent.exe.new` too. Ordinary users may only read and run the new program.
3. A second update right after it works.
4. A download with a wrong hash, and one that breaks off, change nothing, and the hub shows the reason.
5. Stopping the service during a download stops it at once, leaves no file behind, and Windows doesn't start it again.
6. The removal block, pasted during a download and after an update, leaves nothing.
7. An agent started by hand, in a console, fails an update with `notRestartable`, changes nothing and doesn't delete `.old`.

## Results

**2026-12-19, Windows Sandbox (Windows 11, build 26100), before anything was built, with a stand-in service that swaps its own program as LocalSystem:**

- **No replacement in one step:** renaming the new file over the running program is refused (error 5), with `MoveFileEx` and with POSIX semantics. Renaming the running program away and the new one into place works, within a millisecond.
- **With no file at the service's path,** Windows tries to start the service once, after its usual delay, logs event 7000, and gives up. It doesn't try again when the file is back; starting the service by hand works.
- **The old program** can't be deleted or replaced while it runs, and an update started then leaves everything as it was. It can be deleted as soon as the new one starts.
- **What a process whose file was renamed reports:** `Win32_Process.ExecutablePath`, `Get-Process` and Go's `os.Executable` go on giving the path it was started from; only `QueryFullProcessImageName` gives the new name. So the removal block finds such a process: it ended one, and removed `.exe`, `.new` and `.old`.
- **Exit code 10 without "stopped"** restarts the service after 5, 5 and then 60 seconds, so a third update within a day takes a minute longer.
- The new program gets the permissions that the installed one had.
- **Not shown:** Microsoft Defender, which doesn't run in the sandbox, and Smart App Control.
