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

- **Settled before building task a (AC 1–3)** *(pre-build question pass, 2026-12-17)*:
  - **Shared TLS:** one constructor per side in `internal/shared/`, with TLS 1.3 only and `X25519MLKEM768` only. Each takes its certificate source and verification callback as parameters, so no agent-facing `tls.Config` can skip the policy. The pin check, the hub certificate and agent-certificate checks are built by later tasks. The positive test asserts the negotiated group (`ConnectionState.CurveID`).
  - **The hub's client configuration sets `InsecureSkipVerify` with a mandatory `VerifyConnection`**, the one exception `security.md` allows (ruled by the owner), since Go's client check rejects the self-signed, URI-SAN-only and expired certificates this spec needs. Task a builds the hook and a test that an unverified peer fails; the agent-certificate checks come in task d.
  - **A pending agent presents a self-signed certificate** over its new key, built in memory at each start. The hub compares the CSR's public key with the peer certificate's. The hub tells an enrollment, normal or renewal-only connection apart by what the agent presents.
  - **Toolchain:** `buf`, installed with `go install` at a pinned version like `golangci-lint`, with `protoc-gen-go` and `protoc-gen-go-grpc` as local plugins pinned as `tool` lines in `go.mod` (no remote plugins, so `task check` needs no network). `.proto` files go in `api/proto/elohim/agent/v1/`. The `generate` and `generate-check` tasks are extended. No `buf lint` gate. Generated Go lives under `internal/shared/`, and `*.pb.go` joins the generated-file excludes of the Semgrep naming rules.
  - **Naming in `.proto` files follows Protobuf's own style guide** (ruled by the owner; quality.md "Decided by the language or the formatter").
  - **One service, `Agent`.** Later tasks restrict each connection kind to its RPCs with an allowlist interceptor.
  - **Enrollment and renewal are two unary RPCs each:** a begin step returns the CSR (and, for enrollment, the token), and a complete step delivers the certificate. Enrollment and renewal have separate pairs, so an enrolled agent never produces a message holding a token.
  - **Message size caps:** per RPC on the hub (call options, where untrusted data arrives), one server-wide receive cap on the agent, and send caps on both sides. 64 KiB for this spec's RPCs, as named constants in the shared package. An oversized message fails with `ResourceExhausted` and no handler runs, tested against a stub service. No other transport limits in this task.
  - **Connection report:** one `hardware_model` string composed by the agent. OS and architecture are strings holding GOOS and GOARCH values. Version, OS, architecture and hostname are required; the other fields may be empty (no DMI in some VMs, no `os-release` ID on Windows). Limits are shared constants beside the message: 256 bytes per string, 253 for the hostname, core count 1–4096. Task e builds the validation.
  - **Heartbeat** is a unary RPC with empty messages; the metrics spec adds fields. The version handshake service belongs to `m1/agent-update`.
- **Settled in review of task a** *(2026-12-17)*:
  - **The hub caps an agent's status text and trailers too:** a failed RPC's `grpc-message` and details arrive in trailers, outside the message cap, so the hub's dial options also limit the header list to the message cap. Later tasks log an agent's status text only as a bounded structured field.
  - **Kept as defence in depth:** the hub's stream interceptor (a method with no limit fails closed, for streams too, so a later streaming RPC can't skip the table) and session tickets disabled on the agent (every connection is a full handshake).
  - **The caps are options callers must pass,** not constructors: every agent-facing `grpc.NewClient` and `grpc.NewServer` takes them, and tasks c and d test that the real agent server and hub dialer refuse an oversized message.
  - **The token is never logged or formatted:** generated messages print every field, so the field's comment says so and reviews check it.
