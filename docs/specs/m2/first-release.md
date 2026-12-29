# Spec m2/first-release

**Status:** In build · **Milestone:** M2 · **Depends on:** [m2/upgrade](upgrade.md) · [M2 index](README.md)

Everything that containers and stand-ins couldn't show is tried on real machines, first with `v0.1.0-beta.2` and then with a third pre-release. After that comes `v0.1.0`, the first version to keep running, and with it the first real deployment.

## Decisions

**Agreed with the owner (2026-12-29):**

- **Four machines for the trials,** in this order. The spec and the results don't name them.

  | Step | Machine | What it shows |
  |---|---|---|
  | 1 | A Raspberry Pi 5 with Docker, where the real hub will run too | The hub on ARM, installed with the user page, and an agent in Docker beside it |
  | 2 | A Windows 11 PC in daily use, only with its browsers | The browser's warning, the fingerprint, and a visitor from another machine |
  | 3 | Another Raspberry Pi | The native agent on ARM |
  | 4 | A TrueNAS | The agent as an app, and backups on a real NFS share |
  | 5 | The hub's machine again | Restoring as on a new machine, with the hub's volumes deleted first |
  | 6 | The Windows PC again, now with an agent | Microsoft Defender, a real hub, and the firewall. The agent comes off again after the update to `beta.3`. |

  All other machines wait for `v0.1.0`, a Windows 10 machine and an Intel machine with Linux among them.
- **The trials begin with `v0.1.0-beta.2`, and `v0.1.0-beta.3` has the fixes.** From `v0.1.0-alpha.1`, there would be no way back to try. `beta.3` is meant to be what `v0.1.0` will be: the hub is updated to it, goes back, and is updated again, and then the agents are updated from the hub.
- **The trial hub is wiped for `v0.1.0`.** The hub can't delete machines yet, so the PC would stay in its list. And the first real installation then follows the finished page with the real release.
- **Backups go to an NFS share:** a dataset of its own on the TrueNAS, which belongs to a user with the ID 10443, mode 0700, with a quota. Only the hub's machine may use the share. For the real hub, daily snapshots are kept for two weeks, since whoever takes over the hub's machine could delete the backups themselves.
  - **Accepted risk** (by the owner, 2026-12-29): NFS doesn't encrypt. Somebody on a machine in the server network could redirect the traffic and copy a backup, or take the hub's address while it's off and read the share. They'd get usernames, password hashes, the list of hosts and the audit log, but no secret that the master key encrypts. This assumes that only the owner's own machines, connected by cable, are on that network. SMB with `seal` was the alternative.
  - **A share that hangs** is made with a firewall rule on the hub's machine, which is taken away afterwards. The NFS service itself stays on, since others may use it.
- **The whole check also runs once a week by itself,** on `main`. The alternative was a smaller workflow that only looks for known vulnerabilities.
  - **It doesn't look at the published version.** So when Go or a package is updated because of a vulnerability, the owner decides right away whether a new version goes out. `release.md` says so.
  - **GitHub switches it off** after 60 days without activity in the repository.
- **The adapter that Windows can list twice** has only been seen on GitHub's virtual machine. The agent is changed only if a real machine shows it too.

**Agreed with everything else in this spec (2026-12-29):**

- **The owner does each step on the machines,** by following the user pages as a new user would, and tells the orchestrator what they see. Setup tokens, enrollment tokens, passwords, recovery codes and the master key never go into the chat.
- **Each run needs the owner's OK,** after hearing which machine it touches, what it changes there, and how that is undone.
- **What goes wrong is fixed on `main`** as usual, in the app or on the page. Something that is only a nuisance can wait, if the owner says so.
- **From `beta.3` to `v0.1.0`, the programs stay as they are:** only texts, tests and the version change. So the packages are updated after `v0.1.0`, not after `beta.3`. If the programs have to change, there is another pre-release first, and what the change touches is tried again.
- **Smart App Control is tried only if it's on** in the Windows PC. Otherwise it's recorded as not tried.
- **Results go into [first-release-trials.md](first-release-trials.md),** with the list of steps for each run. They have no names, addresses or domains.
- **Tasks,** in sequence: **a** the weekly check (AC 1); **b** the list of steps, and the trials with `beta.2` with their fixes (ACs 2 to 8); **c** `beta.3`, and updating and going back (ACs 9 and 10); **d** `v0.1.0` and the deployment (ACs 11 to 13).

