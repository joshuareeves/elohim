# Spec m1/settings-screens

**Status:** In build · **Milestone:** M1 · **Depends on:** [m1/host-screens](host-screens.md), [m1/release-manifest](release-manifest.md), [m1/install-bundles](install-bundles.md), [m1/module-sdk](module-sdk.md) · [M1 index](README.md)

The M1 settings and the modules UI: Settings → Fleet and Advanced, and the Modules section of a host's Settings, where modules are enabled and configured and capabilities run, including `diagnostics` in developer mode.

## Decisions

- **Its own small spec** (about 7 ACs estimated; 11 once drafted), split from [m1/host-screens](host-screens.md) to keep that one about 11. The user brought the modules UI into M1: diagnostics in the UI is likely to help a lot in practice, beyond what it looks like on paper.
- **Settings:** **Fleet:** the distribution point (release files URL and agent image repository), the hub address agents see, zones (a list with an exposed flag), the release status. **Advanced:** developer mode.
  - Bundles can't be generated without the distribution point and hub address; zones are small and give DMZ hosts their exposed chip from the start.
- **The Modules section of a host's Settings:** each module's availability, an enable switch and its config form, rendered from the module's schema by the catalog's form panel and state. In developer mode that's where `diagnostics` is enabled.
- **Module screens from `Describe` are served through the same declarations endpoint** (`m1/ui-shell`), passing its runtime validator.
- **Capabilities run only through panels the module declares,** no generic capability runner. A module's `Describe` places its panels (a card on the host Overview, a header action, or its own section) and binds them to its own capabilities, metrics and events.
  - **`diagnostics` declares a Diagnostics section** on the host page, shown while it's enabled: echo and round-trip forms with their results, a chart of its heartbeat series, and a list of its test events.
  - **Why:** it takes a module's declarations through the whole path (`Describe` → validation → hub → renderer) in M1, with a module we control, before Docker depends on it in M4. A generic runner would leave that path untested.
- **Zones, whole:** the zones list (name, exposed flag), the zone field on Add host and host Settings, and the zone chip on host tiles and the host page header ([m1/host-screens](host-screens.md) has none).
- **Zones** (this spec owns their API): a name, unique, with the display-name rules, plus the exposed flag; zones by subnet are Later. A host's zone is optional, and no zone shows no chip. Hosts refer to a zone by ID, so renaming updates every chip. **Deleting a zone with hosts in it confirms first** ("3 hosts will have no zone"), then unassigns them: a zone is display-only and never a trust level (ARCHITECTURE §5), so refusing until each host is moved by hand would only be tedious.
- **Every form is the catalog form panel** ([m1/ui-shell](ui-shell.md)), so Settings, Add host and module config share one schema-driven renderer.
- **Settled before building, from the module SDK build** *(2026-12-21)*:
  - **The Diagnostics section also has the self-test and a way to send a test event:** without the second, its list of test events would stay empty. Both are forms, like echo and round trip; the self-test's has no fields, only its button, and shows whether it succeeded, the stage and the reason. So a form without fields becomes declarable.
  - **Panels bind to a module's events** through a data source of their own, beside API operations, capabilities and metrics: the module, optionally one of its events, and the machine from the route. For a module it's scoped like the others: its own ID, and only events it declares. The table panel gets the layout for records over time that [m1/ui-shell](ui-shell.md) left for later: newest first, without the health strip and the State column.
  - **How many machines have `diagnostics` enabled** comes from the hub, in one read that also counts machines that are down: `GET /api/v1/modules/{module}` with `enabledMachineCount`. It counts the stored setting, which is what turning developer mode off changes.
  - **An invalid declaration doesn't stop its module:** it runs, and keeps its `state`. The `stateReason` is `declarationInvalid`, only while the module is enabled and unless a failure has a reason of its own. A new field beside it, `declarationProblem`, has the validator's text, bounded as the validator does it, for the module's author. It quotes the module, so it's shown as text only and never logged or audited.
  - **Config errors name their field:** the SDK's schema check returns each fault with the JSON pointer of the value at fault, and the hub's 400 has one entry for each, under `/config` (`/config/note`). A missing required value points at the value that is missing. The number of faults and the size of their text stay bounded as they are.
  - **`TablePanel` shows a state it doesn't know as informational,** grey, with the word "Unknown". Healthy is only for items that have no state.
