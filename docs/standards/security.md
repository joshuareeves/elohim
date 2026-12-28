# Security review checklist

> **Audience:** the security reviewer (enforce it) and developer agents (follow it).
> It applies the threat model in [ARCHITECTURE.md](../ARCHITECTURE.md) §5 and the security design in §9, alongside the OWASP Top 10.
>
> **Severity:** every item is **blocking**.
>
> This is a starting point. Add to it as features land.

## Untrusted input

**All agent data is hostile, regardless of zone (§5).** That covers metrics, names, labels, logs, module output and errors. So is API input, and anything decoded from JSON, YAML or files.

- **Validated at the boundary:** type, length, character set and range. Validation sits in the hub's agent-facing and API-facing layers, not scattered through the code.
- **Never interpreted as instructions:** agent data never selects a code path that acts on *another* machine, and never becomes a command, query or template.
- **Rendered safely:**
  - Vue templates only. **No `v-html`**, and no `innerHTML`/`outerHTML`.
  - No building HTML strings.
  - Terminal output (xterm.js) is the one sanctioned raw channel, and it never feeds back into the DOM.
- **A backup is untrusted until its seal fits** ([ARCHITECTURE.md](../ARCHITECTURE.md) §10.4). The hub checks the seal on its own copy, never on the file in the backup folder, and opens none of the databases before that. What it shows of a backup until then is only what the file claims, checked like other input.

## Injection

**Values are never built into executable strings.**

| Context | Required |
|---|---|
| SQL | Parameterized queries only. No `fmt.Sprintf` into SQL, including `ORDER BY`/column names: allowlist those. |
| Shell / processes | `exec.Command(name, args...)` with an argument list. **Never** `sh -c` with interpolated values. |
| HTML | `html/template` (auto-escaping) in Go; Vue templates in the UI. |
| File paths | `filepath.Join` plus a containment check (resolved path must stay under its root), for any path that includes input. |
| sshd / Caddy / systemd config | Generated from typed structures with values validated or escaped for that format. No string templates of untrusted values. |
| Logs | Untrusted values are logged as structured fields, never formatted into the message (prevents log injection). That is enough for what agents send. What a client of the hub sends isn't logged at all: see [The hub's log](#the-hubs-log). |

## The hub's log

**No username, and no text that a client can choose,** whether it has a session or not ([ARCHITECTURE.md](../ARCHITECTURE.md) §9.8). That goes for all that the running hub writes to its two output streams, at every level.

- **A user** is logged by ID.
- **A request** is logged with its route's pattern (`/api/v1/machines/{id}`), or as an unknown path. Never with its path, query, headers or body, nor with a method that isn't a standard one.
- **An error of the HTTPS server or of the live channel** is logged by its kind, in the hub's own words. The library's text can quote the client.
- **The hub's own errors don't quote what a client sent.** So internal errors and panics can stay in the log, with their text and stack.

These may be logged, each in a field of its own:
- the ID of a machine or a zone, for a request with a session, and only in the form that the hub's IDs have;
- the client's address;
- a setting, which an admin has stored;
- the whole error of accepting a connection, which has nothing from a client.

What agents send is an untrusted value as above. The commands on the hub's machine (`elohim-hub login …`) print usernames, since that is their purpose.

## Authority

- **Agents only speak for themselves (§5).**
  - Identity comes from the mTLS certificate, never from a field in the message.
  - A message about any machine other than the sender is rejected.
- **The agent → hub direction is report-only.** No agent message can trigger a hub action on another machine, a signing, or a secret release.
- **Every API endpoint checks a permission** (§9.1), not just "is logged in". Sensitive actions require step-up re-authentication.
- **Secrets go only to the agent that owns them** (e.g. a module's API key), and never to DMZ hosts beyond their own certificates.
- **A restore ends whatever signs somebody in or enrolls an agent only once or for a limited time:** sessions, unfinished sign-ins, temporary passwords, authenticator codes and unused enrollment tokens. The backup can't know what was used since. Anything new of that kind has to end there too. Recovery codes are the one exception: those used since the backup work again.

## Secrets and keys

- **Never in logs, errors, API responses, URLs, or the audit log body.** Redact them.
- **The master key is in no backup,** and neither is any other secret in readable form.
- **The DNS provider credential never leaves the hub.**
- **Keys are generated with `crypto/rand`.** No `math/rand` anywhere near security.
- **Comparisons of tokens, MACs and hashes use `subtle.ConstantTimeCompare`.**
- **No hardcoded credentials, keys or test secrets in code.** Gitleaks enforces this.

## Cryptography

- **Use vetted libraries only:** the Go standard library, `x/crypto`, `go-webauthn`, `lego`, `pquerna/otp`. No hand-rolled crypto, and no novel constructions.
- **TLS 1.3 only on hub ↔ agent, with `X25519MLKEM768` required** (§9.6).
- **No `InsecureSkipVerify`** outside tests, with one exception: the shared hub → agent client configuration. Go's client check can't accept a pending agent's self-signed certificate, a certificate named by the machine-ID URI SAN, or an expired certificate presented only to renew. There it's always paired with a mandatory `VerifyConnection` that does the agent-certificate checks, and a test proves an unverified peer fails. No other code sets it.
- **SSH:** agent forwarding is never enabled. Certificates are limited to the role's principals and a short lifetime.
- **Algorithms aren't hardcoded where §9.6 requires agility** (CA algorithms).

## Web

- **Cookies:** `Secure`, `HttpOnly`, `SameSite=Strict`.
- **CSRF protection** on every state-changing request.
- **A strict CSP** (`default-src 'self'`, no inline scripts).
- **Security headers** are set (`X-Content-Type-Options`, frame-ancestors). The hub sends no HSTS, a risk the owner accepted ([ARCHITECTURE.md](../ARCHITECTURE.md) §9.7).
- **Pre-authentication endpoints** (login, setup, agent enrollment) are rate-limited. They return uniform errors (no user enumeration) and cap request sizes.
- **Request bodies are size-limited everywhere** (`http.MaxBytesReader`).

## Audit

**Every security-relevant action writes an audit entry:** logins and failures, step-ups, role changes, signings, secret reads, enablement changes, CA rotation, TLS changes, backups, restores, and deleting the data that a restore replaced.

- Each entry records the actor, target, outcome and time.
- No code path performs these actions without auditing them.
- One exception: the command `elohim-hub restore` is for a hub that may not work. Its failures are only printed, and with `--delete-replaced` it warns and goes on if the audit log can't be written.
