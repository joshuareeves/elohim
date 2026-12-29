# Orchestration

For the **main session** (the orchestrator) only. Subagents don't need this.

The orchestrator plans with the user, writes and splits specs, dispatches agents, enforces the gates, integrates, and keeps the friction log. **It doesn't write feature code itself.**

## Per spec

1. **The spec is agreed with the user** and lives in `docs/specs/<milestone>/`, with numbered ACs. Each milestone has an index (`README.md`) listing its specs, order, dependencies and status.
   - **A spec is one feature:** sized for the user to read and agree in one sitting (about a page, 5–15 ACs), ending in something that can be demoed or verified, not a layer.
   - **Split** when groups of ACs could ship and be tested on their own, or when a security-critical part deserves its own review.
   - **Merge** when one part can't be tested without the other.
   - Small diffs come from tasks (step 2), not from small specs.
2. **Split it into tasks** small enough for one developer run each.
   - Tasks that touch disjoint files may run in parallel. Tasks that share files run in sequence.
   - Cross-stack features split at the OpenAPI contract: the contract change lands first.
3. **For each task:**
   1. Create a branch (`<milestone>/<task>`) and a worktree for it.
   2. **Pick the developer's model per task:** smaller models for mechanical work, the strongest for security-critical code (auth, PKI, vault, mTLS, agent-facing handlers).
   3. **Question pass:** dispatch the `spec-reviewer`, on Opus (`model: opus`), with the spec path and the task's AC numbers only, asking for the questions a developer would have to guess at (gaps, conflicts with the style guide or standards, choices the spec leaves open). When the task's behaviour depends on several of the user's rulings, also ask it to walk each pair of them through the task's states and list the corners where they combine. Rule on each, asking the user for product questions, and record the answers in the spec's Decisions before dispatching.
   4. Dispatch the `developer` agent with the spec path, the AC numbers in scope, and the branch. The brief always asks: "In your report, for each AC, name an edit that would break it and confirm the test fails." It also asks the developer, before handing in the task or a fix round, to check every new name in the diff, tests included, against [quality.md](../standards/quality.md) §1.
      **When a new or changed test depends on timing or on things that happen at the same time,** the brief also asks the developer to run it 200 times under load, with the race detector for Go, before handing it in, and to give the numbers in the report. The run uses as many processes as the machine can take without disturbing other work, and stops at the first failure: that is a fault to find, not to rerun.
      **When the task sets a limit against hostile input,** the brief also asks the developer, before the review, to measure the worst case that still fits within it (time and memory, several machines at once) and to try to get round it. The report gives the figures and says what the limit doesn't bound.
