# M2 Access: specs

The M2 scope is in [ARCHITECTURE.md §16](../../ARCHITECTURE.md#16-roadmap), and its design in [§9.1](../../ARCHITECTURE.md#91-authentication-and-authorization) and [§9.7](../../ARCHITECTURE.md#97-the-hubs-own-tls). How specs are sized and run is in [orchestration.md](../../process/orchestration.md).

**The first release comes after HTTPS and sign-in, and before the rest of M2** (decided 2026-12-21). The trials on TrueNAS, the Raspberry Pi and Windows that M1 put off need published builds ([install-bundles](../m1/install-bundles-trials.md), [agent-update](../m1/agent-update-trials.md)). That release is also the first real deployment: a hub that can be left running, beside the existing monitoring, and is updated as development goes on.

The split below is a proposal until each spec is agreed.

| # | Spec | Contents | Depends on | Status |
|---|---|---|---|---|
| 1 | [`m2/hub-tls`](hub-tls.md) | HTTPS from the first start with a self-signed certificate the hub makes itself, its fingerprint in the log, reachable by IP address, `elohim-hub tls reset` | M1 | Done |
| 2 | [`m2/accounts-and-sessions`](accounts-and-sessions.md) | First admin with a setup token, sign-in with a password, sessions, login limits, roles and a permission check on every endpoint, users in the audit log | 1 | Done |
| 3 | [`m2/second-factor`](second-factor.md) | TOTP, one-time recovery codes, a way back in from the hub's host | 2 | In build |
| 4 | `m2/first-release` | Hub image, CI and release workflows, signing key, demo and fixture pages out of release builds, two pre-releases, the trials M1 put off. For a hub that stays running: a tested upgrade from the previous release and the way back, saving the master key off the machine, one command for a consistent backup and tested steps to restore it. A user page on the hub's certificate: the browser's warning, comparing the fingerprint, the change every two years and `elohim-hub tls reset`, in Docker too. A user page on getting back in: a wait after failed sign-ins, a forgotten password, a lost phone, or both, each with its command. Also checks that a hub in a container sees each visitor's own address and not Docker's, since the limits on sign-ins and on connections count by address, and that the hub's log can't fill the disk: it has a line for each request and each failed handshake, the systemd journal has a size limit of its own, Docker's default log has none | 1, 2, 3 | Not started |
| 5 | `m2/hub-update` | The hub shows that a newer release exists and updates itself on request, with the agent beside it; what happens when the new version doesn't start. Automatic updates stay in M7 | 4 | Not started |
| 6 | `m2/hub-tls-config` | Imported certificates, the redirect from HTTP, checks before switching and confirmation from the new address, refusing names other than the hub's own, what the hub serves when its certificate is expired or broken | 1, 2 | Not started |
| 7 | `m2/hub-acme` | `DNSProvider`, ACME over DNS-01 for the hub's own certificate, renewal | 6 | Not started |
| 8 | `m2/passkeys-and-step-up` | Passkeys and security keys, step-up re-authentication | 3, 6 | Not started |
| 9 | `m2/access-screens` | Managing users, sessions and login policy; viewing and purging the audit log; deleting machines | 8 | Not started |
| 10 | `m2/master-key-rotation` | Re-wrapping the data keys, the new key shown once | 8 | Not started |
| 11 | `m2/first-run-setup` | The whole first run in one flow: token, TLS mode, first admin, recovery codes, saving the master key. | 3, 7, 8 | Not started |

**Status values:** Not started · Drafting · Agreed · In build · Done.
