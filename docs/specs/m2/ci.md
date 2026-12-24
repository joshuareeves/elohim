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
- **Trivy isn't part of `task check`** (decided by the owner, 2026-12-23). ARCHITECTURE §15 names it, but it was never built in, and the docs are corrected instead. Known vulnerabilities and secrets are covered by other tools, the security reviewer reads the few Dockerfiles, and every further tool runs with access to the developer's machine. Whether the release scans the finished images with it is decided in `m2/release-workflow`.
- **The checking tools' own dependencies aren't scanned,** Semgrep's Python packages for example (agreed by the owner, 2026-12-23). They are pinned by hash, so none can be swapped unnoticed.
- **Settings on GitHub,** made by the owner on 2026-12-23: `main` can't be deleted or force-pushed (checked from outside); only the owner's and GitHub's actions may run, and only pinned ones; workflows of outside contributors need approval.
- **The runners are named by version,** `ubuntu-26.04` and `windows-2025`, not `latest`, so that a new system arrives with a commit of ours. They have 4 processors and 16 GB, much less than the development machine.
- **A test that fails only on GitHub is fixed at its cause.** No test is repeated until it passes, skipped or given a longer time limit just to get to green. Three tests are known to fail under heavy load (friction log, "m2/second-factor task a merged").
- **Tasks,** in sequence: **a** the tools and the check on Linux (ACs 1–7); **b** the Go tests and the figures on Windows (ACs 8, 9); **c** the installation on Windows (ACs 10, 11); **d** Dependabot and the docs (ACs 12, 13).

- **Settled before building task a (ACs 1–7)** *(pre-build question pass, 2026-12-23)*:
  - **Which versions must match exactly** (AC 3): those of the tools we install, which are Go, Node, Task, golangci-lint, govulncheck, osv-scanner, gitleaks, buf, shellcheck, PowerShell, PSScriptAnalyzer, Pester and Semgrep. Go's patch version counts too, since govulncheck also reports holes in the standard library. What comes with the system (Docker, git, a C compiler, `unshare`, `ip`, `tar`) only has to be there: GitHub updates it without a commit of ours. Tools pinned by `go.mod` and `package-lock.json` stay there.
  - **The one place** is a file of names and values that the script and `Taskfile.yml` both read, with the SHA-256 of each download beside its version. The comparison is the first step of `task check`. `proto-breaking-test` copies the Taskfile into a repository of its own, so it needs the file too.
  - **How they are installed:** the tools written in Go with `go install`, which Go's checksum database covers, and their version is read from the program with `go version -m`. The rest are downloads with a SHA-256, the two PowerShell modules included. Semgrep is installed with pip and a file that has the hash of every package it needs. That file has a name that `osv-scanner` doesn't pick up: a report about one of Semgrep's dependencies would block the check with nothing for us to fix. For AC 4, the hashes in `package-lock.json` count like ours.
  - **The browsers' system libraries and the right to make user namespaces** are steps of the workflow before `task check`, with Playwright's own command and the setting that the Taskfile names.
  - **What `main` is** (AC 2): for a pull request, the commit that GitHub merged it with, not the newest `main`, which could hold a new field that would then look removed. For a push to `main` it is that push itself, so nothing is compared, as in a check on `main` here.
  - **Time limits of tests:** one that only guards against a hang may be raised, with the measured time and the reason in a comment. One that is part of what is tested may not.
  - **The three tests known to fail under heavy load** are fixed if they fail on GitHub. Otherwise they stay in the friction log.
  - **If the pictures differ on Ubuntu** (AC 6), the fonts and their settings are made the same first. If that isn't enough, the character that comes from a system font is replaced and one new set is made that passes on both machines, which the owner sees first. Never a second set. *Outcome:* no character was the cause, but Firefox, which draws with the system's FreeType, and that differs between Debian and Ubuntu. The tests now use font settings of their own on every machine, and 71 Firefox pictures are new. The owner saw three comparisons and agreed (2026-12-23).
  - **Tests for the workflow:** Semgrep rules with test cases of their own, for an action that isn't pinned or isn't GitHub's, `pull_request_target` and `workflow_run`, any right beyond reading the repository, a secret, a checkout that keeps its token, and a job without a time limit. What only a run can show is shown by runs, among them one with a changed picture and one with a wrong hash. *Outcome (2026-12-23):* the wrong hash stopped the install script before anything was installed. The changed picture made its one browser test fail, and the expected and actual picture, their difference and the trace could be downloaded, kept until 2026-12-30.
  - **Nothing is cached** between runs, since a cache would bring back files that skip the checks of AC 4. The job's time limit is about twice the slowest measured run, and `task check` has a shorter one, so that the pictures are still kept when it runs out.
  - **The ten runs** (AC 7) are ten jobs per system of one commit, all at the same time, started once by a temporary change to the workflow that goes before the merge. Any red one starts the count again, whatever the cause. A download may be retried, a test may not. They are run once, with everything, after the last task. *Changed by the owner on 2026-12-23:* task a was to show ten of its own on Linux, one after the other. That would have taken five hours for a version that changed the same day, and it was stopped after five green ones.
  - **The container tests get no further rights** to make them pass on GitHub.
  - **One draft pull request as a test** (decided by the owner, 2026-12-23), from `m2/ci` to `main`: a pull request runs differently from a push. The owner opens it once the branch's run is green, and closes it without merging. *Outcome (2026-12-23):* green, with `api/proto` compared with the `main` it was merged with, all 507 commits looked through for secrets, and a token that could only read.
  - **While this is built,** the workflow also starts on a push to the branch `m2/ci`. That trigger goes before the merge.

