# Spec m2/hub-tls

**Status:** Done · **Milestone:** M2 · **Depends on:** M1 · [M2 index](README.md)

The hub serves HTTPS and nothing else, from its first start, with a certificate it makes itself. It ends in a hub you open at `https://<address>`, where you compare the fingerprint your browser shows with the one in the hub's log, and a command that replaces the certificate.

## Decisions

- **HTTPS only** (decided by the owner, 2026-12-21; [ARCHITECTURE §9.7](../../ARCHITECTURE.md#97-the-hubs-own-tls)). There is no setting for plain HTTP.
- **Agreed by the owner on 2026-12-21,** with everything below.
- **Scope:** the self-signed certificate only. Imported certificates, switching and the redirect from HTTP come with `m2/hub-tls-config`, because a redirect needs a hostname to send people to.
- **A key of its own,** ECDSA P-256: browsers don't accept Ed25519 certificates. It is not the hub identity that agents pin, so replacing it never touches an agent. The private key is in the vault, with its algorithm recorded, like the other keys.
- **The certificate is valid for 2 years, and the hub replaces it by itself** (decided by the owner, 2026-12-21), 30 days before it runs out and without a restart. Apple's systems reject a server certificate valid for more than 825 days, even one the user trusts. The cost: the fingerprint changes about every two years, and the browser's warning has to be accepted again.
- **`elohim-hub tls reset` makes a new key and certificate,** used from the hub's next start. For now it is for a key that may have leaked; with `m2/hub-tls-config` it is also the way back from a certificate that was set up wrong.
- **The default address becomes `127.0.0.1:8443`.** It stays on loopback until the hub has sign-in. Port 443 comes with the hub's image in `m2/first-release`.
- **TLS 1.2 is the oldest version accepted,** with Go's defaults for the rest, which prefer TLS 1.3 and post-quantum key exchange ([ARCHITECTURE §9.6](../../ARCHITECTURE.md#96-cryptography-and-post-quantum-readiness)).
- **Tasks,** in sequence: **a** the certificate, its key and their records (ACs 1–3, 10, and making the replacement of AC 4); **b** serving with it, the daily check, the logs, development and docs (ACs 4–8, 11, 12); **c** the reset command (AC 9).

- **Settled before building task a (ACs 1–3, 10)** *(pre-build question pass, 2026-12-21)*:
  - **What means "make a new one":** the key is missing from the vault, has an algorithm the hub doesn't know, can't be decrypted under the right master key, can't be decoded or is of another type; the certificate doesn't parse, doesn't match its key, has a bad self-signature, or has run out. The vault gets one sentinel error for a stored key that can't be used, and the hub replaces only on known errors. That a key's unknown algorithm stops the hub ([m1/vault-pki](../m1/vault-pki.md) AC 11) stays true for the agent CA and the hub identity, not for this key.
  - **What still stops the hub:** a master key that doesn't fit, any database error, and a stop requested during the start, which stays a clean exit. A locked database must never cost a good certificate.
  - **One current certificate,** which the table enforces with a single row. A replacement deletes the old key and record in the transaction that stores the new ones, and it deletes the key that the table names at that moment, not the one in memory: `tls reset` runs in another process. A leaked key must not stay in the vault. The transaction begins with a write. One exception: a damaged record that names the agent CA's or the hub identity's key. That key is never deleted, since every agent depends on it, and the certificate's own key then stays in the vault, encrypted.
  - **The hub replaces only the certificate it judged** *(ruled in review)*. If the database holds another one by then, from a `tls reset`, the hub loads that one and judges it afresh. A reset always replaces whatever is there.
  - **A record that names the agent CA's or the hub identity's key** *(ruled in review)* counts as unusable, whatever algorithm it gives. The only algorithm accepted for this certificate is `ecdsa-p256`.
  - **At a start with 30 days or less left** (30 days exactly included) the hub replaces the certificate too, before it serves, with the same function as the daily check. Otherwise a hub that restarts every day would never get there.
  - **Not yet valid:** the certificate is kept and used, with a warning that gives its start date and the hub's time. The usual cause is a clock that is behind.
  - **If a replacement fails at the start:** a certificate that still matches its key and only has a date problem goes on being used, with an error in the log. Without any usable certificate the hub stops. A refused audit entry counts as a failed replacement, and nothing is stored.
  - **The host name** is added as the system reports it. If it's missing or can't stand in a certificate, the certificate is for `localhost` only, with a warning. No IP addresses. A host name that changes later doesn't replace the certificate: in a container it can change with every update.
  - **The fingerprint** is the SHA-256 of the DER certificate in uppercase hex with colons, from one method that the log, the audit entry and the reset all use.
  - **Validity** starts 5 minutes before the creation and ends exactly 730 × 24 hours after that start. Not a CA, basic constraints present; digital signature as the only key usage, server authentication as the only extended one.
  - **Audit:** `tls_certificate.created` when there was none, `tls_certificate.replaced` for ACs 3 and 4, `tls_certificate.reset` for the command; actor `system`; the target is the key's ID. The details hold the algorithm, the fingerprint and the expiry, and for the last two a fixed reason and the previous fingerprint, if it could be read. A failure is only logged.
  - **Names:** algorithm `ecdsa-p256`, and the curve is checked, not just the key's type. "TLS certificate" in code, table and audit, since "hub certificate" already means the one that agents see.
  - **Task a makes the certificate at the hub's start,** beside the CA and the identity, though the hub serves with it only from task b on.

- **Settled before building tasks b and c (ACs 4–9, 11)** *(pre-build question pass, 2026-12-21)*:
  - **The check of `Host` stays exactly as it is.** On loopback, the machine's host name is refused as in M1; reaching the hub by host name is for one that listens on a network address.
  - **The daily check** runs at every start, before serving, and then every 24 hours. It looks at the certificate in use. When that one is due, the hub first looks at the stored one: if it's another, usable one with more than 30 days left, from a `tls reset` without a restart, the hub switches to it. Otherwise it makes a new one. So a fingerprint that the command printed is never skipped. Looking and replacing are one transaction, which begins with a write.
  - **Resumed TLS sessions don't get the certificate again,** so a browser may see a new one up to 7 days later. That's fine; after a reset the restart ends them.
  - **The address to open** is a new field, `url`, in the log line of the start; the field `address` stays as it is. On every interface it's `https://<host name>:<port>`, and the message says that the machine's IP addresses work too. Port 443 is left out. Without a host name it's `https://localhost:<port>`; a host name that can't stand in the certificate is used all the same, since the browser warns about a self-signed certificate either way *(ruled in review)*. The line comes once the port is open.
  - **An HTTP request to the HTTPS port** gets Go's own answer (400, "Client sent an HTTP request to an HTTPS server."). What M1 promises for each request (headers, problem details, a log line) starts after the TLS handshake.
  - **Timeouts over HTTP/2** are those of Go's server, without settings of our own. The 10 s for the header cover the TLS handshake and HTTP/1.1; a silent HTTP/2 client is dropped by the idle timeout, after 2 minutes, the same as an idle HTTP/1.1 connection *(corrected after task b measured it; this said 45 s)*. The tests for AC 8 run over both protocols and check which one was used, since a Go client with its own TLS settings quietly falls back to HTTP/1.1.
  - **Checking certificates in tests** (AC 11): the hub has no setting that turns it off. Only the tests and the dev server do, and they talk only to hubs on loopback. Playwright can't limit it to an address, but its run has no other network. At least one Go test really verifies, with the hub's certificate as the only root.
  - **The command** is `elohim-hub tls reset`, with only the settings for the data folder and the master key file, as flags or variables. An unknown command is an error and never starts the hub. Plain text on standard output, errors on standard error with a non-zero exit, no question asked. It prints the new fingerprint and: "The hub uses it from its next start. If it is running, restart it." It also says that after a leak the browsers' stored exceptions for the old certificate have to be removed: a reset doesn't revoke it, and a browser that accepted it goes on trusting it until it runs out.
  - **The reset only changes a hub that has started before.** It never creates a folder, a database or a master key, and never migrates. It refuses, and changes nothing, when one of them is missing, when the folder or the key file is open to others, when the key doesn't fit, when the databases' version isn't its own (an older one: start this version of the hub once first). A newer `audit.db` is the exception and is accepted, as the hub itself does, so that a hub that went back a version can still be reset *(ruled after building)*. It also refuses when a database stays locked. A mistyped folder must not look like a success. A stored certificate that can't be read doesn't stop it.
  - **The `curl` commands in updating-agents.md** (decided by the owner, 2026-12-21): the section on updating a machine with the API goes, since the button does the same and the commands would stop working with sign-in anyway. The command that changes `releaseRedirectServers` stays until [m2/accounts-and-sessions](accounts-and-sessions.md) and uses `--insecure`, with a sentence that this is only for the hub's own machine. **Accepted risk:** another program on that machine that took over the hub's port would get the list of server names; no password is sent.
  - **To try in a container while building task c:** a reset run by root for a hub that runs as another user must leave no files that the hub can't open.

## Acceptance criteria

### Certificate

1. At a start without a certificate, the hub makes a P-256 key with `crypto/rand` and a self-signed certificate for `localhost` and the machine's host name, valid for 2 years (730 days), that can't sign others. This includes a hub from M1, which keeps its data. Later starts use the same one.
2. The private key is stored only in the vault, and is used only through `crypto.Signer`. No log line, error or audit entry holds it.
3. If the stored certificate or its record can't be used (it doesn't parse, doesn't match its key, or has run out), the hub makes a new one, logs a warning that says why, and starts. A master key that doesn't fit still stops the hub, as in [m1/vault-pki](../m1/vault-pki.md).
4. While the hub runs, it checks once a day whether its certificate has 30 days or less left. If so, it makes a new key and certificate, and new connections get them without a restart. Open connections go on. A replacement that fails is logged as an error and tried again the next day.
5. Each start and each replacement logs the certificate's SHA-256 fingerprint in the form that browsers show, and the address to open.

### Serving

6. The API, the UI and the live channel work over HTTPS, by `localhost`, by host name and by IP address. An HTTP request to the same port gets a short error and nothing else.
7. TLS 1.1 and older are refused. A client that offers `X25519MLKEM768` gets it.
8. What M1 promised still holds over HTTPS, HTTP/2 included: size limits, timeouts, the checks of `Host` and `Origin`, and the clean shutdown.

### Reset

9. `elohim-hub tls reset` replaces the key and the certificate, prints the new fingerprint and says that the hub has to be restarted. It works while the hub runs, which goes on with the old one until its restart or its next replacement. The agents' connections aren't affected.
10. Making, replacing and resetting the certificate are in the audit log, with the fingerprint.

### Development and docs

11. The Vite dev server and the browser tests work against the HTTPS hub. Checking of certificates is turned off only there, and only for loopback addresses.
12. [updating-agents.md](../../updating-agents.md) no longer has the section on updating with the API, and nothing links to it. Its one remaining API command works as written against the HTTPS hub, which a test shows by running it from the document. *(The command is superseded by [m2/accounts-and-sessions](accounts-and-sessions.md), AC 18: it's gone, since the setting is a field in Settings, and the test checks that the document has none.)*

## Out of scope

- Imported and ACME certificates, switching between them, the redirect from HTTP, and what is served when a configured certificate is bad (`m2/hub-tls-config`, `m2/hub-acme`).
- Anything in the UI about the certificate.
- The TLS between the hub and its agents, which doesn't change.
