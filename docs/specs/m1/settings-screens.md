# Spec m1/settings-screens

**Status:** Agreed · **Milestone:** M1 · **Depends on:** [m1/host-screens](host-screens.md), [m1/release-manifest](release-manifest.md), [m1/install-bundles](install-bundles.md), [m1/module-sdk](module-sdk.md) · [M1 index](README.md)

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

## To settle before building

Points from building `m1/module-sdk`, for the question passes:

- **AC 10 leaves out the self-test:** `diagnostics` also has a `self_test` capability; its section needs a panel for it.
- **Panels have no way to bind to a module's events yet;** the list of test events needs one.
- **AC 7's count of machines with `diagnostics` enabled** isn't in the API.
- **AC 2's reason for an invalid declaration** needs a value in the modules API (`stateReason`).
- **Config errors point at the config as a whole;** showing them next to their field needs a path from the SDK's schema check.
- **`TablePanel` shows an unknown host state as healthy;** fix it here.

## Acceptance criteria

### Hub

1. Zones API: `GET` and `POST /api/v1/zones`, `PATCH` and `DELETE /api/v1/zones/{id}`. Names are validated and unique (409 on a duplicate); deleting unassigns the zone's hosts in the same transaction. A machine's zone is set at registration and by `PATCH /api/v1/machines/{id}` (a zone ID or null; 400 for an unknown zone). Every change is audited.
2. `GET /api/v1/screens/{id}` serves module screens built from each enabled module's `Describe`, checked by the runtime validator from `m1/ui-shell`. A module whose declaration is invalid gets no panels, and its state in the modules API carries the reason. Panels are placed where the module declares: a card on the host Overview, a header action, or its own section on the host page. A disabled module's panels aren't served.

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