- **Where a module's panels go** *(2026-12-21)*:
  - **Modules are per machine, so their panels are too:** `GET /api/v1/screens/host` takes the machine, and answers with the core's host screen and the panels of that machine's enabled modules in their places. The hub puts them together, so the page still renders one declaration, whoever wrote its parts.
  - **A module declares its three placements by name,** in one document: cards for the host Overview, header actions, and one section of its own. Its section and panel IDs are unique within the module, and the hub prefixes them with the module's ID.
  - **Cards on the Overview come after the core's,** by module ID. Its range picker counts for them too.
  - **The module's section says which of the core's groups it stands in;** the core defines the groups (style guide §3), so any other name is refused. Diagnostics stands in Host, beside Settings and Modules.
  - **A header action stands beside Update agent.** Until now an object's page had no place for one.
  - **A machine that isn't connected** keeps the panels of the hub's last report, like the modules list: a chart still has its history, and running something says that the machine isn't up. After a restart of the hub they're gone until the agent has reported again.
- **Not in Settings:** `releaseRedirectServers` stays a setting of the API only. Its default fits GitHub, and AC 3 doesn't list it.
- **Tasks** *(2026-12-21)*, in this order except where noted:
  - a = zones on the hub: their API, a machine's zone, audit (AC 1);
  - b = the modules API's additions: config errors at their field, the count of machines, `declarationInvalid` (what ACs 2, 7 and 8 need from the hub), after a;
  - c = module panels on the hub: the declaration's placements and the events data source, the validator, the host screen put together per machine, and the declaration of `diagnostics` (AC 2, and AC 10's declaration), after b;
  - d = Settings: its sections, Agent distribution, the release status, Developer mode (ACs 3, 4, 7), after b;
  - e = zones in the UI: the list, a zone's page, the field, the chip, the column and the filter (ACs 5, 6), after a and d;
  - f = module panels in the UI: running capabilities, the three placements, the events table, the Diagnostics section (ACs 9, 10), after c;
  - g = Host → Modules (AC 8), after b and f;
  - h = the end-to-end tests and screenshot baselines (AC 11).
- **Settled before building task a (AC 1)** *(pre-build question pass, 2026-12-21)*:
  - **A zone's name is unique without regard to case,** so there can't be a "DMZ" and a "dmz" that look alike in the filter. It's stored as typed, beside a lower-cased key made in Go, which is what's unique. Changing only the case of a zone's own name is a change and no conflict. Known limit: two Unicode spellings of the same letters count as different.
  - **The shapes:** a zone has `id`, `name`, `exposed` and `machineCount`, in every answer that returns one. `name` is required on create; `exposed` is optional and off without it. `null` is refused for both. `POST` answers 201 and `PATCH` 200, each with the zone; `DELETE` answers 204, and 404 for a zone that's gone already. A duplicate name is a plain 409. The list is ordered by name, without regard to case. `GET /api/v1/zones/{id}` was missing from AC 1: a zone's page reads and saves through it like a host's.
  - **A machine's entry has `zoneId`** and beside it `zone` with the `name` and `exposed` that a chip needs, both from the same read, both absent without a zone. Registration and `PATCH` take `zoneId`; absent and `null` both mean no zone at registration.
  - **An unknown zone** is a 400 at `/zoneId`, "No zone has this ID.", also for a malformed ID. It's checked in the transaction, once that has the write lock and before a conflict of the address, so a zone deleted at the same moment never gives a 500. It may come alone, after the other fields are right; a value of the wrong type is named with the others.
  - **Deleting goes through whatever the number of hosts is by then.** Nothing but a label is lost, and the audit log says who had it.
  - **Audit:** `zone.created`, `zone.changed` (old and new of each changed field) and `zone.deleted`. Deleting also writes `machine.changed` for each host that loses its zone. In a machine's entry a zone is its ID and name at the time, or null. Renaming a zone writes nothing for its hosts. A change that changes nothing has no entry.
  - **Live:** a machine's zone ID, name and exposed flag join what the hub compares every 2 seconds, so assigning, renaming, marking as exposed and deleting reach every open page through the topics that are there. No topic for zones: their list refetches after its own changes and every 15 seconds, and follows `fleet` for its counts.
  - **Zones are a package of their own,** which uses the name check of `machines`.
