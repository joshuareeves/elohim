# Spec m2/hub-tls

**Status:** In build · **Milestone:** M2 · **Depends on:** M1 · [M2 index](README.md)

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
  - **One current certificate,** which the table enforces with a single row. A replacement deletes the old key and record in the transaction that stores the new ones, and it deletes the key that the table names at that moment, not the one in memory: `tls reset` runs in another process. A leaked key must not stay in the vault. The transaction begins with a write.
  - **At a start with 30 days or less left** (30 days exactly included) the hub replaces the certificate too, before it serves, with the same function as the daily check. Otherwise a hub that restarts every day would never get there.
  - **Not yet valid:** the certificate is kept and used, with a warning that gives its start date and the hub's time. The usual cause is a clock that is behind.
  - **If a replacement fails at the start:** a certificate that still matches its key and only has a date problem goes on being used, with an error in the log. Without any usable certificate the hub stops. A refused audit entry counts as a failed replacement, and nothing is stored.
  - **The host name** is added as the system reports it. If it's missing or can't stand in a certificate, the certificate is for `localhost` only, with a warning. No IP addresses. A host name that changes later doesn't replace the certificate: in a container it can change with every update.
  - **The fingerprint** is the SHA-256 of the DER certificate in uppercase hex with colons, from one method that the log, the audit entry and the reset all use.
  - **Validity** starts 5 minutes before the creation and ends exactly 730 × 24 hours after that start. Not a CA, basic constraints present; digital signature as the only key usage, server authentication as the only extended one.
  - **Audit:** `tls_certificate.created` when there was none, `tls_certificate.replaced` for ACs 3 and 4, `tls_certificate.reset` for the command; actor `system`; the target is the key's ID. The details hold the algorithm, the fingerprint and the expiry, and for the last two a fixed reason and the previous fingerprint, if it could be read. A failure is only logged.
  - **Names:** algorithm `ecdsa-p256`, and the curve is checked, not just the key's type. "TLS certificate" in code, table and audit, since "hub certificate" already means the one that agents see.
  - **Task a makes the certificate at the hub's start,** beside the CA and the identity, though the hub serves with it only from task b on.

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

9. `elohim-hub tls reset` replaces the key and the certificate, prints the new fingerprint and says that the hub has to be restarted. It works while the hub runs, which goes on with the old one until then. The agents' connections aren't affected.
10. Making, replacing and resetting the certificate are in the audit log, with the fingerprint.

### Development and docs

11. The Vite dev server and the browser tests work against the HTTPS hub. Checking of certificates is turned off only there, and only for loopback addresses.
12. The API examples in [updating-agents.md](../../updating-agents.md) work as written.

## Out of scope

- Imported and ACME certificates, switching between them, the redirect from HTTP, and what is served when a configured certificate is bad (`m2/hub-tls-config`, `m2/hub-acme`).
- Anything in the UI about the certificate.
- The TLS between the hub and its agents, which doesn't change.