- **Settled before building task a** *(2026-12-29)*:
  - **A workflow of its own, `weekly.yml`,** has only the schedule and one job, which calls `check.yml`. The draft had the schedule in `check.yml` itself. But GitHub switches off whole workflows, so after 60 quiet days the check for pushes would most likely have stopped too.
  - **When:** Mondays at 04:17 UTC. GitHub can delay or drop runs at the start of an hour. A test holds the one schedule to that value, since nobody would notice a run that never comes.
  - **A third limit:** a vulnerability that becomes known only in what `main` has already left behind, but the published version still has, isn't noticed. The packages are updated right after each release, so the two soon differ. Checking the newest release's source too would be new scope.
  - **Who notices a red run:** GitHub notifies whoever last changed the schedule. The orchestrator also looks at the newest weekly run whenever it looks at the run after a push, and whether it's older than 8 days. A red one is fixed at its cause, never just repeated.
  - **The rule on updates because of a vulnerability** is a short part of its own in `release.md`, near the update of the packages. It counts for what is in the published programs: Go itself, a Go package of the hub or the agent, an npm package of the UI. The owner is asked as soon as the fix is on `main`, and hears what the vulnerability allows, whether our code reaches it, and a recommendation. For anything else, such as a linter, they hear why no new version is needed.

## Acceptance criteria

### The weekly check

1. The whole check, `check.yml`, also runs once a week by itself, started by `weekly.yml`. The Semgrep rules allow a schedule in that workflow alone, and their tests show that. `release.md` has the rule on updates because of a vulnerability, `orchestration.md` says who looks at the weekly run, and ARCHITECTURE §15 names the run and its three limits.

### Trials with `v0.1.0-beta.2`

2. **The hub:** "Installing the hub" leads from nothing to the first sign-in, the saved master key and an agent on the hub's own machine. After a restart of the machine, the hub and the agent are back by themselves.
3. **A visitor:** Chrome, Edge and Firefox on the PC show the fingerprint from the hub's log, in the way that the page describes. The hub's log has the PC's own address.
4. **Agents:** the native agent on ARM and the one on TrueNAS enroll and send metrics.
5. **Backups:** the page for NFS leads to a backup on the real share. With the share blocked before a backup, during one, and when the hub starts, the rest of the hub works, the page says what is wrong, and the hub can be stopped. Once the share is back, backups work without a restart.
6. **Restoring:** with its volumes deleted, the hub comes back by the steps for a new machine, from the share and with the saved master key. Its hosts are up again, or named as needing a new token.
7. **Windows 11:** the pasted command installs the agent with Microsoft Defender on, and it connects to the hub, also after a restart. A machine other than the hub can't reach its port.
8. **Figures:** on each of the four machines, the network rates agree with the machine's own over the same time, and no adapter counts twice.

### `v0.1.0-beta.3`

9. It is published with the owner's OK, after the first run of `task slow-tests` with the real tests, whose duration replaces the estimate in `release.md`. It passes `task published-release-check`.
10. With "Updating the hub", the hub is updated to it, goes back to `beta.2`, and is updated again. Then all four agents are updated from the hub, on Windows with Defender on. On TrueNAS, a restart of the app and a new bundle by hand do what "Updating agents" says. Afterwards, the removal leaves nothing of the agent on the PC.

### `v0.1.0`

11. "What is new" is written with the owner, and the notice "Not released yet" is gone. The user pages, ARCHITECTURE's list "Still tried by hand" and the lists of M1's trials say what has been tried now, and what hasn't. The version is published with the owner's OK and passes `task published-release-check`, `latest` included.
12. The trial's hub and agents are removed with the user pages. The real hub is installed with `v0.1.0`, through the page's link to the newest release, and has a backup on the share, with the master key saved and snapshots on.
13. Every machine that the owner wants in it has an agent and is up, beside the existing monitoring. Those that wait are named to the owner. Afterwards, the upgrade test starts from `v0.1.0`, and the packages are updated.

## Out of scope

- **Going back on a real machine with `restore`,** if `beta.3` changes nothing in the main database: then only the `image:` line changes. The tests in containers cover the rest.
- A real SMB share. The user page goes on saying that it wasn't tried.
- Restoring on a machine with another address.
- Retiring the existing monitoring, which needs alerts (M3).
- The agent in the hub's own compose file (`m2/hub-machine-agent`), and the hub updating itself (`m2/hub-update`).
- The layout for phones.
