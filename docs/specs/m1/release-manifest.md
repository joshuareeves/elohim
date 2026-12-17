# Spec m1/release-manifest

**Status:** In build · **Milestone:** M1 · **Depends on:** [m1/vault-pki](vault-pki.md) (for `audit.db`) · [M1 index](README.md)

Signed releases: CI signs a release manifest, and the hub imports and verifies it, so it knows each agent artifact's SHA-256 and image digest. [m1/install-bundles](install-bundles.md) pins installs to the hub's current verified release, and [m1/agent-update](agent-update.md) updates agents to it.

## Decisions

- **Split from agent updates:** this spec is everything install-bundles needs; updating agents is [m1/agent-update](agent-update.md).
- **A signed release manifest** ([ARCHITECTURE §14](../../ARCHITECTURE.md#14-technology-stack)): the version plus the SHA-256 of every artifact, signed with Ed25519 in minisign format. The signing key is held only as a GitHub Actions secret in the protected `release` environment ([ARCHITECTURE §15](../../ARCHITECTURE.md#15-development-process)), and its algorithm is recorded for the PQ migration (§9.6).
- **The hub verifies a manifest before importing it.** Agents verify it again before installing an update (`m1/agent-update`).
- **CI signs with the `minisign` CLI**, so the encrypted secret key file stays minisign's job and no Elohim code touches the signing key. A small Go command, `elohim-release`, only writes the manifest.
  - **Go only verifies, and only minisign's default prehashed signatures:** Ed25519 over the BLAKE2b-512 hash of the file, plus the signed trusted comment. BLAKE2b comes from `golang.org/x/crypto`, already a dependency (SSH, argon2). The legacy non-prehashed mode is rejected.
  - **Tests** sign fixtures with a test-only Go helper; one committed fixture signed by the real `minisign` proves the formats match, so `task check` doesn't need minisign installed.
- **The release public key is compiled into the hub and agent binaries**, from a key file in the repo. There's no runtime setting for it, so changing the hub's settings or environment can't change what counts as a genuine release, and the agent's check doesn't depend on the hub.
  - **Several trusted keys**, each with its minisign key ID and algorithm. Rotation: one release trusts the old and new keys, the next is signed with the new one. A PQ algorithm later arrives the same way.
  - **Tests** pass a generated test key to the verifier. A release build that embeds a test key fails.
  - **The real key is created with `minisign` and stored as an Actions secret** (pre-production infrastructure). Until then builds embed no key, and verifying a real release fails.
  - **Defence in depth, not a new guarantee:** a hub that's misconfigured or partly compromised can only get agents to install signed builds. A fully compromised hub can command agents anyway.
- **Lockstep releases:** a hub at version X uses the release X manifest and no other. One `vX.Y.Z` tag builds the hub, both agent packagings and one manifest (ARCHITECTURE §15). The hub accepts only a manifest whose signed version equals its own, so an older signed manifest can't be substituted. A hub built from source has no release, so it can't generate bundles; tests use a test key and a test registry.
  - **Why not independent versions now:** the need is an agent that can't be updated yet keeping working while the hub and other agents move on, which the protocol compatibility rule in [m1/agent-update](agent-update.md) covers. Independent versions would add listing releases at the distribution point and testing agents newer than the hub, for no current use.
  - **Kept open for later:** the manifest records each agent artifact's agent protocol version alongside the semver release version, and each release's manifest lives at a path that includes its version, so releases stay listable. Moving to independent versions is then a hub-only change to how the current release is chosen.
- **The distribution point is two hub settings**, set through the API and audited, because files and images are served from different addresses (for the reference deployment, GitHub Releases and GHCR):
  - the **release files URL** (HTTPS only), with each release's files under its tag, `v<version>/` (GitHub Releases: `https://github.com/<owner>/elohim/releases/download`);
  - the **agent image repository**, a reference with no tag or digest; the digest comes from the manifest.
  - Neither depends on one forge's URL layout. Install bundles and agent updates use both; the hub image repository comes with self-update (M7).
- **The hub fetches its own version's manifest from the distribution point at start**, retrying with backoff (up to an hour) until it has a verified one. Each attempt reads the current distribution point setting, so a hub started before the setting was made picks it up without a restart. The verified manifest is stored in the database and never fetched again for that version.
  - **Fetched:** `v<version>/manifest.json` and `v<version>/manifest.json.minisig` under the release files URL. HTTPS only, a size cap, timeouts.
  - **Checked before storing:** the signature against the compiled-in keys, the signed version equals the hub's own, strict parsing.
  - **Visible and audited:** the API reports the release status (none, verified, or failed with the reason). An import and a verification failure each write an audit entry.
  - **No upload API:** it would be unauthenticated in M1 and duplicate the fetch. **Not built into the hub image:** the manifest holds the hub image's own digest.
- **What signing protects against:** tampered artifacts in the forge, the distribution point or storage. Not a compromised hub, which can already command agents (ARCHITECTURE §17).

## Acceptance criteria

### Manifest and verification

1. The manifest is JSON: a format version, the release version (semver, from the tag), and one entry per artifact. Each entry has its component (`agent` or `hub`) and kind. A `binary` entry has OS, architecture, file name and SHA-256. An `image` entry has the OCI image index digest. Agent entries carry the agent protocol major. A release has agent binaries for linux/amd64, linux/arm64 and windows/amd64, the multi-arch agent image, and the hub image.
2. `elohim-release manifest` (`cmd/elohim-release`) writes the manifest for a version: it hashes the built binaries itself and takes the image digests as arguments. The same inputs give byte-identical output. It reads no key.
3. Parsing is strict: a manifest over 1 MiB, an unknown format major, a missing required or duplicated entry, or a malformed version, hash, digest, file name or OS/architecture is rejected, each with a test. Fields this build doesn't know within the same format major are ignored, so an older agent can verify a newer release's manifest.
4. One verifier package, shared by hub and agent, takes the trusted keys as a parameter. It accepts only a minisign prehashed signature (`ED`) by a trusted key ID, valid over the BLAKE2b-512 hash of the manifest bytes, with a valid global signature over the trusted comment. The manifest is parsed only after the signature verifies. A legacy (`Ed`) signature, an unknown key ID, a changed manifest byte, a changed trusted comment and a malformed or over-long signature file are each rejected, with a test.
5. A committed fixture signed with the `minisign` CLI verifies against its committed public key. The same fixture with one byte changed doesn't.
6. The hub and agent embed the trusted keys from one key file in the repo (key ID, algorithm, public key). `task check` fails if that file contains a key from the test fixtures. With no trusted key embedded, verification fails with an error saying so.

### Hub

7. Two hub settings, set through the API and audited: the release files URL (HTTPS, validated) and the agent image repository (a validated image reference with no tag or digest). Invalid values give 400 as problem details.
8. At start, the hub fetches `<release files URL>/v<its version>/manifest.json` and `manifest.json.minisig`: HTTPS only (redirects too), with size caps (manifest 1 MiB, signature 4 KiB) and timeouts. Until it has a verified manifest it retries with backoff from 10 s to 1 h with jitter, reading the current settings on each attempt, and stops cleanly on shutdown. A hub with no release version (a development build) doesn't fetch.
9. The hub stores the manifest and its signature only if the signature verifies (AC 4), the signed release version equals the hub's own, and the manifest parses (AC 3). On later starts it verifies the stored copy again instead of fetching; if that fails, it fetches as in AC 8.
10. `GET /api/v1/release` reports the status (`none`, `verified` or `failed`), the hub's version, the failure reason if any, and for a verified release each artifact's component, kind, OS/architecture and SHA-256 or digest. Hub code gets the current verified release, or none, through one function that install bundles and agent updates use.
11. An import writes an audit entry with the version and key ID. A verification failure (signature, version mismatch or parsing) writes one with the reason, once until the outcome changes. Network errors are logged, not audited.

### Release process

12. `docs/` describes a release: build the artifacts, run `elohim-release manifest`, sign with `minisign -S`, and upload the files and images to the distribution point in the layout of AC 8.

## Out of scope

- The CI release workflow and creating the real signing key, which are pre-production infrastructure.
- Updating agents ([m1/agent-update](agent-update.md)), and hub self-update and the hub image repository setting (M7).
- Independent hub and agent versions, and module dependencies such as Caddy in the manifest (M5).
- Any UI for the release status (`m1/host-screens`).