- **Settled before building task b (AC 4–7)** *(pre-build question pass, 2026-12-17)*:
  - **Machine state is computed** in one function from stored facts (current certificate, token expiry and use, certificate expiry) plus the dialer's in-memory connection status. Nothing stale survives a crash. The OpenAPI enum is declared now: `awaitingEnrollment`, `tokenExpired`, `tokenRejected`, `down`, `up`, `certificateRejected`, `certificateExpired`. Task b can only produce the first two. An enrolled machine that hasn't connected since the hub started is `down`. `state` is the connection state; `m1/host-screens` reshapes it later.
  - **Issuing a token changes only the token.** An enrolled machine keeps its certificate and connection until an enrollment with the new token succeeds. `tokenExpired` applies only to a machine with no current certificate. Token hash, expiry and use time are columns on the machine row, one token at a time. Reissue silently replaces a live token, as AC 5 says; the audit entry records whether an unused, unexpired token was replaced.
  - **Certificate rejected isn't stored:** the hub keeps dialing with backoff and judges each connection afresh.
  - **The agent's reported details** are one optional nested object in the list (AC 15's fields), stored in typed nullable columns, absent until task e fills them.
  - **No dialer hook in task b.** The enrollment task adds the notification when registration or a new token should start dialing.
  - **Address:** IPs parsed with `netip`, stored in canonical form, unmapped. Zones, unspecified and multicast addresses are rejected; loopback is allowed. Hostnames are lower-cased, at most 253 characters, labels up to 63, single labels allowed. A trailing dot is rejected. A name whose last label is all digits is rejected unless it's an IP. Punycode only. A unique constraint on the normalised address and port gives the 409.
  - **Display name:** 1–64 Unicode code points, valid UTF-8, no control or format characters (Cc, Cf), no leading or trailing whitespace. Not unique: AC 4 gives 409 only for address and port.
  - **Request bodies** with unknown fields or duplicate names get 400. An omitted port means 7475.
  - **Field errors:** a 400 problem carries an optional `errors` array of `{pointer, detail}` (a JSON Pointer, as in RFC 9457 §3), the shape later specs reuse.
  - **Token text:** 64 lower-case hex characters. The hash is SHA-256 of the raw 32 bytes. The pin is exactly `sha256:` plus 64 lower-case hex. Errors never echo a token.
  - **Responses:** registration (201, no `Location`) and token issue (200; 404 problem for an unknown ID) return the same shape: machine ID, pin, token and token expiry. Both send `Cache-Control: no-store`. The list also carries the token expiry, which isn't secret.
  - **Machine ID:** the vault's key-ID form (lower-cased `rand.Text()`).
  - **Times** are Unix milliseconds, absent when there's no value. The list is ordered by display name (case-insensitive), then ID; no pagination.
  - **Audit:** only successful registrations and token issues (`machine.registered`, `machine.token_issued`), with actor type `anonymous`, target the machine, and details of address, port and token expiry, never the token or its hash. Appended in the main-database transaction before the commit. Source IP from the request's remote address, never forwarded headers.
  - **Clock:** a `func() time.Time` passed to the machines package, which later tasks reuse.
- **Settled in review of task b** *(2026-12-17)*:
  - **Legacy numeric hostnames:** a last label that is all digits, or `0x` followed by hex digits (the WHATWG "ends in a number" rule), is refused unless the whole address is an IP, so `0x7f000001` can't register beside `127.0.0.1`.
  - **Display names** also refuse line and paragraph separators (Zl, Zp) and U+FFFD, the replacement character an escaped lone surrogate decodes to.
  - **No rate limit or machine cap on registration and token issue in M1:** these are admin endpoints, authenticated from M2 like every other; security.md's pre-authentication limits mean login, setup and agent enrollment. The M1 hub is development-only and binds to loopback by default.