- **Settled before building task b (ACs 8, 9)** *(pre-build question pass, 2026-12-23)*:
  - **"Outside the hub"** (AC 8) leaves out `internal/hub`, `cmd/elohim-hub` and `web`, which is the hub's UI and would need Node there. Every other package of the module is tested, with the same build tag as here (`faultinjection`), without which the module host's tests silently wouldn't exist. An empty list of packages is a failure.
  - **Skips:** AC 8 is about tests skipped because of Windows; the entry point of the browser tests skips on every system and stays as it is. The run prints each skipped test with its reason, and the reviewers judge them. The files that are only for Linux already (`_linux_test.go`) stay, since they test code that is only for Linux. No test moves into one: a new exception is a skip with its reason.
  - **Tests about something that Windows does differently,** such as file modes or who creates the state folder, are kept, and only the part that differs changes. What the agent itself does on Windows doesn't change to make a test pass. A real fault in it that the tests find is fixed here if it is small, and reported either way.
  - **The Windows job** is a second one in the same workflow. It runs a script in `tools/` with Git Bash, which `shellcheck` covers. Go comes in the version of `versions.env`: the machine's own Go fetches it, checked by Go's checksum database, and the script stops if another version answers. Nothing else of the tools is needed.
  - **The figures** (AC 9) are read by a test in the collector's package, which uses the real Windows calls and collects when it wants to. The agent only passes on rates, and a counter that falls merely drops out of them, so the counters themselves are compared. There must be at least one disk and one network adapter, and their sums must have risen after some writing and traffic, since a counter that stays at 0 never falls either. An adapter that is missing from one of two readings isn't compared.
  - **The processor's load** is measured in a run of its own after the other tests, which would keep the machine busy: first at rest, then with every processor at work, when it must be at least 90 % and clearly above the first.
  - **Tolerances:** none for the size of the memory and of the system drive. Used memory within 10 % of the total, used space within 1 GB. The time since the start lies between two readings of the agent's, one before and one after Windows' own, give or take 2 seconds; Windows' figure is its uptime counter, not the time of the last start, which moves when the clock is corrected.
  - **Two entries for one network adapter,** a known limit of the collector on virtual machines ([metrics-collection.md](../m1/metrics-collection.md)), are shown in the test's output if they occur, and not fixed here.

