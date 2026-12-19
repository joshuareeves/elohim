# Spec m1/agent-update

**Status:** In build · **Milestone:** M1 · **Depends on:** [m1/agent-enrollment](agent-enrollment.md), [m1/release-manifest](release-manifest.md) · [M1 index](README.md)

Updating agents to the hub's current verified release: the hub tells an agent to update, and the agent pulls the artifact from the distribution point, checks it, and swaps and restarts.

## Decisions

- **Hub-directed pull** ([ARCHITECTURE §7](../../ARCHITECTURE.md#self-update)), replacing the earlier push over the agent connection: the hub picks the target version and sends the agent the signed manifest; the agent verifies it, fetches the artifact from the distribution point (the same one installs use) and checks its hash. Native agents swap the binary and restart the service; container agents are recreated by a helper container that pulls the image by digest. Agents fetch only what the hub names.
  - **Why:** the distribution point already has to be reachable from every zone for first install. Pulling from it removes the hub's artifact store and chunked image transfer over gRPC. The cost: hosts need ongoing access to it, and updates fail (agents stay on their version) while it's down.
  - **The hub updates itself the same way** (M7): it pulls its own image from the distribution point by digest, through a helper container.

- **The agent's target is the hub's current release** (lockstep, [m1/release-manifest](release-manifest.md)), but **an agent never compares against the hub's version.** It checks the signature and the hash, so a later move to independent versions needs no agent change.
- **Agents accept any signed release the hub names, older ones included.** In M1, rolling back a bad release means redeploying the previous hub and updating its agents to that version; a downgrade check would block that. It would only guard against a compromised hub, which can command agents anyway; rollback through the distribution point is already blocked by the hub accepting only its own version's manifest.
- **Older agents keep working until they're updated** (e.g. a host whose maintenance window is days away):
  - **The agent protocol has a major version,** the proto package's (`elohim.agent.v1`). Within a major version changes are additive only; a field or RPC an older agent lacks means that feature is unavailable on it. A breaking change is a new package.
  - **The hub always speaks the current protocol major and the one before it (N−1).** A small version-neutral handshake at connect tells the hub which one the agent speaks. An agent outside that range shows as **incompatible** and needs a reinstall.
  - This is separate from the module ↔ agent protocol version in `m1/module-sdk`.

- **An agent never updates itself.** Every update is the hub asking for it: on request, or automatically when the hub sees an agent behind the current release and that machine's auto-update setting is on. Whether the hub updates itself automatically is a hub setting too (M7).
- **M1 updates only on request:** the API asks for one machine's update. The per-machine auto-update setting comes in M7, together with the hub's own auto-update, so both kinds of automatic arrive together.
  - **Why:** while Elohim is alpha and releases come often, each release is tried on one machine first, by hand.
- **No rollback in M1.** A failure before the swap (download, hash, signature, disk) changes nothing: the agent stays as it is and reports the error. After the swap, a new version that crashes or never reaches the hub leaves the host down until a fresh install bundle is pasted. Updating by hand, one machine first, keeps that to the machine being tried.
  - **Native updates need no helper:** the agent puts the new binary in place and exits, and the service manager restarts it.
  - **Rollback comes with auto-update in M7.** Rollback logic runs in the old agent, so the first update after the release that adds it is still unprotected.
- **Updating the agent doesn't touch the host's workloads:** a native update restarts only the agent's service, a container update recreates only the agent container.

- **Container update:** the agent has Docker pull `<agent image repository>@<digest>` with the digest from the verified manifest, so Docker enforces it. A short-lived helper container started from the agent's **current** image (code already proven on that host) reads the agent container's configuration, stops and renames the old container, creates the new one with the same configuration and labels (so Compose still treats it as its own) on the new image, starts it, and removes the old one.
- **Removal has to know what an update leaves** (`m1/install-bundles` ACs 13–15, added 2026-12-19): new files get the installers' names (`elohim-agent.exe.new`, `elohim-agent.new.XXXXXX`), and a container update removes the image it replaced or the docs for removal change, since `docker compose down --rmi all` removes only the image that `compose.yaml` names. Before building, settle what happens when `down` runs during an update. The Windows removal ends only a process that runs from `elohim-agent.exe`: check what Windows reports for one whose file was renamed to `.old`.
- **The compose file stays pinned to the install-time digest.** Re-running `docker compose up` in that folder later puts the agent back on the old version. That's harmless and visible: the agent keeps working, the machine list shows it behind the current release, and it's updated again. The docs say so.
  - **Why not tags, as Watchtower, Beszel and others use:** their images live on Docker Hub or GHCR. Ours live on the distribution point, a DMZ host (ARCHITECTURE §5's primary threat). Trusting a tag there would let whoever compromises it run code as root on every host that installs or updates. Digests from the signed manifest keep it to failed installs and updates.
  - **Not done:** a local tag that updates move, which keeps re-runs current but makes the Docker bundle a command instead of a file, so it wouldn't install as a TrueNAS custom app; and the helper editing `compose.yaml` on the host.
- **Build order** *(2026-12-19)*: task a (ACs 1–2), then b (ACs 3, 4 and 11: the request, the protocol, the agent's checks of the manifest, and the status), then c (ACs 5–7, native) and d (ACs 8–10, container), which can run in parallel. AC 12's docs, and what the removal has to know, go with the task that makes them necessary: c for Linux and Windows, d for Docker. Until c and d, an agent refuses an update its packaging can't do yet, with a reason.

## Acceptance criteria

### Protocol versions

1. A version-neutral handshake service, in its own proto package outside `elohim.agent.v1` and never changed incompatibly, reports the agent's protocol major and version. The hub calls it first on every connection and speaks majors N and N−1 (in M1 only v1 exists). An agent reporting any other major shows as **incompatible** and writes an audit entry, and the hub calls nothing else on that connection. Tested with a fake agent reporting an unsupported major.
2. `task check` fails on a breaking change to a released agent protocol package compared with `main`, using a proto breaking-change checker such as `buf breaking`.

### Update request

3. `POST /api/v1/machines/{id}/update` asks the machine's agent to update to the hub's current verified release and returns 202. It returns 409 as problem details if the hub has no verified release, the machine isn't up, the agent already runs that version, or an update is in progress. Each request writes an audit entry.
4. The hub sends the agent the manifest, its signature, the release files URL and the agent image repository. The agent verifies the signature with its compiled-in keys and parses the manifest (`m1/release-manifest` ACs 3–4), and picks the artifact for its packaging, OS and architecture. It accepts any signed release, older ones included, and never compares against the hub's version. A bad signature, a manifest that doesn't parse, or no matching artifact is refused with a reason, each with a test.
5. Downloads use HTTPS only (redirects too), with a size cap and timeouts, into a temporary file next to the current binary. The SHA-256 is checked before anything changes. Any failure before the swap (download, hash, disk) leaves the agent unchanged, deletes the temporary file and reports the reason, tested for each case.

### Native

6. **Linux:** the agent renames the verified file over its binary (atomic, same filesystem) and exits with a distinct exit code. The systemd unit from `m1/install-bundles` restarts it on failure. Tested in the Debian systemd container: the agent comes back on the new version and reconnects.
7. **Windows:** the agent renames its running executable to `.old`, moves the new one into place and exits, so the service's restart-on-failure starts the new version. The next start deletes `.old`. Tested with the file operations faked (the Windows known gap in `m1/install-bundles`).

### Container

8. The agent finds its own container through the Docker socket (the container whose process ID matches its own, which the host PID namespace makes visible), pulls `<agent image repository>@<digest>`, and checks that the pulled image has that digest.
9. A helper container started from the agent's current image recreates the agent: same configuration, mounts, network and PID mode, restart policy and labels, on the new image. The old container is renamed, and removed once the new one is running. If the new container can't be created or started, the helper removes it and starts the old one again under its original name.
10. An integration test brings up the compose bundle from `m1/install-bundles` against a test hub and a test registry holding two releases, updates the agent, and sees it reconnect on the new version with its Compose labels intact. Re-running `docker compose up -d` afterwards returns it to the old version, and the hub shows an update available.

### Status

11. `GET /api/v1/machines` shows each agent's version and protocol major, and an update state: `available` (its version differs from the current release, older or newer), `updating`, or `failed` with the reason. `updating` becomes `failed` if the agent hasn't reconnected on the target version within 10 minutes. Each outcome writes an audit entry. Reasons from the agent are length-limited and validated like other agent reports (`m1/agent-enrollment` AC 15).
12. `docs/` describes updating an agent, and that re-running an old compose file puts the agent back on its install-time version.

## Out of scope

- Automatic updates, the per-machine auto-update setting, and rollback after a new version has started (M7).
- Hub self-update (M7).
- Module dependencies such as Caddy, and third-party module binaries (M5 and later).
- Independent hub and agent versions.
- Any UI for updates (`m1/host-screens`).
