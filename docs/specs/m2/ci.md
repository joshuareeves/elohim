# Spec m2/ci

**Status:** In build · **Milestone:** M2 · **Depends on:** [m2/second-factor](second-factor.md) · [M2 index](README.md)

GitHub runs the full check on its own machines for every push to `main` and every pull request, and tests the agent on Windows, where nothing has been tested automatically so far. It ends in a green commit on GitHub, and in one that turns red when something breaks on either system.

## Decisions

- **Agreed by the owner on 2026-12-23,** with everything below. While this is built, pushes to the branch `m2/ci` on GitHub are allowed as often as needed, and deleting it at the end. A push to `main` is asked for separately.
- **Our own changes go straight to `main`, without a pull request** (decided by the owner, 2026-12-23; to be looked at again later). `task check` runs before every push already, so CI adds a clean machine and Windows. A red `main` is fixed with the next push, and no release comes from it: the release workflow runs the check itself.
- **Pull requests get the same check,** which matters for Dependabot's and for those from outsiders.
- **Dependabot's version updates are for GitHub Actions only** (decided by the owner, 2026-12-23): once a month, all in one pull request. Actions are pinned by commit SHA, and GitHub sends no security alerts for those, so nothing else would report a hole in one. The orchestrator checks what changed, and the owner merges.
- **Go and npm packages are updated by hand, together, right after each release.** Many of these updates also need generated code or reference screenshots made anew, which Dependabot can't do. Known vulnerabilities in them are covered by `task check` and by Dependabot's security updates, which stay on.
- **Three things run on GitHub's Windows machine** (decided by the owner, 2026-12-23): the existing Go tests of everything but the hub, a check of the figures read from the real machine, and a real installation and removal of the agent. The machine is thrown away after each run.
  - **Still tried by hand:** Microsoft Defender and Smart App Control, Windows 11 (GitHub's machine is Windows Server), and enrolling with a hub and being updated by one, since the hub is for Linux only. The last two are part of the trials of `m2/first-release`.
  - **They aren't in `task check`,** which runs on Linux. So a push can pass here and be red on GitHub.
  - **Without the race detector,** which needs a C compiler. The same code runs with it on Linux, except for the few files that are for Windows only.
- **Only GitHub's own actions are used** (decided by the owner, 2026-12-23), pinned by commit SHA with the version in a comment. Everything else is installed by our own script, in fixed versions. Other people's actions are a common way for attackers into a build. GitHub's lockfiles for actions, new since October 2026, mainly help with actions that use others in turn, so they aren't worth another tool here.
- **Settings on GitHub,** made by the owner on 2026-12-23: `main` can't be deleted or force-pushed (checked from outside); only the owner's and GitHub's actions may run, and only pinned ones; workflows of outside contributors need approval.
- **The runners are named by version,** `ubuntu-26.04` and `windows-2025`, not `latest`, so that a new system arrives with a commit of ours. They have 4 processors and 16 GB, much less than the development machine.
- **A test that fails only on GitHub is fixed at its cause.** No test is repeated until it passes, skipped or given a longer time limit just to get to green. Three tests are known to fail under heavy load (friction log, "m2/second-factor task a merged").
- **Tasks,** in sequence: **a** the tools and the check on Linux (ACs 1–7); **b** the Go tests and the figures on Windows (ACs 8, 9); **c** the installation on Windows (ACs 10, 11); **d** Dependabot and the docs (ACs 12, 13).

## Acceptance criteria

### The check on GitHub

1. Every push to `main` and every pull request runs `task check` on a fresh Linux machine, whole and unchanged, and the tests of ACs 8 to 11 on a fresh Windows machine. A failure in either makes the commit red. Each has a time limit.
2. The check compares `api/proto` with `main` and looks for secrets in the whole history, as it does here, also for a pull request.
3. The versions of all tools that `task check` needs are written down in one place. The script that installs them on GitHub reads them there, and `task check` stops with a message that names the tool when an installed version is another one.
4. Whatever the script downloads is checked before it's used: against a SHA-256 in the repository, by Go's checksum database, or by the signatures of the system's packages. The browsers are the one exception, since Playwright downloads them itself and checks no hash of ours. The script passes `shellcheck`.
5. The workflow may only read the repository, uses no secret, and doesn't leave its token in the checkout. It never uses `pull_request_target`, or anything else that gives a stranger's code more rights than that.
6. The reference screenshots are the same ones as here, with the same tolerance. When a browser test fails, its pictures and its trace can be downloaded from the run for 7 days.
7. Ten runs of the same commit in a row are green on both systems.

### Windows

8. The Go tests of every package outside the hub run on Windows, found by a rule and not from a list, so that a new package is included by itself. A test that can't run there says why when it's skipped, and only one about something that Windows doesn't have may be skipped.
9. A test reads the machine's real figures through the agent's own collector. The memory, the size of the system drive and the time since the start agree with what Windows' own commands say, within a tolerance for what changes meanwhile. The processor's load is between 0 and 100 % and rises under load, and the counters of disk and network never fall.
10. A test runs the install command that Elohim generates, in Windows PowerShell 5.1, with the agent built from the same commit and a download server on the machine itself. It checks that:
    - the service runs, starts with Windows, and is running again after its process is killed;
    - the agent listens on its port, and the one firewall rule allows that port from the hub's address only;
    - the state folder is open to administrators and the system only, and ordinary users may only read and run the program;
    - a second install over it leaves one service and one rule;
    - an install with a wrong hash changes nothing.

    Then it runs the removal command and checks that the service, the process, the firewall rule, the event source and the folder are gone, and that a second removal finds nothing to remove.
11. The test of AC 10 refuses to start anywhere but on GitHub's machines, so that nobody installs or removes an agent on their own PC with it by accident.

### Updates and docs

12. Dependabot offers new versions of the actions once a month in one pull request, and no version updates for Go or npm. Its pull request gets the check of AC 1.
13. The docs are current: [release.md](../../process/release.md) has the update of the Go and npm packages as a step after each release, and [ARCHITECTURE §15](../../ARCHITECTURE.md#15-development-process) says what CI runs, on which systems, and what still has to be tried by hand.

## Out of scope

- Building, scanning, signing and publishing images and programs, the protected `release` environment and the rule for version tags (`m2/release-workflow`).
- Running `task check` on ARM. The programs for ARM are built, and tried on the Raspberry Pi in `m2/first-release`.
- Pull requests for our own changes.