- **Settled before building task c (ACs 10, 11)** *(pre-build question pass, 2026-12-23)*:
  - **The test** is a Go test for Windows in `internal/hub/bundles`, which gets the scripts from the code that generates them: the hub itself doesn't run on Windows. That the hub hands out the same command is tested on Linux. It runs last, by name and by itself, since an installed agent would disturb the figures. The run is red if the test didn't run at all.
  - **What stays by hand:** pasting the command into a console, a restart of Windows, a firewall that really blocks another machine, and Defender, which GitHub turns off on its machines. The test runs the script from a file, in Windows PowerShell without a profile.
  - **The installer isn't changed for the test,** and gets no switch that turns a check off. The download server uses HTTPS with a certificate made for the run, which the test adds to the machine's trusted ones and removes again at the end.
  - **Success is read from the machine,** not only from what the script says, whose exit code is always 0. After a failure, the script's output and the agent's entries in the event log are printed.
  - **GitHub's machine** (AC 11) is recognized by both `GITHUB_ACTIONS` and `RUNNER_ENVIRONMENT=github-hosted`, since the first is also set on a runner of one's own. In addition, nothing of Elohim may be on the machine yet, which protects a real agent even if somebody sets both. Otherwise the test fails, before it changes anything, instead of being skipped. The decision has a test on Linux, and on GitHub the test starts itself once without `RUNNER_ENVIRONMENT` and must be refused.
  - **After its process is killed,** the test waits for the service to be running with a new process before it goes on, at most 2 minutes: Windows itself waits 5 seconds first, and a second install in that gap could fail by chance.
  - **The firewall rule** is checked by its properties. Every rule for that port or with Elohim's name counts, not only the one with the expected name, of which there can't be two.
  - **Permissions** are read from the access lists and not through the installer's own function, by the accounts' identifiers, since their names are translated. For the program and its folder, nobody but the system, administrators and Windows' own installer may write, delete, or change permissions or owner.
  - **The second install** is a new bundle with another build, port and hub address, so that it shows that the agent, the service and the rule are really replaced. Both builds are made as for a release, from the same commit.
  - **The wrong hash** is tried on the clean machine and again over the working agent. The server gives out the right program each time, so only the hash can stop it.
  - **Before the removal,** the test checks that all five parts are there, so that "gone" means something.
  - **A fault that the test found (2026-12-23):** on GitHub's machine, the account that ran the installer stayed the owner of `C:\Program Files\Elohim`, the program and the state file, with full access to the first two. Without administrator rights later on, it could still have replaced a program that runs as LocalSystem, or have given itself access to the agent's key. The installer now makes the Administrators group the owner and leaves only the permissions that are inherited, on every install, so that installing again repairs an older one. An agent that updates itself doesn't repair it. This also replaces permissions that an administrator set by hand on that folder, which [install-bundles.md](../m1/install-bundles.md) had left alone (agreed by the owner, 2026-12-23); the state folder is still only checked, never changed.
  - **Accepted by the owner (2026-12-23):** if an enrollment is cut off in the moment in which the state file is written, a temporary file with the agent's key can stay in the state folder, owned by the account that ran the installer. If that account later loses its administrator rights, it can give itself access to the file, and the key is of use until the agent is installed again with a new token. The moment is very short, and whoever used the account then was an administrator and could have copied the key anyway.

- **Settled before building task d (ACs 12, 13)** *(pre-build question pass, 2026-12-23)*:
  - **Dependabot's file** holds one entry, for the actions, monthly, with all of them in one group. Everything else stays at GitHub's defaults, among them that a new version is offered 3 days after its release at the earliest. Security updates for Go and npm come from the repository's settings and need no entry. A Semgrep rule refuses an entry for anything else. The file only counts on `main`, so its schedule and its pull request can only be shown after the merge.
  - **Its pull request** gets a short section in [orchestration.md](../../process/orchestration.md): what is compared, that each new SHA belongs to the release it names, and that the owner merges. So does looking at the run after each push.
  - **The update after a release** in `release.md` has commands like the other steps. It also names what nothing reports by itself: the tools in `versions.env` and Semgrep's packages, the test images pinned by digest, and the names of the runners.
  - **ARCHITECTURE §15** separates what runs on every push and pull request from what is planned for a version tag, where it says that `m2/release-workflow` decides about scanning images. What has to be tried by hand is one short list for all systems.
  - **Older specs** that describe what this one changed get a short dated note and keep their text. Code comments and other documents are corrected. The friction log stays as it is.
  - **The temporary parts of the workflow** go after the ten runs, not in task d.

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
13. The docs are current: [release.md](../../process/release.md) has the update of the Go and npm packages as a step after each release, and [ARCHITECTURE §15](../../ARCHITECTURE.md#15-development-process) says what CI runs, on which systems, what still has to be tried by hand, and no longer that `task check` runs Trivy.

## Out of scope

- Building, scanning, signing and publishing images and programs, the protected `release` environment and the rule for version tags (`m2/release-workflow`).
- Running `task check` on ARM. The programs for ARM are built, and tried on the Raspberry Pi in `m2/first-release`.
- Pull requests for our own changes.