- **Settled before building task b (what ACs 2, 7 and 8 need from the hub)** *(pre-build question pass, 2026-12-21)*:
  - **The line between b and c:** b runs the screen validator as it is on every reported module's panels, keeps the result and serves `declarationInvalid` and `declarationProblem`; c changes the format that it checks, and serves the panels. A module without panels has no problem.
  - **A fault's message is a sentence of ours,** one for each keyword a module's schema may use, in the tone of the hub's others: "Required.", "Unknown field.", "Must be at most 64 characters.", "Must be a whole number." It may quote the schema's limit, never the value, which may be a secret one day. For a `pattern` it's "Isn't in the form that this field needs.", without the regular expression: what form that is belongs in the field's `description`, which the form shows as a hint.
  - **Capability inputs get the same entries** in their 400, with the pointer into the input (`/message`), so that a form for a capability shows them at its fields too.
  - **The SDK's check keeps its signature** and returns a typed error with the faults, never none; its text stays as it is for the agent and the conformance suite. A rejection of the whole payload is one fault with the empty pointer, which the hub shows at `/config`.
  - **Counting faults:** a list of missing or unknown names is split into one fault for each name, at that name, and then at most 8 are kept, ordered by pointer and then text. The work is bounded before the splitting too: thousands of names must not cost more than 8. Pointers are escaped as RFC 6901 says; pointer and text are at most 256 bytes each. A pointer that's too long becomes that of the nearest parent that fits.
  - **The same pointers under `/config` when the stored config is what doesn't fit,** as when a module is enabled without sending one: the form shows the stored values at those fields.
  - **The declaration is checked once for each answer of the agent,** where the rest of a module's description is, and not on each read of the list. The screen validator describes at most 8 faults, as the SDK's check does, before its text is cut.
  - **`declarationProblem` is there exactly when `stateReason` is `declarationInvalid`,** so for an enabled module that is `running` or `pending`. Panels that the SDK's own check refuses (not JSON, a repeated name, over 64 KiB) stay `describeInvalid`, and the module doesn't run.
  - **The count** (`GET /api/v1/modules/{module}`) answers 400 for an ID that no module can have, else 200, with 0 for a module nobody has enabled or that doesn't exist: the hub has no list of all modules.