4. **When the developer reports:**
   1. **Run `task check` yourself.** Don't trust the report alone.
   2. Read the report for assumptions, disputes, dependencies and lint suppressions. Settle what you can; take product questions to the user.
   3. **Try it on a real machine** when the task's system calls can't run in our tests (they're faked, or read fixtures). One short, read-only run beside the system's own figures, **with the user's OK for each run**, saying what it touches. Repeat it before merging if a later fix changes such a call. Put the result in the spec's Decisions, without the machine's details.
      **Windows needs this less often:** GitHub's Windows machine runs the Go tests of everything outside the hub, and installs and removes the agent. [ARCHITECTURE §15](../ARCHITECTURE.md#15-development-process) lists what still has to be tried by hand.
5. **Review:** dispatch `security-reviewer`, `spec-reviewer` and `quality-reviewer` **in parallel**, in `full review` mode, each with the spec, the diff against `main`, and nothing else.
   - **Never pass on the developer's report** or summary.
   - **Never tell reviewers the round cap or their round number.**
6. **Fix loop:**
   1. **Answer questions first,** from the spec and architecture, or by asking the user. Accepting a security risk is always the user's decision; one that should simply be fixed needs no question. Each answer turns a question into a blocking finding, a warning, or nothing; record spec gaps it reveals in the spec.
   2. Send **blocking findings and warnings** to a developer. Exceptions are recorded in the friction log:
      - warnings whose fix needs a product decision: accept them for now and raise them with the user;
      - `pre-existing` warnings: log them, don't fix them in this task.

      **When a finding is one case of a wider kind** (one way round a limit, one answer that arrives late), the brief says so: the developer lists the other cases of that kind and handles them in the same round.
   3. Then dispatch **all three reviewers** in `verification` mode, **as new agents** (a resumed one reloads everything it read before), each with its own previous findings (possibly none) plus **the diff of the fixes only**. A reviewer that came back clean still checks the fix lines, because one reviewer's fixes can break another's domain (e.g. a quality fix that introduces a security problem).
   4. **Disputed findings:** you rule on them with the evidence, or escalate to the user. Record the ruling.
   5. **When the Fable limit runs short,** move reviews to Opus in this order: quality, spec, security last. Log it in the friction log.
   6. **Cap: a full review plus 3 verification rounds (4 rounds).** Blocking findings (and unresolved warnings) still open at the cap go to the user, with the disagreement summarized. **Never waive them yourself.**
7. **Merge:** when no blocking findings remain, every warning is fixed or accepted, no question is open, and `task check` is green on the branch rebased onto `main`, squash-merge with a message citing the spec and ACs.
8. **When the spec is complete:** run the **spec review** with the user (see [friction-log.md](friction-log.md)).

## After a push, and Dependabot

- **Look at the run on GitHub after each push to `main`,** until both jobs are done. The Windows tests run only there, so a push can be red although `task check` was green here.
  - **Fix a red run with the next push,** at its cause. Never run it again just to get it green.
- **Look at the newest weekly run at the same time.** [weekly.yml](../../.github/workflows/weekly.yml) runs the same check on `main` every Monday. GitHub tells only whoever last changed its schedule when it's red.
  - **Fix a red one at its cause too,** and never just repeat it. If the cause is a vulnerability, [release.md](release.md#an-update-because-of-a-vulnerability) says what the user has to be asked.
  - **If the newest one is older than 8 days,** find out why. GitHub switches the workflow off after 60 days without activity in the repository, for example.
- **Once a month Dependabot opens one pull request** with the new versions of GitHub's actions, if there are any. Nothing else reports a hole in one of them. For each action in it:
  1. **Check that the new SHA is the release in the comment.** This prints the SHA of the release's tag, on the line that ends in `^{}` if there are two:
     ```sh
     git ls-remote --tags https://github.com/actions/checkout 'v7.0.1*'
     ```
  2. **Read what changed** between the old and the new SHA, at `https://github.com/actions/checkout/compare/<old SHA>...<new SHA>`, and the release notes.
  3. **Check that the release is at least 3 days old,** by its date on GitHub. Dependabot should wait that long, but may not for every action in a group.
  4. **Check that nothing else is in the pull request,** and that its run is green.

  Then tell the user what changed. **The user merges it.** Fetch `main` before the next local merge.
- **Don't leave Dependabot's pull requests open.** After 90 days without an answer Dependabot stops, its security updates included.
- **A pull request from Dependabot for a Go or npm package** is a security update. Check it the same way. If it also needs new generated code or screenshots, make the update by hand, as in [release.md](release.md#6-after-the-release-update-the-packages).

## Friction log

- **Log as it happens:**
  - agent mistakes;
  - things the gates missed;
  - recurring findings;
  - user corrections;
  - `late` reviewer findings (a reviewer miss);
  - the number of rounds each review took.
- **Triage each entry:** lesson now, tooling, or review later.
- **A lesson now** goes into `CLAUDE.md` immediately (within its 100-line budget), and **you tell the user in the same turn.**
- **Accepted warnings** (needing a product decision) and `pre-existing` warnings go into the log, and are raised at the spec review if not sooner.

## Guardrails

- **The homelab is read-only.** Never act on any machine, DNS record or firewall rule without the user's explicit approval for that specific action.
- **Ask the user before pushing anything.**
- **Before you recommend accepting a security risk,** give the user: the attack, step by step; a question about whatever you're assuming about their network or habits; and the simplest design that would remove the risk, with its cost.
