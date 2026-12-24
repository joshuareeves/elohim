# M2 Access: specs

The M2 scope is in [ARCHITECTURE.md §16](../../ARCHITECTURE.md#16-roadmap), and its design in [§9.1](../../ARCHITECTURE.md#91-authentication-and-authorization) and [§9.7](../../ARCHITECTURE.md#97-the-hubs-own-tls). How specs are sized and run is in [orchestration.md](../../process/orchestration.md).

**The first release comes after HTTPS and sign-in, and before the rest of M2** (decided 2026-12-21). The trials on TrueNAS, the Raspberry Pi and Windows that M1 put off need published builds ([install-bundles](../m1/install-bundles-trials.md), [agent-update](../m1/agent-update-trials.md)). That release is also the first real deployment: a hub that can be left running, beside the existing monitoring, and is updated as development goes on.

**The first release is specs 4 to 8** (split agreed by the owner, 2026-12-23). Hubs before `v0.1.0` are for trials only, because backups and a tested way back come with spec 7. The rest of the split is a proposal until each spec is agreed.

| # | Spec | Contents | Depends on | Status |
|---|---|---|---|---|
| 1 | [`m2/hub-tls`](hub-tls.md) | HTTPS from the first start with a self-signed certificate the hub makes itself, its fingerprint in the log, reachable by IP address, `elohim-hub tls reset` | M1 | Done |
| 2 | [`m2/accounts-and-sessions`](accounts-and-sessions.md) | First admin with a setup token, sign-in with a password, sessions, login limits, roles and a permission check on every endpoint, users in the audit log | 1 | Done |
| 3 | [`m2/second-factor`](second-factor.md) | TOTP, one-time recovery codes, a way back in from the hub's host | 2 | Done |
| 4 | [`m2/ci`](ci.md) | The full check on GitHub's runners for every push, tests on Windows, Dependabot's version updates | 3 | Done |
| 5 | [`m2/hub-image`](hub-image.md) | The hub's image and compose file, port 443, demo and fixture pages out of release builds. Checks that a hub in a container sees each visitor's own address and not Docker's, since the limits on sign-ins and on connections count by address, and that the hub's log can't fill the disk: it has a line for each request and each failed handshake, the systemd journal has a size limit of its own, Docker's default log has none. A user page on installing the hub and on its certificate: the browser's warning, comparing the fingerprint, the change every two years and `elohim-hub tls reset`, in Docker too | 4 | In build |
| 6 | `m2/release-workflow` | The signing key, and a version tag that builds, signs and publishes a release. The tag `latest` for the hub's image, which pre-releases don't move, and the image's line for the compose file on the release's page. `compose.yaml` with version and digest among the release's files. Whether a release's hub knows the address of its files and the agent's image by itself, instead of the admin entering both. Ends with the first pre-release | 5 | Not started |
| 7 | `m2/backup-and-upgrade` | For a hub that stays running: one command for a consistent backup and tested steps to restore it, also with the master key that the user saved off the machine, a tested upgrade from the previous release and the way back, also for the metric history, which an older hub sets aside today if only that database is newer. A user page on getting back in: a wait after failed sign-ins, a forgotten password, a lost phone, or both, each with its command. Ends with the second pre-release | 6 | Not started |
| 8 | `m2/first-release` | The trials M1 put off, with the two pre-releases; then `v0.1.0` and the first real deployment. There, the network figures are compared with the machines' own: Windows can list one adapter twice, which counts its traffic twice ([metrics-collection](../m1/metrics-collection.md)) | 7 | Not started |
| 9 | `m2/hub-machine-agent` | The agent for the hub's own machine, in the hub's compose file, which pairs by itself ([ARCHITECTURE §7](../../ARCHITECTURE.md#the-hubs-own-machine)). Until then that machine is added like any other | 8 | Not started |
| 10 | `m2/hub-update` | The hub shows that a newer release exists and updates itself on request, with the agent beside it; what happens when the new version doesn't start, and that a later `docker compose up` doesn't bring back the version that the compose file names. Automatic updates stay in M7 | 8, 9 | Not started |
| 11 | `m2/hub-tls-config` | Imported certificates, the redirect from HTTP, checks before switching and confirmation from the new address, refusing names other than the hub's own, what the hub serves when its certificate is expired or broken | 1, 2 | Not started |
| 12 | `m2/hub-acme` | `DNSProvider`, ACME over DNS-01 for the hub's own certificate, renewal | 11 | Not started |
| 13 | `m2/passkeys-and-step-up` | Passkeys and security keys, step-up re-authentication | 3, 11 | Not started |
| 14 | `m2/access-screens` | Managing users, sessions and login policy; viewing and purging the audit log; deleting machines | 13 | Not started |
| 15 | `m2/master-key-rotation` | Re-wrapping the data keys, the new key shown once | 13 | Not started |
| 16 | `m2/first-run-setup` | The whole first run in one flow: token, TLS mode, first admin, recovery codes, saving the master key. | 3, 12, 13 | Not started |

**Status values:** Not started · Drafting · Agreed · In build · Done.