- **Settled before building task c (AC 2, and AC 10's declaration)** *(pre-build question pass, 2026-12-21)*. How the panels look is a first stab; the owner reacts to it on the screens.
  - **The endpoint:** `GET /api/v1/screens/host?machine={id}`, the parameter optional. Without a machine, or with an unknown or malformed one, it's the core's screen alone, whose own message says that there is no such host. `machine` on another screen, an unknown parameter or a repeated one is a 400. A module has no screen of its own ID.
  - **A module's document** (`ModulePanels` in `api/screen.schema.json`) has `cards`, `headerActions` and `section`, at least one of them. `headerActions` holds header actions only, and the others none. `section` has a title, a `group`, its panels, and optionally the range picker. The served screen gets the header actions as a list in its `object`.
  - **IDs** get the module's ID and `--` in front (`diagnostics--echo`), which no core ID has, those in `details` too. A module's own are at most 30 characters, so the whole fits.
  - **The core's part is served byte for byte:** a form shows its fields in the order of the JSON, which decoding and encoding again would sort. A module's document is re-encoded from its one parse (m1/ui-shell), so its forms show their fields by name in M1; no form of `diagnostics` has two. An order can be declared later, compatibly.
  - **What tells an open page that the panels changed** is the machine's topic: the hub publishes on it after every stored change of a module, also when developer mode goes off or the machine is down, and when an agent's description of its modules differs from the last one. The page reads the screen again then, and after a reconnect.
  - **Hidden characters are refused** in every string of a module's document, as in its other text. In `declarationProblem` they become spaces.
  - **A module may bind only to the machine of the page,** so its route parameter is `machineId` and any other name is refused with that reason.
  - **Groups:** `system`, `workloads` or `host`, shown in that order as System, Workloads and Host. In a group the core's sections come first, then the modules' by ID.
  - **Cards** are any public panel type but a banner. A module has at most 3 cards and 2 header actions; a test shows that the most that 16 modules can declare still passes the screen schema.
  - **The result of a capability form** is declared: a list of fields, each a label, a pointer, optionally a unit, and optionally words for its values ("Succeeded" for `true`). An empty value is left out, and without the list the result shows as JSON. After every run the page itself adds how long it took and the size of the answer, from the hub's figures ("Answered in 23 ms, 16 KiB"). That line is all that round trip and the test event show; a payload of 16 KiB isn't for reading. A self-test that failed says so in words, without a status color, since it isn't the host's health.
  - **While the machine isn't up, a module's buttons are disabled** with the reason as a tooltip, like Update agent (style guide §5). The hub's 409 stays for a change in the last moment. *(Changes "running something says that the machine isn't up" above.)*
  - **A failed module's section says so at its top:** the reason in a banner, with a link to Modules, where it can be retried. It's an internal panel that the hub puts first in every module's section and that shows only while the module is failed, so the declaration doesn't change with the state.
  - **The events data source:** `{"kind": "moduleEvents", "module", "event"?, "machine"}`, whose data is the list of events. For module panels only: a core screen binds to the operation. It doesn't follow new events by itself; the panel declares its live topic, as others do. The `event` of a module's own has to be one that it declares.
  - **The records layout** of the table panel is chosen with `timePointer`: the time first, to the second, and the order of the data. State, reason and tiles are refused beside it. Diagnostics shows Time and Message, and "No test events yet." without any.
  - **The heartbeat chart shows a fixed hour, live,** without a range picker: merged points would hide the gaps and resets that it's there to show.
  - **A form's fields aren't compared with its capability's schema.** A test does it for `diagnostics`. Header actions send an empty input.
  - **Known limits:** a card bound to a read-only capability keeps its error until Retry once its host is up again, and a fifth one on a page is refused by the hub's limit of 4 calls at once (429). No M1 module has either; for M4.

## To settle before building

- **When a switch takes effect** (enabling a module, developer mode): at once, or with the Save bar like a field. Tasks d and g wait for it.

## Acceptance criteria

### Hub

1. Zones API: `GET` and `POST /api/v1/zones`, `GET`, `PATCH` and `DELETE /api/v1/zones/{id}`. Names are validated and unique (409 on a duplicate); deleting unassigns the zone's hosts in the same transaction. A machine's zone is set at registration and by `PATCH /api/v1/machines/{id}` (a zone ID or null; 400 for an unknown zone). Every change is audited.
2. `GET /api/v1/screens/{id}` serves module screens built from each enabled module's `Describe`, checked by the runtime validator from `m1/ui-shell`. `GET /api/v1/screens/host` takes the machine they're for. A module whose declaration is invalid gets no panels, and its state in the modules API carries the reason. Panels are placed where the module declares: a card on the host Overview, a header action, or its own section on the host page. A disabled module's panels aren't served.

### Settings

3. **Settings** has a section list: **Fleet → Zones** and **Agent distribution** (release files URL, agent image repository, the hub address agents see, and the release status), and **Advanced → Developer mode**. Forms are the catalog form panel, edited in place with the Save/Discard bar; errors from the API's problem details show inline next to their field.
4. The **release status** is read-only, from `GET /api/v1/release`: the current verified version, when it was fetched, and the last failure with its reason as a banner.
5. **Zones** is a list in the standard pattern, table only. A zone's page creates and edits it, shows the chip as it will look (purple when exposed), and deletes with a confirmation naming how many hosts lose it.
6. The **zone field** is on Add host and host Settings (optional); the **zone chip** is on host tiles, a Zone column in the Hosts table and the host page header; Hosts gets a zone filter.
7. **Developer mode** is a switch saying plainly what it does (it offers the `diagnostics` module on every host). Turning it off confirms first, naming how many machines have `diagnostics` enabled.

### Modules

8. **Host → Modules** on the host page lists each module the agent reports: availability, an enable switch, state (failed with its reason) and the config form rendered from the module's schema. Saving uses `PUT /api/v1/machines/{id}/modules/{module}`; a 400 shows inline.
9. A module's declared panels render in their placement and disappear when it's disabled. Tests with fixture declarations cover each placement, and show that an invalid declaration leaves the host page working with the module's state saying why.
10. **`diagnostics` declares a Diagnostics section:** echo and round-trip forms with their results, a chart of its heartbeat series, and a list of its test events (the latest 100 the hub keeps).

### End-to-end

11. Playwright, in Chromium and Firefox, against the hub with fixture agents: set the distribution settings and hub address; create an exposed zone and assign a host to it (purple chip on its tile and header); turn on developer mode, enable `diagnostics` on a host, run echo and see the result, see its heartbeat chart fill in; turn developer mode off and see the section go. Every screen passes axe-core, and screenshot baselines cover each new screen.

## Out of scope

- The Hub and Access settings groups (M2), Domains and DNS provider (M5), zones by subnet (Later).
- A generic capability runner; module panels on fleet-wide screens.
- Persisting the enabled set on agents (`m1/module-sdk` keeps it in memory).
