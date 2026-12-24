# Spec m1/ui-shell

**Status:** Done · **Milestone:** M1 · **Depends on:** [m1/hub-skeleton](hub-skeleton.md) · [M1 index](README.md)

The UI foundation every screen is built on: the app shell, design tokens and bundled fonts, the shared components the style guide defines, the catalog renderer with the panel types M1 needs, and the WebSocket live channel. It ends in a demo screen declared from panels, with live data from a fake source. The M1 screens themselves are [m1/host-screens](host-screens.md). M1 has no sign-in (M2), so the UI, like the API, is unauthenticated and served on localhost.

## Decisions

- **Split from the host screens:** together they'd be about 25–30 ACs; the shell is testable alone against a fixture screen and fake data, can start once the hub skeleton is merged, and every later module screen reuses it.
- **Embedded SPA** served by the hub, a client of the public API only, through the generated TypeScript client ([ARCHITECTURE §12](../../ARCHITECTURE.md#12-ui)). Vue 3 (`<script setup lang="ts">`), Vite, Pinia, Vue Router, TanStack Query, Tailwind, Reka UI primitives wrapped in Elohim's own components, D3 for every chart.
- **Every rule in the [UI style guide](../../design/ui-style-guide.md) applies:** colors and their reserved meanings, the list pattern, object pages, the type scale, spacing and neutrals. Fonts ship with the app.
- **Screens are declared from the panel catalog** (ARCHITECTURE §8): core screens too, using internal panel types where no module needs them yet. Only the shell (and later sign-in, first-run setup and step-up) is hand-built.
- **Live updates over WebSocket: one socket per browser tab, carrying topic subscriptions; on reconnect the UI re-subscribes and refetches over REST.** The channel only says what changed since the page loaded; anything missed while disconnected is in the REST API, so the hub keeps no replay buffer per client.
  - **M1 topics:** machine state (up/down, enrollment progress, update state), new metric samples per machine and series as they're stored, module events per machine.
  - **Messages are JSON with a JSON Schema** in `api/`, with generated TypeScript types; OpenAPI can't describe a WebSocket well.
  - **Safety from the start:** the hub checks the `Origin` header (no cross-site WebSocket hijacking once M2 adds cookies), limits subscriptions per connection and message size, and disconnects a client too slow for its bounded queue. The hub's server has a read timeout ([m1/hub-skeleton](hub-skeleton.md) AC 12), so the WebSocket handler clears the read deadline after taking over the connection.
  - **Why one per tab:** a socket belongs to the page that opened it; sharing one across tabs needs a SharedWorker (not on Chrome for Android) or leader election between tabs, to save a few idle connections. Unlike SSE on HTTP/1.1, WebSockets don't count against the browser's six connections per host. Server-sent events were the alternative, but subscriptions would need a REST call per change.
- **Screens are declarations, as data, in one format for core and modules:** sections, and in each a list of panels with their catalog type, options, data binding and **layout** (order and size). Core and module declarations pass the same schema check and the same renderer, so a gap in the catalog shows up in the core instead of being worked around in Vue code.
  - **Bindings say where data comes from, not how to fetch it:** an API operation from the OpenAPI contract (parameters from the route, e.g. the machine ID), a metrics query (`core.cpu_usage_ratio`, labels, range), or a live topic. The renderer fetches through TanStack Query and the generated client; fields are picked with JSON pointers.
  - **Module bindings are scoped** to the module's own capabilities, metrics namespace and events. Core bindings may use any API operation.
  - **Why layout is in the declaration:** it opens the way to customizing screens, the Overview first, by changing data (files or database entries) instead of code and a build. No customization in M1.
- **The hub serves every declaration as JSON:** core screens from defaults embedded in the hub binary, module screens from `Describe`. The UI fetches a screen from the API and renders it, so core and module screens take the same path, and customization later is a database override served instead of the embedded default (with reset to default for free).
  - **Checking without TypeScript authoring:** the declaration format has a JSON Schema, and the UI's TypeScript types are generated from it; `task check` validates every embedded declaration against it and confirms every binding names a real OpenAPI operation or a known metric. A typo fails the build, not the page.

- **UI correctness comes from checks on the rendered page,** since nobody reviews the Vue code closely. Four layers, all in `task check`:
  - **component tests** (Vitest) for each panel type and shared component, including empty, loading, error and problem states;
  - **end-to-end tests** (Playwright) against a real hub binary with in-process fake agents, in **Chromium and Firefox**; **WebKit** joins with the phone pass;
  - **accessibility checks** (axe-core in those runs) on every screen: contrast, labels, roles, keyboard focus;
  - **screenshot baselines** per panel type and screen, per browser, with fixture data; bundled fonts and pinned browsers keep them stable. The developer attaches the screenshots to their report. *(Amended by [m2/ci](../m2/ci.md), 2026-12-24: that wasn't enough for Debian and Ubuntu to draw the same picture, since Firefox draws letters with the system's own library. The browser tests now also have font settings of their own, in `web/e2e/fonts.conf`.)*
  - It matches how the user's team tests at work.
- **Bindings, settled in review of task 10b** *(2026-12-17)*:
  - A panel's `binding` is a data source: an API operation, a metrics query, or a **module capability** (module, capability, machine), the fourth kind, which AC 9 needs to scope module bindings to the module's own capabilities.
  - A live topic isn't a data source on its own: a panel may carry an optional live topic **beside** its binding, which updates it in place; on reconnect the binding is refetched (AC 13). So every panel has a first value and something to refetch.
  - **A module's bindings take the machine only from the route**, never a fixed value, so a module's screen can't reach another machine.
  - **One parse is authoritative:** a declaration (and a live client message) with duplicate object keys is rejected, and the hub serves the validated declaration re-encoded, never a module's raw bytes.
  - **A well-formed subscribe with a topic the hub won't serve gets a refusal,** not a disconnect, so one bad binding can't cut a tab's live updates.
  - Screen, section and panel IDs may contain `_`, so module IDs fit in them.
  - **The live channel also caps concurrent connections** (503 over the limit, so a 503 can mean "full" as well as "shutting down"; the UI's reconnect backs off either way) **and pings each client,** closing one that doesn't answer, since its read deadline is cleared. *(From the security review.)*
  - **For M2:** the cap is one pool, so a non-browser client that forges `Origin` can fill it and stop live updates for every tab (REST keeps working). Accepted for M1, which is loopback by default with no sign-in and can't tell callers apart; with sign-in the cap becomes per session (superseded by AC 19 of [m2/accounts-and-sessions](../m2/accounts-and-sessions.md), a limit on connections for each address). The Origin check takes the scheme from the connection's own TLS, so a TLS-terminating proxy in front of the hub needs the configured public origin instead.
  - **Panel options hold presentation and JSON pointers only** (task 10c): any option that names a data source, action or link gets a per-type schema and the same scope check as bindings.
- **Settled in review of task 10c** *(2026-12-17)*:
  - **A capability bound as a data source must be declared read-only** (module-sdk AC 1); the validator rejects a data panel bound to any other capability. Action capabilities are reachable only from a form or header action, on a click. Capability panels don't retry or refetch on focus; only Retry and the reconnect refetch (AC 13) run them again.
  - **The form panel in M1 is a one-shot input form** (a capability's input, a Run button). Settings forms, with the style guide's Save/Discard bar, leave prompt and a write operation, are added by `m1/host-screens` with its `PATCH` operation.
  - **Hosts in their identity colors (AC 11) are met by the chart component in M1:** no binding yields one series per host yet, so `hosts` isn't a declarable chart kind until a spec adds such a binding.
  - **"Parts of a whole" take at most three parts,** the guide's grey shades; the validator rejects more.
  - **A panel that fails to refetch keeps its data** (and a form what was typed); the error state is for a panel with nothing to show.
  - **Text a code panel shows is copied exactly,** but the panel flags hidden characters (bidi overrides, zero-width, control characters) so pasted text can't differ from what was read.
- **Settled in review of task 10d** *(2026-12-17)*:
  - **The demo's fake source is development-only and off by default:** it runs only with `ELOHIM_DEMO=1` (or `--demo`), and is served through `GET /api/v1/demo` so its panels have a real operation to bind and refetch. The source, that operation, the setting and the `demo` core screen go with the fixture pages before M2. *(Superseded by [m2/hub-image](../m2/hub-image.md), ACs 1 and 2: the demo is gone, and the fixture pages are only in a build for tests.)*
  - **The dev server's proxy forwards the live channel** (with the hub-skeleton dev proxy), rewriting `Origin` only for handshakes whose Host is a loopback name, so the dev server can't be used to get around the hub's own-origin and DNS-rebinding checks.
  - **The live client treats event data as hostile:** a panel holds at most as many series as the REST path accepts, samples dated in the future are dropped, label names are bounded in the schema, refetches from events are coalesced (one in flight, one trailing), and backoff resets only once a connection has stayed up. A socket that opens but leaves its subscribes unanswered is closed and retried. A panel refetches once its topic's subscription is acknowledged, so nothing published in between is missed (capability panels excepted, per 10c).
  - **Payloads are defined for the topics something reads:** metric samples and module events. Machine state data stays an open object until `m1/host-screens` defines it.
  - **The table panel has no records-over-time layout yet** (newest first, no health strip or State column); the demo lists items that have health, and shows module events in the code panel. Audit and alert history add that layout when they need it.
  - **Known gap, for later:** a half-open connection (after sleep or a network change) isn't detected by the client until the browser notices; browsers don't expose the hub's pings.
- **Fixture pages for tests ship in M1 builds** (e.g. `/fixtures/list`), because the end-to-end tests run against the real hub binary. The M1 hub is development-only (no sign-in); they're removed or gated out of release builds before the first deployment (M2). *(Ruled in review, 2026-12-17.)* *(Superseded by [m2/hub-image](../m2/hub-image.md), ACs 1 and 2: the demo is gone, and the fixture pages are only in a build for tests.)*
- **Panel types M1 builds** (what the M1 screens need): public: summary strip, table (table and tile layouts), stat, chart, form (from JSON Schema), banner, code (read-only, with copy), header action; internal: host tiles, Needs attention, Hot spots, grouped temperatures. *(Since replaced in [m1/host-screens](host-screens.md): the host list, and one Overview panel with the counts, Needs attention and Hot spots.)*

## Acceptance criteria

### Shell and foundation

1. The shell has the nav rail (Overview, Hosts and Settings in M1) with tooltips, expandable labels and badges, a vertical section list for pages with sections, breadcrumbs on object pages, and a not-found page for unknown routes.
2. The style guide's tokens (neutrals, status, identity and dusty palettes, type scale, spacing, corners, elevation) are the Tailwind theme. `task check` fails on a color literal anywhere in `web/src` outside the token definitions.
3. Roboto and Roboto Mono ship as woff2 files served by the hub, with `font-display: swap`, the fallback stacks and tabular numbers. End-to-end tests assert that no request leaves the hub's origin.
4. The list pattern is one component: summary strip, search, filter chips, and a toolbar with paging, the table/tile toggle (where the list allows it), Sort by (tiles only) and View. Choices are remembered per list (in the browser in M1). Default order is needs-attention-first; problem rows are tinted, say their state in words and give a one-line reason; deliberately-off rows are grey and sort last.
5. The object page pattern: a header (icon, name, state, key facts, actions), editing in place with a sticky Save/Discard bar, a prompt before leaving with unsaved changes, inline validation, banners with their fix action, confirmation dialogs, and disabled actions with the reason as a tooltip.

### Declarations and renderer

6. The declaration format (screens, sections, panels with type, options, binding and layout) has a JSON Schema in `api/`, and the UI's TypeScript types are generated from it. The hub serves declarations from `GET /api/v1/screens/{id}`, core screens from defaults embedded in the binary. (Module screens from `Describe` are wired up in `m1/settings-screens`, once `m1/module-sdk` exists.)
7. `task check` validates every embedded declaration against the schema and checks that every API binding names an OpenAPI operation and every metrics binding a known core series. The hub has a validator for module declarations that does the same at runtime and rejects an invalid one whole, with the reason, instead of rendering part of it; it's tested with fixture declarations.
8. The renderer lays out sections and panels as declared (a 12-column grid with spans), fetches through TanStack Query and the generated client, and picks fields with JSON pointers. Each panel has its own loading, empty and error states, and one failing panel doesn't break the screen.
9. A module declaration that binds to anything outside its own capabilities, metrics namespace or events is rejected, tested with fixture declarations.

### Panel types

10. The M1 panel types (Decisions) exist, each with component tests for its states and a screenshot baseline. The form panel renders a JSON Schema with inline validation; the code panel is read-only with a copy button.
11. The chart panel (D3) follows the style guide's chart rules: one series light grey, pairs mirrored around the axis, parts of a whole in grey shades, hosts in their identity colors, other categories in the dusty palette (at most five, the rest as "Other"), thresholds dashed in their status color, and direct labels at the end of each line. It draws the average line with the min/max band behind it, from the `[time, avg, min, max]` points the metrics store returns (bucket merging, confirmed by the [downsampling spike](../../research/downsampling/README.md)), and shows values on hover with tabular numbers.

### Live channel

12. `/api/v1/live` accepts a WebSocket only from the hub's own origin (another origin is refused, tested). Clients subscribe and unsubscribe to topics, with limits on subscriptions per connection and message size, and a client that can't keep up with its bounded queue is disconnected. Messages have a JSON Schema in `api/` with generated TypeScript types.
13. Panels bound to a live topic update in place. When the socket drops, a quiet indicator says so; the UI reconnects with backoff, subscribes again and refetches what's on screen. Tested by killing the socket and checking that values catch up.

### Demo and end-to-end

14. A demo screen, declared from panels and fed by a fake live source, uses every M1 panel type. Playwright runs it in Chromium and Firefox: it renders, axe-core reports no violations, and the screenshots match their per-browser baselines. *(Superseded by [m2/hub-image](../m2/hub-image.md), ACs 1 and 2: the demo is gone, and the fixture pages are only in a build for tests.)*

## Out of scope

- The M1 screens themselves ([m1/host-screens](host-screens.md), [m1/settings-screens](settings-screens.md)), and wiring real producers to the live topics.
- The command palette, phone layouts and WebKit (the phone pass), a light theme, and customizing screens.
- Sign-in and per-user preferences (M2).