- **Settled before building task c (AC 8–11)** *(pre-build question pass, 2026-12-17)*:
  - **Formats:** token and pin as in task b, validated strictly. A validation error never echoes the token.
  - **Shared code:** task a's package also exports one function that computes the pin from a SubjectPublicKeyInfo, used by `hubkeys` and the agent. The agent compares pins in constant time, on the leaf certificate only.
  - **`run` registers the `Agent` service unimplemented.** AC 10's test asserts on the server side, with a counting interceptor, that no handler ran for each of the three peers.
  - **State:** one versioned file, written to a temporary file in the same folder, synced, then renamed (mode `0600`), so AC 8's replacement and AC 18's atomic store are one mechanism. The folder is created `0700` if missing, and an existing folder's mode isn't changed. The key is stored as PKCS#8. After enrollment the file keeps a SHA-256 of the used token (for `m1/install-bundles` AC 5), never the token. A renewal's new key stays in memory until its certificate arrives.
  - **Pending** means pin, key and token with no certificate; **enrolled** means pin, key and certificate. Anything else is an error exit that names the problem. `run` never checks its own certificate's validity period (AC 20).
  - **Settings:** the state folder is required, with no default (per-platform defaults belong to `m1/install-bundles`). `enroll` also reads `ELOHIM_AGENT_HUB_PIN` and `ELOHIM_AGENT_TOKEN`, so the token can stay off the process list. `--listen` is `host:port`, default `:7475`. A bare or unknown command prints usage and exits non-zero. Logs are `slog` JSON on stdout at info. `run` stops on SIGINT or SIGTERM.
  - **The certificate is read per handshake** from in-memory state, so renewal needs no restart. The state folder is read at start only.
  - **Rate limiting:** a sliding log of admitted attempts only, with an injectable clock, wrapping the `net.Listener` so over-limit connections are closed in `Accept`. Counting only admitted attempts bounds the log at 60 entries. The source is the exact IP (unmapped, zone dropped). Limits are constants; the limiter is injectable so later in-process tests can make many connections. Closed attempts are logged as a summary at most once a minute. A connection that hasn't completed its handshake within 10 s is closed.
  - **Known limitation:** the overall limit lets any host that can reach the port keep the hub out (denial of monitoring, shown as down). The agent can't exempt the hub before the handshake.

