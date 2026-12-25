# Spec m2/release-workflow

**Status:** Drafting · **Milestone:** M2 · **Depends on:** [m2/hub-image](hub-image.md) · [M2 index](README.md)

A version tag on GitHub builds, signs and publishes a release: the agent's programs, both images, the signed manifest and the compose file. It ends with the first pre-release, from which a hub can be installed and can add machines.

## Decisions

- **Settled before this spec:**
  - The signing key is a secret of GitHub Actions, in the protected `release` environment ([ARCHITECTURE §17](../../ARCHITECTURE.md#17-open-questions), 2026-12-17). Only a small signing job can read it, which runs nothing from this repo ([§15](../../ARCHITECTURE.md#infrastructure)).
  - The workflow runs the full check itself before it builds ([m2/ci](ci.md)).
  - The tag `latest` of the hub's image moves with releases, not with pre-releases. `compose.yaml` is among the release's files with the version and the digest filled in, and the image's line is on the release's page ([m2/hub-image](hub-image.md)).
  - `docs/installing-the-hub.md` keeps its notice "Not released yet" until `v0.1.0` ([m2/first-release](README.md)).

## To decide with the owner

1. The signing key: who makes it and how, where its copies are, and what happens when it is lost or leaks.
2. What starts a release, and when the owner approves it.
3. What happens to a release that fails halfway or turns out to be bad.
4. Whether a release's hub knows the address of its files and the agent's image by itself.
5. How pre-releases are numbered.
6. Whether the images are scanned.
7. What the release's page says, and whether the `elohim` CLI is on it. The CLI only prints its version so far.
8. The rights that the workflow gets. The Semgrep rules allow none beyond reading the repository, and no secret.
