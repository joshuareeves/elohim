# M1 Foundation: specs

The M1 scope is in [ARCHITECTURE.md §16](../../ARCHITECTURE.md#16-roadmap). How specs are sized and run is in [orchestration.md](../../process/orchestration.md).

**M1 has no authentication** (that's M2), so the M1 hub is for development only and is never deployed.

| # | Spec | Contents | Depends on | Status |
|---|---|---|---|---|
| 1 | [`m1/hub-skeleton`](hub-skeleton.md) | Hub process, config, logging, SQLite (WAL, foreign keys) + goose migrations, HTTP server from `api/openapi.yaml` (oapi-codegen, generated TS client), embedded SPA with CSP, graceful shutdown | — | In build |
| 2 | [`m1/vault-pki`](vault-pki.md) | Master key file, per-secret data keys (AES-256-GCM), `SecretStore` and `Signer`, agent CA and hub identity key, algorithm recorded, `audit.db` with its first entries | 1 | Agreed |
| 3 | [`m1/agent-enrollment`](agent-enrollment.md) | `api/proto`, listen-only agent pinned to the hub key, TLS 1.3 with `X25519MLKEM768` only, pre-auth rate limiting, machine registration API, one-time token → CSR → ~30-day cert, renewal, certificate-signing log entries, hub dialer with backoff and heartbeats (up/down) | 2 | Agreed |
| 4 | [`m1/release-manifest`](release-manifest.md) | Minisign release manifest: CI signs it, the hub verifies and imports it and knows each agent artifact's SHA-256 and image digest; release key; rollback protection, import audited | 2 | Agreed |
| 5 | [`m1/agent-update`](agent-update.md) | Hub-directed update: the hub sends the signed manifest, the agent pulls from the distribution point and checks the hash; native swap and restart, container helper | 3, 4 | Agreed |
| 6 | [`m1/install-bundles`](install-bundles.md) | Add-host install bundle shown once to paste: compose with the agent image pinned by digest, shell and PowerShell install commands that fetch the agent from the distribution point and check its hash; service registration, host firewall rule (hub address only), agent state location per platform | 3, 4 | Agreed |
| 7 | [`m1/metrics-collection`](metrics-collection.md) | Core collector on Linux and Windows (incl. temperatures and thresholds), streaming over the agent connection, bounded agent buffer with backfill | 3 | Agreed |
| 8 | [`m1/metrics-store`](metrics-store.md) | Strict ingest limits, `MetricsStore` on SQLite, min/avg/max rollups, retention, downsampled queries (min/avg/max) | 3, 7 | Agreed |
| 9 | [`m1/module-sdk`](module-sdk.md) | `Module` contract, agent enforces the enabled set, go-plugin gRPC adapter, protocol version negotiation, conformance suite | 3 | Agreed |
| 10 | [`m1/ui-shell`](ui-shell.md) | UI shell, design tokens and bundled fonts, the style guide's shared components (list pattern, object page, banners, dialogs), catalog renderer and the panel types M1 needs, WebSocket live channel | 1 | Agreed |
| 11 | [`m1/host-screens`](host-screens.md) | Overview landing page, Hosts (tiles and table), host page with history and grouped temperatures, Add host flow with the bundle shown once | 6, 7, 8, 10 | Agreed |
| 12 | [`m1/settings-screens`](settings-screens.md) | Settings (distribution point, hub address, zones, release status, developer mode) and the host Modules section: enable, configure, run capabilities incl. diagnostics | 4, 6, 9, 11 | Agreed |

Spec 4 needs only 2, so it can be built alongside 3. Once 3 is merged, 5, 7 and 9 touch mostly separate areas and can be built in parallel; 8 can start alongside 7 once the sample batch message in 7 is agreed. 6 needs 3 and 4, because bundles pin the agent to hashes from the signed release manifest. 10 needs only 1, so the UI foundation can start early, but its chart panel (AC 11) draws the band the downsampling spike in 8 settles on. The spike needs nothing else, so it runs early, before the chart is built. 11 and 12 come last.

**Status values:** Not started · Drafting · Agreed · In build · Done.
