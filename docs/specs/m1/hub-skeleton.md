# Spec m1/hub-skeleton

**Status:** Done · **Milestone:** M1 · **Depends on:** — · [M1 index](README.md)

The hub process everything else in M1 builds on: configuration, logging, the database and its migrations, the HTTP server generated from the OpenAPI contract, and the embedded UI. It ends in a hub you can start, open in a browser, and see its version through the whole contract → Go server → TypeScript client path.

## Decisions

- **Configuration is bootstrap-only, from environment variables with matching command-line flags.** No config file. It covers only what the hub needs before it can open its database. Everything else is a setting stored in the database and edited in the UI. Flags override environment variables. Later specs add their own bootstrap values the same way (e.g. the master key path in `m1/vault-pki`).
- **The listen address defaults to `127.0.0.1:8080`, plain HTTP.** M1 has no sign-in, so an unauthenticated hub isn't reachable from the network by accident. TLS and the 443 default come in M2. *(Superseded by [m2/hub-tls](../m2/hub-tls.md): HTTPS only, on `127.0.0.1:8443`.)*
- **Main database migrations are forward-only** ([ARCHITECTURE §10.1](../../ARCHITECTURE.md#101-database)): no down migrations, a snapshot before applying new migrations, and a refusal to start on a schema newer than the hub knows. This spec creates only `elohim.db`; `audit.db` arrives with the first audit entries (`m1/vault-pki`).
- **This spec ships no product tables.** Migration behavior is tested with fixture migrations. The first real tables come with the specs that need them.
- **Logging** is `log/slog`, JSON to stdout.
- **API errors use RFC 9457 problem details** (`application/problem+json`) from the start, so every later endpoint shares one error shape.
- **Generated code is committed**, and `task check` fails when it's out of date with `api/openapi.yaml`. Go server types and interface come from `oapi-codegen` (standard-library `net/http` server); TypeScript types from `openapi-typescript`, called through `openapi-fetch`.
- **Precompressed UI assets** (§12) are out of scope: a performance optimization that doesn't matter while the M1 hub is development-only.

### Exception to the security checklist

**API endpoints are unauthenticated in this spec.** Permission checks ([security.md](../../standards/security.md)) need users and roles, which arrive in M2. The localhost default is the mitigation; the M1 hub is never deployed. Every other checklist item applies. *(Superseded by [m2/accounts-and-sessions](../m2/accounts-and-sessions.md): every endpoint but setup and signing in needs a session and a permission.)*

## Acceptance criteria

### Configuration

1. The hub reads `ELOHIM_DATA_DIR`, `ELOHIM_LISTEN` (host:port) and `ELOHIM_LOG_LEVEL` (`debug`, `info`, `warn`, `error`; default `info`), with matching flags `--data-dir`, `--listen`, `--log-level`. A flag overrides its environment variable.
2. `ELOHIM_DATA_DIR` is required. The hub creates the directory if it's missing, with mode `0700`. An existing data directory that group or others can access stops the hub with an error naming the setting and the mode it needs; the hub never changes the mode of a directory it didn't create. A missing data directory setting, an invalid log level or an unparsable listen address stops the hub with a non-zero exit and an error naming the setting.
3. With no `ELOHIM_LISTEN`, the hub listens on `127.0.0.1:8080`. Listening on a non-loopback address works, but logs a warning that the M1 hub has no authentication. *(The warning is gone since [m2/accounts-and-sessions](../m2/accounts-and-sessions.md): the hub has sign-in.)*

### Logging

4. Log output is JSON lines on stdout at the configured level. Startup logs the hub version and the listen address. Each HTTP request logs one line with method, path, status and duration as structured fields (never formatted into the message). *(Changed by [m2/hub-image](../m2/hub-image.md), ACs 3 and 4: the log has the request's route, not its path.)*

### Database and migrations

5. The hub opens `<data dir>/elohim.db` with WAL mode, foreign keys on and a busy timeout, creating it if missing, and applies its embedded goose migrations at startup before serving.
6. When migrations are pending on an existing database, the hub first writes a consistent snapshot to `<data dir>/snapshots/` (`VACUUM INTO`), named with the schema version it was taken at and a UTC timestamp. It keeps the newest 3 snapshots and deletes older ones. No snapshot is taken for a new database or when nothing is pending. *(Changed by [m2/hub-image](../m2/hub-image.md): it keeps the newest one of each of the last three schema versions.)*
7. If the snapshot fails, the hub applies no migrations and exits non-zero with the error.
8. If the database's schema version is newer than the newest embedded migration, the hub exits non-zero with an error stating both versions, without changing the database.

### HTTP API

9. `GET /api/v1/version` returns `{"version": "<version>"}` using `internal/shared/version`. The endpoint is defined in `api/openapi.yaml`, served through the generated Go interface, and called from the UI through the generated TypeScript client.
10. `task check` fails if the generated Go or TypeScript code differs from what `api/openapi.yaml` generates.
11. Errors are RFC 9457 problem details: unknown `/api/` paths give 404, wrong methods 405, oversized bodies 413, and server errors 500 with a generic detail (no internal error text in the response; the error goes to the log). A panic in a handler is a server error: a 500 problem, with the panic and its stack logged.
12. Request bodies are size-limited on every route (1 MiB unless an endpoint states otherwise). The server sets read-header, read and idle timeouts. A long-lived connection that takes over the socket (the WebSocket in `m1/ui-shell`) clears its own read deadline.

### UI serving

13. The built SPA is embedded in the hub binary. `/` serves `index.html`; any path outside `/api/` that isn't an asset also serves `index.html` (so links into the app work). Hashed assets are served with a long-lived immutable cache header; `index.html` with `no-cache`.
14. Every response (API and UI) carries `Content-Security-Policy: default-src 'self'; frame-ancestors 'none'` (plus anything stricter the build allows), `X-Content-Type-Options: nosniff` and `Referrer-Policy: no-referrer`. The built UI runs under that CSP with no violations (no inline scripts or styles).
15. The UI's placeholder page shows the hub version fetched from `GET /api/v1/version`, and a visible error state if the call fails. *(Superseded by [m1/settings-screens](settings-screens.md): the placeholder is gone, and the hub's version stands in the release status under Settings → Agent distribution.)*
16. In development, the Vite dev server proxies `/api` to the local hub (`127.0.0.1:8080`).

### Shutdown and build

17. On SIGTERM or SIGINT the hub stops accepting connections, lets in-flight requests finish for up to 10 s, closes the database (WAL checkpointed, no `-wal` file left behind) and exits 0. A signal during startup (opening the database, the snapshot, migrations) also exits 0, unless startup had already failed for another reason; a cancelled snapshot leaves no partial file.
18. `task check` passes from a fresh clone (no prebuilt `web/dist`).

### Added in review

The loopback default is the mitigation for the unauthenticated API (Exception above), but a browser can still reach a loopback hub. Found in the first review round, 2026-12-17.

19. When bound to a loopback address, the hub refuses with a 403 problem any request whose `Host` names something other than `localhost`, `127.0.0.1`, `::1` or the bound address, on any port (DNS rebinding). Cross-origin state-changing API requests are refused with a 403 problem (Go's `http.CrossOriginProtection`).

## Out of scope

- The agent and CLI binaries (they stay as scaffolds).
- Authentication, TLS, the vault and any product tables.
- Precompressed assets, a health-check endpoint, container image and deployment files.
