# Spec m1/module-sdk

**Status:** In build · **Milestone:** M1 · **Depends on:** [m1/agent-enrollment](agent-enrollment.md) · [M1 index](README.md)

The module contract every agent module implements, first- or third-party: the `Module` interface in the public `sdk/`, the agent enforcing the set of modules the hub enables, the go-plugin gRPC adapter that runs a module out of process, protocol version negotiation, and the conformance suite that runs every module both ways.

## Decisions

- **One generic, transport-neutral `Module` interface** ([ARCHITECTURE §8](../../ARCHITECTURE.md#module-contract-first-party-modules-get-no-special-treatment)): `Describe` (identity, version, config schema, capabilities with input and output schemas, UI panels), `Detect` (available on this host?), `Configure`, `Collect` (metrics), `Execute` (a named capability with a schema-validated payload), and an event stream. No module-specific methods, so one gRPC adapter carries every module.
- **First-party modules use only the public SDK:** they live in `extensions/agent/` and never import `internal/`; `sdk/` imports nothing from `internal/` or `extensions/`. Enforced by `depguard` in `task check` (§15).
- **The conformance suite runs every module twice:** in process, and out of process through the gRPC adapter, so the out-of-process path is exercised from v1.
- **The contract has its own protocol version,** negotiated at plugin start, separate from the agent protocol version in `m1/agent-update`. Compatibility is per protocol version, not per build.
- **Available vs enabled** ([ARCHITECTURE §7](../../ARCHITECTURE.md#modules)): the agent detects and reports what its host could support; the hub decides what's enabled and sends that set with each module's config. A fresh agent runs only the core collector.
- **The agent enforces the enabled set:** a disabled module starts no goroutines, parses no input and rejects its commands. The hub also refuses to dispatch to a disabled module. Not a defence against a compromised hub.
- **What proves the contract in M1:** two modules, until real ones arrive (Docker in M4, then each joins the suite):
  - **`diagnostics`, shipped in release agents** for diagnosing in the field: echo, round-trip timing, "run me out of process" (the agent launches itself in plugin mode, so no extra binary), a heartbeat series and test events. It answers whether this host can launch an out-of-process module at all (Defender, `noexec` temp folders), whether calls and events make the round trip, and whether module metrics reach the store. **Offered only in developer mode**, a hub setting (API and audited in M1; the advanced section of Settings later). In developer mode it's offered on every machine and enabled per machine like any module, with no special path.
  - **A fault-injection module, test-only** (behind a build tag release builds never set): panic, hang past a deadline, oversized or malformed output, event floods. It proves the agent contains a misbehaving module. Shipping it would only offer a way to break an agent on purpose.
  - Both live with the conformance suite in `sdk/`, so third-party authors get a worked example too.
- **The whole module path is built in M1, each part minimal,** so diagnostics can exercise it on real hosts before Docker arrives:
  - **Enablement:** per machine and module, enabled plus config, validated against the module's config schema on the hub, stored and audited; sent to the agent on every connection and on change. The API lists what each agent detected as available and what's enabled.
  - **Capabilities:** executed through the API with a payload validated against the capability's schema on the hub and again on the agent, with a timeout; the result is returned and the call audited. Unauthenticated like all M1 endpoints; in M1 it reaches only diagnostics, in developer mode.
  - **Events:** forwarded over the agent connection; the hub keeps the latest 100 per machine in memory and serves them through the API. Storing them and alerting on them come in M3.
  - **Metrics:** `Collect` samples join the agent's metrics stream and the store (`m1/metrics-collection`, `m1/metrics-store`).
- **Module metrics are namespaced by the agent:** each sample carries a namespace field, stamped from whichever produced it: `core` for the core collector, the module ID for a module. A module never sets it, so it can't fake core series (which alert rules will rely on) or another module's. Written `namespace.name`, e.g. `diagnostics.round_trip_seconds`, `core.disk_used_bytes`. `core` is reserved as a module ID.
  - **Why a field, not a prefix in the name:** authority comes from the caller, not from string matching. A Prometheus-style export later maps the dot to an underscore.
  - **The 500-series limit counts core first;** modules share the rest in module ID order. A module's series past it are dropped, logged once and reported as an event. Docker in M4 at ~4 series per container leaves room for about 100 containers; M4 raises the shared constant if a host needs more.
- **Config and capability payloads are described with JSON Schema (draft 2020-12), a restricted subset:** the hub uses one description both to validate a payload before dispatch and to render the form panel, and it's language-neutral for third-party modules that aren't written in Go.
  - **Schemas come from agents, so they're untrusted:** no remote `$ref` (local references only), caps on schema size and depth; patterns run on Go's linear-time `regexp`.
  - **Library:** `santhosh-tekuri/jsonschema` (pure Go, passes the official test suite, remote loading off). The agent validates again with it before calling the module.
- **The agent keeps the enabled set and module config in memory only.** After a restart only the core runs until the hub connects (within a minute) and sends the set again. The hub stays the only source of truth, the agent fails closed, and module config, which will hold credentials (e.g. a TrueNAS API key), is never written to the host, as §7 requires. The cost: after a reboot while the hub is down, modules don't run until it's back. Persisting it is a later change if a real need shows up, together with how to protect secrets at rest.
- **Modules declare UI panels from the core-owned catalog** and ship no UI code; the catalog itself is `m1/ui-shell`'s.
- **Tasks** *(2026-12-20)*, in this order except where noted:
  - a = the contract in `sdk/`: the `Module` interface and its types, and the checks the agent and the hub share: a `Describe` answer (IDs, names, restricted schemas) and a payload against its schema (ACs 1, 6);
  - b = the module protocol in `api/proto` and the go-plugin adapter both ways, version negotiation, `elohim-agent module <id>` (ACs 2, 3), after a;
  - c = the agent's module host, in process: deadlines, panics, hangs, output limits, the event rate limit, the enabled set in memory, `Collect` on the core's schedule with namespaces and the series limit's event; the fault-injection module behind its build tag (ACs 5, 9 and 12 on the agent), after a, beside b;
  - d = out of process in the host (kill, restart with backoff), the conformance suite, `diagnostics`, and the check that a release agent has no fault injection (ACs 4, 5, 14), after b and c;
  - e = the hub–agent protocol for modules: availability after connecting and every 5 minutes, the enabled set and config on every connection and change, capability calls, events forwarded (ACs 7, 8, 10 and 11 between hub and agent), after c;
  - f = the hub's API: developer mode, enablement stored and audited, the modules list, running a capability, the latest 100 events (ACs 8, 9, 10, 11 and 13 on the hub), after e.
- **Settled before building task a (ACs 1, 6)** *(pre-build question pass, 2026-12-20)*:
  - **The interface:** every method takes `ctx` first. `Describe(ctx) (Description, error)`; `Detect(ctx) (Availability, error)`, with `Available` and a short `Reason`; `Configure(ctx, config json.RawMessage) error`; `Collect(ctx) ([]Sample, error)`; `Execute(ctx, capability string, input json.RawMessage) (json.RawMessage, error)`; and `Events(ctx, emit func(Event)) error`, which blocks. The host calls `Events` after a successful `Configure` and cancels its `ctx` on disable or reconfigure: all of a module's background work lives inside it, which gives a stop signal without a seventh method. Payloads are raw JSON, since the schema is the contract. Errors are plain errors.
  - **A `Sample`** is a name, labels and a value: no namespace and no timestamp, which the agent stamps, so a module can neither fake core series nor backdate. The agent checks the protocol's limits on samples with the check it already has (task c).
  - **An `Event`** is a name and a one-line summary; the agent stamps the module and the time (`api/live.schema.json` `ModuleEventData`). No payload in M1; one can be added compatibly. **Events the agent itself raises about a module** (series past the limit, AC 12) come from module `core`, with the module named in the summary, so no event name has to be reserved in a module's own names.
  - **`Description`:** ID, a display title (at most 64 bytes, for the Modules list, which can't rely on a declaration that may be invalid), version (1–64 bytes of printable ASCII, not necessarily semver), config schema, capabilities (name, input and output schemas, read-only), event names, and panels. At most 64 capabilities and 64 event names, each unique. Every schema is required (`{"type":"object"}` for nothing); config and input schemas have `type: object` at the root. A whole `Describe` answer is at most 256 KiB.
  - **Panels are opaque JSON** in the SDK: well-formed, without repeated names, at most 64 KiB. The hub's screen validator owns their format (`m1/settings-screens` AC 2), so the module protocol doesn't change when that spec settles placement.
  - **Patterns:** the SDK owns the ID and name patterns as constants and one check, with the length tested before the pattern. A hub test asserts that `screen.schema.json`'s `ModuleID` and `Name` match them.
  - **Layout:** the interface and types in `sdk`, with no third-party imports; the checks in `sdk/schema` (compile a restricted schema, validate a payload, check a `Description`), so a module imports no schema library. The duplicate-name check and the strict parse move from `internal/shared/uniquenames` (and what `internal/hub/strictjson` needs of it) into `sdk/`, so there is one copy of that parser; its callers import it from there.
  - **Payload check:** compile once, validate many (`Compile(schema) (*Schema, error)`, `(*Schema).Validate(payload) error`, safe for concurrent use). The caller gives the maximum payload size; the depth rule for schemas applies to payloads too. Rejection text is bounded at 4 KiB.
  - **The schema subset is an allowlist, with no references at all** *(changes "local references only")*: local `$ref`s let a 64 KiB schema cost about 2³² evaluations per payload, which no size or depth cap stops, and no M1 module needs them. Allowed: `type`, `properties`, `required`, `additionalProperties`, `items`, `enum`, `const`, the numeric, string and array bounds, `pattern`, `title`, `description`, `default`. Any other keyword is refused, not ignored, `$ref` included. `$schema` is absent or exactly the 2020-12 URI. Adding keywords later is compatible; removing them isn't. The subset is for validation: nested objects and arrays are allowed, and whether a form can render a schema is the screen validator's concern.
  - **Limits measured:** 64 KiB is the raw length of each schema as received, checked before parsing (65,536 passes, 65,537 fails). Depth is JSON nesting, objects and arrays both, the root as level 1; level 33 is rejected (one level of object property costs two).
  - **Loading and patterns:** the compiler gets a loader that refuses every URL, tested with `file://`, `https://` and a relative reference. A test shows patterns run on Go's `regexp`, and a pattern it rejects (a backreference) fails the `Describe` check. `format` stays an annotation.
  - **The `depguard` clause of AC 1** gets a test in `task check`: a fixture with each forbidden import must fail the lint, as `semgrep-test` does for Semgrep rules.
  - **`diagnostics` lives in `extensions/agent/diagnostics`** *(changes "both live with the conformance suite in `sdk/`")*: it ships in release agents, so it's first-party, and `depguard` then proves it uses only the SDK; it's a worked example from there too. The fault-injection module lives beside the conformance suite in `sdk/` (tasks c and d).

## Acceptance criteria

### Contract and adapter

1. `sdk/` defines the `Module` interface (`Describe`, `Detect`, `Configure`, `Collect`, `Execute`, events) and its types. `Describe` returns the module ID (`[a-z][a-z0-9_]*`, at most 32 bytes, never `core`), version, config schema, capabilities (name, input and output schemas, and whether it's read-only: a read-only capability changes nothing, so a screen may run it on load; added in review of m1/ui-shell, 2026-12-17), the names of the events it emits (`[a-z][a-z0-9_]{0,63}`, also the pattern for capability names; added in review of m1/ui-shell, 2026-12-17, so the panel validator can scope event bindings) and panel declarations. `depguard` in `task check` fails if `sdk/` imports `internal/` or `extensions/`, or `extensions/` imports `internal/`.
2. The module protocol is in `api/proto` (package `elohim.module.v1`). Its generated code is committed, and `task check` fails on a stale generation or a breaking change compared with `main` (the checker from `m1/agent-update` AC 2).
3. The agent runs a module out of process through `hashicorp/go-plugin` over gRPC on a local socket, with go-plugin's handshake and protocol version negotiation. A module that speaks no version the agent supports is refused with an error naming both versions. `elohim-agent module <id>` runs a built-in module in plugin mode.
4. A conformance suite in `sdk/conformance/` runs a module in process and out of process and checks every method's behavior. `task check` runs it for both M1 modules.

### Containment

5. Every call has a deadline. A module that hangs, panics or crashes is marked **failed**: an in-process panic is recovered, a hung in-process call is abandoned and the module isn't called again until it's reconfigured, and an out-of-process module is killed and restarted with backoff. Outputs over their size limits or not matching their schemas are rejected. Events are rate-limited per module, with the excess dropped and counted. The fault-injection module exercises each case in both modes, and the agent keeps running with core metrics uninterrupted.
6. Schemas from `Describe` are restricted: a remote `$ref` is refused, and schemas over 64 KiB or nested deeper than 32 levels are rejected. Tested with hostile schemas.

### Enablement

7. The agent reports each module's availability (`Detect`) after connecting and every 5 minutes.
8. `GET /api/v1/machines/{id}/modules` lists each module's availability, whether it's enabled, its config and its state. `PUT /api/v1/machines/{id}/modules/{module}` sets enabled and config. Config is validated against the module's schema (400 if invalid, 409 if the module isn't available), stored and audited, and sent to the agent on every connection and on change.
9. The agent holds the enabled set and config in memory only: after a restart only the core runs until the hub sends them. A disabled module is called for nothing but `Describe` and `Detect`, starts no goroutines and has its commands refused, checked with the fault-injection module's call counters. The hub refuses (409) to dispatch to a disabled module.

### Capabilities, events and metrics

10. `POST /api/v1/machines/{id}/modules/{module}/capabilities/{name}` runs a capability. The payload is validated against its input schema on the hub (400) and again on the agent, the call has a deadline, and the result is validated against its output schema. Each call is audited with machine, module, capability and outcome (not the payload).
11. Module events are forwarded over the agent connection. The hub keeps the latest 100 per machine in memory, served by `GET /api/v1/machines/{id}/events`.
12. `Collect` runs on the core collector's 15-second schedule. Its samples get the module's ID as their namespace from the agent and join the metrics stream, with core series counted first against the series limit (`m1/metrics-collection` AC 9). A module that emits past the limit gets an event saying so.

### Diagnostics and developer mode

13. Developer mode is a hub setting, off by default, set through the API and audited. Only while it's on is `diagnostics` offered as available. Turning it off disables `diagnostics` on every machine.
14. `diagnostics` provides echo, round-trip timing, an out-of-process self-test (the agent starts itself in plugin mode and reports success or the reason it failed), a heartbeat series and a test event. The fault-injection module is built only with a test build tag; `task check` fails if a release agent build contains it.

## Out of scope

- Installing, distributing and signing third-party modules (later).
- Rendering panels (`m1/ui-shell`), storing events and alerting on them (M3).
- Real modules (Docker in M4 onwards), and delivering secrets to modules.
- Persisting the enabled set on the agent.
