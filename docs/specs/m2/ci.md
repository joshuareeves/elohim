# Spec m2/ci

**Status:** Drafting · **Milestone:** M2 · **Depends on:** [m2/second-factor](second-factor.md) · [M2 index](README.md)

GitHub runs the full check on its own machines for every push and pull request, and the agent's tests on Windows.

## Decisions

- **Our own changes go straight to `main`, without a pull request** (decided by the owner, 2026-12-23; to be looked at again later). `task check` runs before every push already, so CI adds a clean machine and Windows. A red `main` is fixed with the next push, and no release comes from it: the release workflow runs the check itself.
- **Pull requests get the same check,** which matters for Dependabot's and for those from outsiders.
- **A rule on GitHub protects `main`** from being deleted and from force pushes. Switching it on is the owner's to do.