- **Settled in review of task c** *(2026-12-17)*:
  - **`enroll` replaces the old key and certificate at once** (ruled by the owner, AC 8 as written): on an enrolled machine, a well-formed but bad token leaves it offline until a new token is issued and `enroll` is run again. Re-enrolling is a deliberate step; keeping two identities in the state file isn't worth it.
  - **"Never echo the token" covers the secret wherever it was typed:** validation errors quote no setting values or stray arguments, so swapping the pin and the token leaks nothing. Operational errors after validation (the state folder has no enrollment, the listen address can't be bound) and the success log still name the folder and address: they're needed to act on.
  - **The agent's `VerifyConnection` runs before the hub's proof of possession** (Go's TLS 1.3 server): it must be a pure accept/reject with no side effects.
- **Settled before building task d (AC 12–14)** *(2026-12-17)*:
  - **An interrupted enrollment needs a new token** (ruled by the owner): the token is consumed at signing, so if the certificate never reaches the agent, its next attempt presents a used token. Like a wrong token, that shows **token rejected** (AC 13) and the hub stops dialing until a new token is issued: one audit entry, not one per redial, and no retry path in the token check. Task d stores the rejection on the machine row, and a new token clears it. *Ruled again by the owner in review of task d:* this holds even though the hub has already stored the certificate. A current certificate that has never been presented in a verified handshake doesn't make the machine enrolled for the "never taken offline" rule, so an interrupted enrollment (first or with a reissued token) shows **token rejected** and dialing stops.
  - **Task d also takes AC 16** (backoff and re-resolving on each attempt), because the redial loop is the dialer; task e is AC 15 and 17. Task d builds both halves of enrollment: the hub's, and the agent's handlers on task c's state store (storing the certificate, keeping the token's hash and dropping the token in one atomic write). It starts once task c is merged.
  - **One gRPC connection per dial attempt**, resolved by the hub, closed when it leaves Ready, never reused. The connection's kind (enrollment, normal, later renewal-only) and the peer's key are facts about that one connection; both enrollment calls must see the same peer certificate.
  - **The dialer** owns one goroutine per machine to dial. The registry calls an injected, non-blocking `func(machineID string)` after a commit (registration, new token); the dialer re-reads the machine row before every attempt, so a lost wake-up heals at the next attempt, and start-up takes the same path. After a successful enrollment the hub redials at once, without advancing the backoff.
  - **Which machines are dialed:** no certificate and a live token: dialed; no certificate and an expired token: not dialed (`tokenExpired`, computed, so no expiry timer); a stored token rejection: not dialed (`tokenRejected`); a new token clears the rejection and resumes dialing. A machine with a current certificate is always dialed. *Ruled by the owner:* a rejected token never takes an enrolled machine offline. On such a machine enrollment is only attempted while it holds an unused, unexpired token; a rejected token ends that token only (no stored rejection), and any other non-CA certificate shows **certificate rejected**.
  - **Token check:** exactly 32 bytes, else wrong; the hash compared with `subtle.ConstantTimeCompare` in Go, not in SQL; checked in the order wrong, used, expired, then the CSR. Expiry is judged at check time by the injected clock; a token that runs out unpresented writes no audit entry. Consumption is a conditional update in the same transaction that stores the certificate and appends the audit entry, committed before `CompleteEnrollment` is sent. The rejection is one nullable timestamp on the machine row; its reason is in the audit entry.
  - **A bad CSR** (malformed, bad signature, a key other than the connection's, or not Ed25519) is treated like a rejected token: no certificate, one audit entry, `tokenRejected`, dialing stops (by analogy with the owner's interrupted-enrollment ruling: a real agent never does it).
  - **Certificates** live in an `agent_certificates` table, one row per machine and role (`current`; task f adds `pending`), with DER, SHA-256 fingerprint, serial, validity and CA ID; no history (audit.db has it). "Is current" is exact DER equality on top of the chain and SAN checks, and the check reports which stored certificate matched.
  - **Issued certificate contents:** only the public key comes from the CSR (its subject, SANs and extensions are ignored). Subject CN is the machine ID; exactly one URI SAN and no DNS or IP SANs; key usage digital signature, EKU server auth only, not a CA; a 128-bit random serial; not-before is now (no backdating), not-after now + 30 days. Agent keys must be Ed25519 (AC 8), a named allowlist; CA algorithm agility (§9.6) is unaffected.
  - **Classifying the peer:** a leaf that chains to the agent CA gets AC 14's checks (exactly one URI SAN, equal to `urn:elohim:machine:<id>`, and current); anything else is a pending agent, acceptable only when the machine expects an enrollment. `VerifyConnection` does no database work: the machine's facts are loaded before the dial, and the loop writes audit entries and state afterwards. An expired current certificate fails the handshake as its own kind, shows `certificateExpired` and keeps being dialed, with no audit entry (task f turns it into the renewal-only connection); so the chain is checked at a time within its validity, and expiry is judged by the injected clock.
  - **The hub's TLS certificate** is built in memory at start from the identity signer, not stored or audited, with a long fixed validity (agents check only the pin) and EKU client auth.
  - **Audit:** issuing a certificate is an ordinary entry, `agent_certificate.issued`, actor `system`, target the machine, details serial, expiry, reason (`enrollment`; task f adds the renewal reasons), fingerprint, CA ID and, when AC 5 replaces a certificate, the replaced serial. Failures are `machine.enrollment_failed` and `machine.certificate_rejected`, with a fixed reason code, the presented certificate's fingerprint and the dialed address; never the token or its hash, and no text from the agent's certificate or gRPC status. Rejections are deduplicated in memory: one entry when a machine enters rejected, another when the fingerprint or reason changes; redials are logged at debug.
  - **RPC allowlists on both sides, deny by default:** the hub's client interceptor keys on the connection's kind (`enrollment` allows only the enrollment pair; `normal` everything else; task f adds `renewalOnly`). The agent's server interceptor keys on its state: pending allows only the enrollment pair, enrolled refuses it. The agent checks only that a delivered certificate parses and holds its pending key, then stores it and presents it from the next handshake.
  - **Timeouts:** 10 s for connect plus handshake, 10 s per enrollment RPC, as named constants.
  - **After a verified handshake** the API state stays `down` and last seen unset until task e's heartbeats; task d keeps an internal connected status for its tests. Live-channel updates aren't in this spec.
  - **AC 5's last clause is task d's** (ruled in review of task b): enrolling an already-enrolled machine with a reissued token replaces its certificate, tested there; "in any state" is tested for the enrolled states once they exist. Task d also extends the state function for used and rejected tokens.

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
13. A wrong, used or expired token, or a CSR for another key, gets no certificate and writes an audit entry. A machine whose token expired before enrollment shows **token expired**, and the hub stops dialing it until a new token is issued. A wrong or used token likewise shows **token rejected**, and the hub stops dialing until a new token is issued. A machine with a current certificate is never taken offline this way: a rejected token only ends that token, and the machine keeps being dialed.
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
