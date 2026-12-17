# Friction log

Mistakes, friction and surprises in the development process: what agents got wrong, what the gates missed, what slowed work down, and what the user had to correct. It exists to keep `CLAUDE.md` honest: lessons come from here, and get retired through here.

**The orchestrator records entries as they happen.** Append only; don't rewrite history.

## How it works

1. **Log it** as soon as it happens, with the format below.
2. **Triage it immediately:**
   - **Lesson now:** likely to recur during the current spec and costly when it does. It's added to `CLAUDE.md` right away, and the user is told in the same turn.
   - **Tooling:** a linter, Semgrep rule, test or check can catch it. Fix it there instead of writing a lesson.
   - **Review later:** everything else waits for the spec review.
3. **Spec review, on completion of each spec,** with the user:
   - **A short reflection:** what went well, what didn't, and **one process improvement** for the next spec.
   - **`CLAUDE.md` pass:** add, summarize, or retire lessons. A lesson is retired once tooling enforces it, or once it hasn't been needed in a while.
   - A closing `Review` entry records the outcome.

## Entry format

```
### YYYY-MM-DD: <short title>
- **Spec:** <spec id or "process">
- **What happened:** <one or two sentences>
- **Impact:** <rework, reviewer round, user correction, time lost…>
- **Triage:** lesson now | tooling | review later
- **Action:** <what was changed, with commit if any>
```

Review entries:

```
### YYYY-MM-DD: Review: <spec id>
- **Went well:** …
- **Didn't:** …
- **Improvement for next spec:** <exactly one>
- **CLAUDE.md:** added … / summarized … / retired …
```

## Log

### 2026-12-16: M1 index rows were sized by subsystem, not by acceptance criteria
- **Spec:** process (M1 index)
- **What happened:** three of the seven original M1 rows had to be split while drafting: agent-enrollment (install bundles split off), release-update (manifest and agent update), core-metrics (collection and store). Each row listed 8–10 features, and each spanned the agent and the hub, or several platforms. Nobody estimated the AC count per row when the index was written.
- **Impact:** an extra split decision per spec, one agreed spec (install-bundles) reworked twice, and the user asked what went wrong.
- **Triage:** review later
- **Action:** when writing a milestone index, estimate each row's ACs. A row spanning agent and hub, or several platforms, or likely past 15 ACs, is split before drafting starts. Remaining M1 rows (module-sdk, dashboard) to be re-checked now.
- **Outcome (2026-12-16):** dashboard became three specs (ui-shell 14 ACs, host-screens 13, settings-screens 11). Even per-row estimates ran low: settings-screens was estimated at 7 and came to 11, mostly from zones. Estimates made before the decisions are settled undercount; leave headroom below 15.

### 2026-12-17: Semgrep's default ignore list skipped Go test files
- **Spec:** m1/hub-skeleton
- **What happened:** with no `.semgrepignore` in the repo, Semgrep applies its built-in ignore list, which skips test files. The project's naming rules (`err`, `ok`, `ctx`) never ran on `*_test.go`, so six `ctx :=` lines in tests passed `task check`. The quality reviewer caught them.
- **Impact:** one blocking review finding the gate should have caught.
- **Triage:** tooling
- **Action:** a repo `.semgrepignore` replaces the default list, so test files are scanned (fixed on `m1/hub-skeleton`).

### 2026-12-17: Review rounds for m1/hub-skeleton
- **Spec:** m1/hub-skeleton
- **What happened:** full review: security 0 blocking / 3 warnings; quality 4 blocking / 6 warnings / 1 question (`args` isn't on the abbreviation allowlist: the C# `Main` mention is an analogy, ruled not allowed); spec 2 blocking (test gaps for AC 3 and AC 7/8) / 4 warnings / 2 questions (a signal during startup now exits 0; the placeholder error state waits for ui-shell). The orchestrator added one finding from the developer's own report: a handler panic drops the connection instead of returning a 500 problem (AC 11).
- **Impact:** a fix round.
- **Triage:** review later
- **Action:** rounds recorded here as they finish.
