# Spec m1/agent-enrollment

**Status:** In build · **Milestone:** M1 · **Depends on:** [m1/vault-pki](vault-pki.md) · [M1 index](README.md)

The hub ↔ agent connection: registering a machine, enrolling its agent, and keeping a live mTLS connection to it. Security-critical (agent-facing, PKI). It ends in a hub that, given a registered machine and an agent started with that machine's pin and token, enrolls the agent, connects to it, renews its certificate, and shows it up or down.

## Decisions

- **Scope:**
  - **In:** `api/proto` for the hub ↔ agent protocol; the register-machine API, which creates the one-time token; the listen-only agent pinned to the hub key; enrollment (token → CSR → ~30-day certificate); renewal over the live connection; the hub dialer with backoff and heartbeats; up/down state; certificate-signing entries in `audit.db`.
  - **Not in:** install bundles, service registration, firewall rules and per-platform state folders (`m1/install-bundles`); deleting machines (M2, step-up); zones (`m1/host-screens`).
- **Enrollment is mutual** ([ARCHITECTURE §7](../../ARCHITECTURE.md#registration-and-enrollment)): the hub proves itself with its pinned key first; the agent then presents the one-time token and a CSR for the key it used in that connection. The certificate names the machine's Elohim ID. No revocation: the hub only stops dialing a removed machine.
- **Renewal after expiry is allowed, and only the current certificate counts** (ARCHITECTURE §7): an expired certificate allows nothing but renewal; the hub records each machine's current certificate and accepts no other; every renewal uses a new key.
- **The hub is the gRPC client, the agent the server.** The hub's TLS certificate is self-signed with its identity key: agents check only the pin, never a chain or expiry.
- **Agent port:** `7475` by default, configurable. Below the Linux ephemeral range; not used by anything in the lab or by common homelab software we know of.
- **Timings:** token valid 15 minutes (a user installs the agent right after registering, and a new token is one click); certificates 30 days, renewed at two-thirds of their lifetime; heartbeat every 15 s, down after 3 misses; dial backoff 1 s to 60 s with jitter.
- **M1 API actions are audited with actor type `anonymous`**, since there are no users until M2. This adds a value to the actor types of `m1/vault-pki` (user, system).
- **Tests** run hub and agent in-process over loopback with real TLS, with an injectable clock for expiry and renewal timing.

- **Amended after agreement (2026-12-16):** the connection report (AC 15) gained OS ID, hardware model, CPU model and core count, for the host tiles' hardware line and machine-type icon (`m1/host-screens`). Tokens are valid 15 minutes instead of 24 hours (Timings, AC 5).

## Acceptance criteria

### Protocol

1. The hub ↔ agent protocol is defined in `api/proto` (package `elohim.agent.v1`). The generated Go code is committed, and `task check` fails if it's out of date.
2. Both sides accept only TLS 1.3 with `X25519MLKEM768` key exchange. A peer offering only TLS 1.2 or only classical key exchange fails the handshake, tested in both directions.
3. Every RPC has a maximum message size on both sides. Oversized messages are rejected without being processed.

### Registration API

4. `POST /api/v1/machines` registers a machine: hostname or IP, agent port (default 7475), display name. Input is validated (RFC 1123 hostname or IP literal, port 1–65535, display name length and allowed characters); invalid input gives 400 and a second registration of the same address and port gives 409, both as problem details. The response holds the machine ID, the hub pin and the token. This is the only time the token is ever returned.
5. A token is 32 bytes from `crypto/rand`, valid 15 minutes. The hub stores only its SHA-256 hash. `POST /api/v1/machines/{id}/token` issues a new token, replacing the old one, in any state; enrolling with it replaces the machine's certificate.
6. `GET /api/v1/machines` lists machines with display name, address, state, the agent's reported details and last seen. It never returns tokens or their hashes.
7. Registering a machine and issuing a token each write an audit entry.

### Agent

8. `elohim-agent enroll --hub-pin <pin> --token <token>` validates both formats, generates a new Ed25519 key, and stores key, pin and token in the state folder (`ELOHIM_AGENT_STATE_DIR` / `--state-dir`), replacing any earlier key and certificate. On Linux the files are mode `0600`.
9. `elohim-agent run` listens on `ELOHIM_AGENT_LISTEN` / `--listen` (default all interfaces, port 7475). It exits with an error if the state folder holds neither a certificate nor a pending enrollment.
10. The agent completes a handshake only with a peer whose key matches the pin. Any other peer is disconnected before any RPC, tested with a wrong key, a certificate from the agent CA, and no certificate.
11. More than 10 connection attempts a minute from one source address, or 60 a minute overall, are closed before the TLS handshake starts.

### Enrollment

12. The hub dials every registered machine. For a machine awaiting enrollment, the agent sends its token and a CSR. The hub checks that the token's hash matches this machine and that it's unused and unexpired, and that the CSR's key is the key the agent used in this connection. It then signs a 30-day certificate through the agent CA's `Signer`, with the machine ID as a URI SAN (`urn:elohim:machine:<id>`) and server-auth key usage. The token is consumed and can't be used again.
13. A wrong, used or expired token, or a CSR for another key, gets no certificate and writes an audit entry. A machine whose token expired before enrollment shows **token expired**, and the hub stops dialing it until a new token is issued.
14. Every later connection is mutual. The hub accepts the agent's certificate only if it chains to the agent CA, its URI SAN matches the machine being dialed, and it's the machine's current certificate (or the pending one, AC 19). Otherwise the machine shows **certificate rejected**, an audit entry is written and the connection is closed.

### Connection

15. After connecting, the agent reports its version, OS, OS version, OS ID (e.g. the `ID` from `/etc/os-release`), architecture, hostname, hardware model (the device-tree model on a Pi, DMI vendor and product on x86 Linux, `Win32_ComputerSystem` on Windows), CPU model and core count. The hub rejects a report with an over-long field, invalid UTF-8 or control characters, and stores valid reports on the machine record.
16. The hub redials with exponential backoff from 1 s up to 60 s with jitter, resolving the hostname again on each attempt. Dialers stop cleanly on hub shutdown.
17. The hub sends a heartbeat every 15 s. A machine is **up** while heartbeats succeed, and **down** after 3 consecutive misses or when the connection drops. Last seen is recorded, and the hub reconnects by itself.

### Renewal

18. At two-thirds of a certificate's lifetime, the hub has the agent renew: the agent generates a new key and sends a CSR, the hub issues the certificate, and the agent stores the new key and certificate atomically and uses them from the next connection. A failed renewal is retried with backoff, logged and audited.
19. Renewal survives interruption. Until the agent first connects with the new certificate, the hub accepts both the current and the newly issued one. Once the new one is used it becomes current, and the old one is no longer accepted. Tests interrupt renewal at each step.
20. With an expired current certificate, the hub connects only to renew. It calls no other RPC and accepts no other data until the agent reconnects with the new certificate. An expired certificate that isn't current is rejected like any other.
21. Every issued certificate writes an audit entry with the machine ID and name, serial number, expiry, and reason (enrollment, renewal or renewal after expiry).

## Out of scope

- Install bundles, services, firewall rules, per-platform state folders and Windows file permissions (`m1/install-bundles`).
- Deleting machines, zones, and any UI.
- Metrics and module traffic over the connection (`m1/core-metrics`, `m1/module-sdk`).
- The "automated renewal failed" alert (M3).
