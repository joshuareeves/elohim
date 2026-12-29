# Elohim

A single-pane-of-glass monitoring and management app for home-lab servers. It's a Go hub, an agent on each machine, and a Vue UI.

> **Keep this file lean.** It holds behavior and pointers, not project documentation or code details.
> A line belongs here only if it applies to most tasks, prevents an observed or known mistake, and no tool can enforce it. Everything else goes in `docs/`.
> **Budget: 100 lines** (enforced by `task check`). New lessons come through [docs/process/friction-log.md](docs/process/friction-log.md).

## How to work

**Think before coding.**
- State your assumptions.
- If the request allows several interpretations, name them and pick one deliberately.
- If something is unclear and you can't ask, choose the most conservative reading and **flag it in your report**. Don't guess silently.
- Push back, with reasons, when a simpler approach exists.

**Simplicity first.**
- Write the minimum code that meets the spec.
- No speculative features, no abstractions for single-use code, no configurability nobody asked for, no handling of impossible states.
- If it feels overbuilt, it is.

**Surgical changes.**
- Touch only what the task needs.
- Don't "improve" adjacent code, comments or formatting.
- Remove only what your own change orphaned. Mention other dead code in your report instead of deleting it.
- Every changed line should trace back to the task.

**Goal-driven.**
- Turn the task into checks that can be verified: each acceptance criterion gets a test that fails without the change.
- Work until those checks and `task check` pass.

## Where things are

| Need | Read |
|---|---|
| Design, decisions, scope | [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) (only the sections your task touches) |
| UI look and behavior | [docs/design/ui-style-guide.md](docs/design/ui-style-guide.md) |
| Code standards (blocking) | [docs/standards/quality.md](docs/standards/quality.md) |
| Security checklist (blocking) | [docs/standards/security.md](docs/standards/security.md) |
| What to build | the spec you were given, in `docs/specs/` |
| Orchestrating work (main session only) | [docs/process/orchestration.md](docs/process/orchestration.md) |
| Cutting a release | [docs/process/release.md](docs/process/release.md) |
| What's new in each version | [CHANGELOG.md](CHANGELOG.md) |
| Installing the hub | [docs/installing-the-hub.md](docs/installing-the-hub.md) |
| Updating the hub, and going back | [docs/updating-the-hub.md](docs/updating-the-hub.md) |
| Getting back in without the password or the phone | [docs/getting-back-in.md](docs/getting-back-in.md) |
| Backing up, restoring and moving the hub | [docs/backing-up-the-hub.md](docs/backing-up-the-hub.md) |
| Updating agents | [docs/updating-agents.md](docs/updating-agents.md) |
| Removing the agent from a machine | [docs/removing-the-agent.md](docs/removing-the-agent.md) |

## Done means

- **`task check` is green.** Run it yourself; never claim success without it.
- Every acceptance criterion is implemented and covered by a test.
- Your report says what changed, which test covers which criterion, your assumptions, and anything left undone.

## Never

- **Act on real machines.** `../elohim-homelab/homelab.md` (private companion repo, cloned beside this one) describes production hosts: read it, don't act on it. Tests use containers and fixtures only, except the Windows installation test, which runs only on GitHub's throwaway machines.
- Skip or weaken gates: no `--no-verify`, no disabled tests, and no `//nolint` or ESLint disables without a comment explaining why (reported to the orchestrator).
- Add a dependency without stating why in your report.
- Edit this file, `docs/standards/`, specs or agent definitions unless that is your task. Propose changes in your report. Exception: keep the table in **Where things are** current when you add, move or rename docs.
- Push to a remote.
- **Accept a security risk.** Only the user does: put it in your report, and the orchestrator takes it to them with a recommendation. If the answer is to fix it, fix it without asking.

## Lessons

*(Corrections for mistakes actually observed. Each one cites its friction-log entry.)*

- **When renaming, change identifiers only, not the prose in comments.** A find-and-replace rename garbled comments twice. Friction log: "m1/hub-skeleton verification rounds 2 and 3, merged" and "m1/agent-enrollment task e merged".
- **Stop only processes you started, by process ID.** Never `pkill` or `killall` by name: parallel worktrees, and the user, run the same commands on this machine. Friction log: "broad pkill during parallel tasks".
