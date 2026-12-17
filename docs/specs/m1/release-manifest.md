# Spec m1/release-manifest

**Status:** In build · **Milestone:** M1 · **Depends on:** [m1/vault-pki](vault-pki.md) (for `audit.db`) · [M1 index](README.md)

Signed releases: CI signs a release manifest, and the hub imports and verifies it, so it knows each agent artifact's SHA-256 and image digest. [m1/install-bundles](install-bundles.md) pins installs to the hub's current verified release, and [m1/agent-update](agent-update.md) updates agents to it.

## Decisions

- **Split from agent updates:** this spec is everything install-bundles needs; updating agents is [m1/agent-update](agent-update.md).
- **A signed release manifest** ([ARCHITECTURE §14](../../ARCHITECTURE.md#14-technology-stack)): the version plus the SHA-256 of every artifact, signed with Ed25519 in minisign format. The signing key is held only as a GitHub Actions secret in the protected `release` environment ([ARCHITECTURE §15](../../ARCHITECTURE.md#15-development-process)), and its algorithm is recorded for the PQ migration (§9.6).
- **The hub verifies a manifest before importing it.** Agents verify it again before installing an update (`m1/agent-update`).
- **CI signs with the `minisign` CLI**, so the encrypted secret key file stays minisign's job and no Elohim code touches the signing key. A small Go command, `elohim-release`, only writes the manifest.
  - **Go only verifies, and only minisign's default prehashed signatures:** Ed25519 over the BLAKE2b-512 hash of the file, plus the signed trusted comment. BLAKE2b comes from `golang.org/x/crypto` (Go 1.27's standard library has none), a new dependency that SSH and argon2 will also use. The legacy non-prehashed mode is rejected.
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
- **Settled before building task a (AC 1–6, 12)** *(pre-build question pass, 2026-12-17)*:
  - **Version:** the manifest holds bare semver (`0.3.0`), and paths add the `v`. Pre-release suffixes are allowed, build metadata (`+…`) is rejected. One shared function turns the build's version (`version.String()`, `v0.3.0`) into a release version and reports "no release version" for `dev` or anything that isn't valid semver by the parser. Release code takes the version as a parameter, so tests can set it.
  - **Schema:** `formatVersion` (an integer major, `1`), `version`, and `artifacts[]` with `component`, `kind`, `os`, `architecture`, `fileName`, `sha256`, `digest` and `agentProtocolMajor`. `sha256` is 64 lower-case hex characters; `digest` is `sha256:` plus 64 lower-case hex. `os` and `architecture` take Go's GOOS/GOARCH values. `agentProtocolMajor` is required on agent entries and rejected on hub entries.
  - **Unknown component, kind or platform:** checked for syntax only (short lower-case tokens) and kept; consumers skip entries they don't know. Same forward compatibility as for unknown fields. *Settled in review of task a:* an entry of an unknown kind has only its component and kind checked; its other fields aren't interpreted, and it's never a duplicate. A field that belongs to the other known kind (a `sha256` on an `image`, a `digest` on a `binary`) is ignored like an unknown field. Release versions are at most 64 characters. `elohim-release` refuses a binary that isn't a regular file (symlinks included).
  - **Required entries** are the five of AC 1, as written; dropping one later needs a new format major. Duplicate entries are keyed by (component, kind, OS, architecture) for binaries and (component, kind) for images. Duplicate JSON object names are rejected too: the duplicate-name check moves from `internal/hub/strictjson` into `internal/shared` without the schema library, and the hub package calls it.
  - **The `elohim` CLI isn't in the manifest** (AC 1 lists five artifacts), so it's released unsigned until a spec adds it.
  - **File names:** `elohim-agent-<os>-<architecture>`, plus `.exe` on Windows. The parser allows `[a-z0-9][a-z0-9._-]*`, at most 128 characters.
  - **`elohim-release manifest`** takes `--version`, `--binaries <folder>` (exactly the three file names, nothing else), `--agent-image-digest`, `--hub-image-digest` and `--output`. Entries in a fixed order, two-space indent, one trailing newline. The agent protocol major comes from a constant in `internal/shared/version` (`1`), which the agent protocol also uses. It runs in the build job: the signing job runs no project tools (ARCHITECTURE §15).
  - **Verifier:** one entry point takes the manifest bytes, the signature bytes and the trusted keys, and returns the parsed manifest and the signing key ID. It enforces both size caps (1 MiB, 4 KiB) itself, so the agent's path is covered too. Comparing versions is the caller's job. The trusted comment is verified, not interpreted.
  - **Key file:** JSON in the shared package's folder (for `go:embed`): per key, `algorithm` (`ed25519`) and minisign's public-key line. The key ID is derived from that line and shown as minisign prints it. Zero keys is valid. A test loads the committed file. AC 6's check is a Go test that compares the embedded keys with every public key under the fixture folders, with its own positive test. Because CI runs `task check`, it also meets "a release build that embeds a test key fails". Nothing imports the embedded keys until task b.
  - **Fixture:** signed with the real `minisign` CLI, with a secret key made with `-W` and never committed. A note beside it records the minisign version and commands. Its payload is a valid manifest.
  - **Release doc:** `docs/process/release.md`, with literal `go build` and `docker buildx` commands. Images are also tagged `v<version>` for people; the hub never uses the tag. No new Taskfile task.
- **Settled before building task b (AC 7–11)** *(pre-build question pass, 2026-12-17)*:
  - **Settings API:** `GET` and `PATCH /api/v1/settings`, with typed optional fields; later specs add fields, not endpoints. `null` clears a value. A `PATCH` with any invalid field changes nothing.
  - **Field errors:** a 400 problem carries an optional `errors` array of `{pointer, detail}` (a JSON Pointer, as in RFC 9457 §3), shared with `m1/agent-enrollment`.
  - **Audit:** actor type `anonymous` (`m1/agent-enrollment`). Action `setting.changed`, the setting's name as target, old and new values in details, appended before the commit. No entry for a 400 or an unchanged value.
  - **Release files URL:** HTTPS; no user info, query or fragment; a trailing slash is stripped; at most 2048 characters. Any host is allowed, private and loopback included (a lab's own registry, ARCHITECTURE §4).
  - **Agent image repository:** an explicit registry host (optional port, so `localhost:5000` works), lower-case path components per the OCI distribution name grammar, no tag or digest. Checked by our own pattern; no dependency.
  - **Storage:** a table keyed by release version, holding manifest bytes, signature bytes, key ID and fetch time; older versions' rows are kept. The stored copy is verified before the hub serves, and the fetch loop runs in the background and stops with the hub. `GET /api/v1/release` also returns when a verified release was fetched (for `m1/settings-screens`).
  - **Audit deduplication** is in memory, keyed on the failure reason, so a restart may write one more entry. A stored copy that fails verification is audited, marked as stored. Re-verifying the stored copy at start writes no import entry. A response over its size cap is a verification failure (audited, reason `tooLarge`); HTTP status and transport errors are network errors.
  - **A settings change wakes the fetcher** (ruled by the owner): changing the release files URL starts an attempt at once and resets the backoff, so a hub started before the setting was made doesn't wait up to an hour. An internal signal, not an API.
  - **`failed` reflects the last attempt's failure of any kind** (ruled by the owner), not only verification. The reason is a fixed code with a hub-written sentence (`notFound`, `unreachable`, `tooLarge`, `signature`, `versionMismatch`, `parse`), never raw error text or anything from the fetched bytes: the distribution point is untrusted, and detailed network errors through an unauthenticated API would make the hub a prober of internal hosts. `none` carries a reason code too (`developmentBuild`, `notConfigured`). Auditing stays as AC 11 says.
  - *Settled in review of task b:* the release files URL must be printable ASCII (an internationalised host is entered as Punycode), and trailing slashes are stripped so the stored value never ends in one. The agent image repository is at most 255 characters. `GET /api/v1/release` reports the version the fetcher was built with. The hub's tests can set the build version, trusted keys and HTTP client through an unexported seam, so a started hub is tested reaching `verified`.
  - **Defaults:** backoff doubles from 10 s to 1 h with ±20% jitter; 30 s timeout per file; at most 10 redirects, each HTTPS; the HTTP client is injected for tests; production uses the system roots and proxy variables. Artifact entries in the API carry only AC 10's fields.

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
