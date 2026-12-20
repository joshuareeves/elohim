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

**2026-12-19, Windows Sandbox (Windows 11, build 26100), the reviewed agent of task c with a trial hub and four signed trial releases, all inside the sandbox and without a network:** every step of the checklist passed.

- **Updates:** three in a row, each with a new process, the same enrollment, only `elohim-agent.exe` left, and no update shown afterwards. The first was back after 7 seconds, the second after 54 and the third after 109: Windows waits 60 seconds from the third failure on, and the hub redials more and more slowly.
- **Permissions:** the new program lets ordinary users read and run it, as the installed one does. Only its primary group differs (SYSTEM), which plays no part in access.
- **A wrong hash and a download that breaks off** changed nothing; the hub showed `hashMismatch` and `downloadFailed`.
- **Stopping during a download** took 0.3 seconds and left no file. Windows hadn't started the service again 75 seconds later. After it was started by hand, the hub showed `interrupted`.
- **An agent started by hand** failed with `notRestartable` and left `.old` alone; the service deleted it at its next start.
- **The removal block** left nothing, during a download and 0.3 seconds after a swap. During the download it found the agent's process still there after waiting for it to stop, and ended it by force. Probable cause, not shown: `Wait-Process` may not be allowed to watch a process of LocalSystem, so it returns at once. The installer waits the same way.
- **Not shown:** Microsoft Defender and Smart App Control, and the agent's lines in the Application log, whose source the removal had deleted before the trial read it.
- **The trial hub** was a patched build: the hub is for Linux only and refuses to start on Windows.

**2026-12-19, Windows Sandbox (Windows 11, build 26100), before anything was built, with a stand-in service that swaps its own program as LocalSystem:**

- **No replacement in one step:** renaming the new file over the running program is refused (error 5), with `MoveFileEx` and with POSIX semantics. Renaming the running program away and the new one into place works, within a millisecond.
- **With no file at the service's path,** Windows tries to start the service once, after its usual delay, logs event 7000, and gives up. It doesn't try again when the file is back; starting the service by hand works.
- **The old program** can't be deleted or replaced while it runs, and an update started then leaves everything as it was. It can be deleted as soon as the new one starts.
- **What a process whose file was renamed reports:** `Win32_Process.ExecutablePath`, `Get-Process` and Go's `os.Executable` go on giving the path it was started from; only `QueryFullProcessImageName` gives the new name. So the removal block finds such a process: it ended one, and removed `.exe`, `.new` and `.old`.
- **Exit code 10 without "stopped"** restarts the service after 5, 5 and then 60 seconds, so a third update within a day takes a minute longer.
- The new program gets the permissions that the installed one had.
- **Not shown:** Microsoft Defender, which doesn't run in the sandbox, and Smart App Control.
