# Spec m1/host-screens

**Status:** Agreed · **Milestone:** M1 · **Depends on:** [m1/ui-shell](ui-shell.md), [m1/install-bundles](install-bundles.md), [m1/metrics-collection](metrics-collection.md), [m1/metrics-store](metrics-store.md) · [M1 index](README.md)

The M1 screens, built on [m1/ui-shell](ui-shell.md): the Overview landing page, Hosts (tiles and table), the host page with its history, and the Add host flow. It ends in the real thing: add a host, paste its bundle, watch it come up and see its history.

## Decisions

- **Screens follow [ARCHITECTURE §12](../../ARCHITECTURE.md#12-ui) and the [UI style guide](../../design/ui-style-guide.md),** limited to what M1's features can fill: no alerts (M3), Docker (M4), proxy (M5), SSH (M6), services or updates (M7).

- **M1 screens and controls:**
  - **Overview:** a hosts count card by state; **Needs attention** (every host in a red, orange or yellow state, worst first); **Hot spots** (busiest CPU, fullest disk, hottest sensor).
  - **Hosts:** tiles and table per §12; the table adds agent version and uptime, and an "update available" chip.
  - **Host page:** header with **Update agent** when an update is available, and its progress. **Overview:** CPU, memory, disk, network and grouped temperatures, with history over a range picker. **Settings:** name, chip color, zone, and **Issue new token** (shows a new bundle once).
  - **Add host:** the registration page, the platform, the bundle shown once with copy, then live "waiting for agent → enrolled → up".
  - **Why these controls:** agents are updated one machine at a time by hand, so the host page has the Update button. When a setting that bundles need is missing, Add host says which one, with a link to it.
- **Host state in M1 is connectivity only** (alerts and paused hosts arrive in M3). The user's rule: is there a two-way connection, and do metrics flow?
  - **Down (red), no two-way connection:** down; certificate rejected (the hub closes the connection); token expired (the hub stops dialing until a new token is issued).
  - **Critical (orange), connected but no metrics:** incompatible (the handshake works, the protocol doesn't); certificate expired (the agent connects only to renew).
  - **Warning (yellow), metrics flow but something's off:** clock skewed; metrics dropped; update failed (the old agent is restored and keeps reporting; if it doesn't come back, it's down).
  - **Grey, informational:** waiting for agent, updating, update available.
  - **Healthy (green):** up.
  - A host with several conditions shows the worst; its page lists them all.
- **Meter thresholds in M1 are defaults** (they become default alert rules in M3): disk per mount 80% warning, 90% critical; memory used (not cache) 90% and 95%; temperature at each sensor's own *high* and *critical*, none where the sensor reports none; CPU none (busy is normal; sustained load is an M3 rule).
  - **A meter past a threshold doesn't change the host's state** (state is connectivity plus alerts). It colors the meter with the state in words, and puts the host in Needs attention with a reason ("/var 93% full").
  - **Fixed constants in one place, not settings:** automated tests drive colors with fixture values, and editable thresholds are M3's alert rules. A throwaway settings form would duplicate them.
- **Machine-type icon: the hub's best guess, which the user can override** in the host's Settings. Icons are monochrome vendor marks where there's a vendor (style guide §6), generic line icons otherwise. The guess: a hardware model starting "Raspberry Pi" → Pi; Windows → Windows; an OS ID of TrueNAS or Unraid → NAS; anything else → Linux server. The hardware line comes from the agent report's hardware model, CPU and cores (amended in `m1/agent-enrollment` AC 15), plus total memory from metrics.
- **Host Overview charts** (a first stab; expect reshuffling, which is an edit to the screen's declaration, not code):
  - **Range picker:** 1 h, 6 h, 24 h, 7 d, 30 d, matching the store's tiers; default 1 h, remembered (in the browser in M1). Short ranges append live samples; 7 d and 30 d refresh every minute.
  - **Charts, in order:** CPU usage (detail: by state and per core); load average (1, 5, 15 min); memory used / cached / free as parts of a whole (detail: swap); disk usage per mount as meters with history; disk I/O read/write mirrored (detail: per device); network receive/transmit mirrored, interfaces summed (detail: per interface); temperatures grouped, each group's hottest (detail: each sensor with its high and critical lines).
  - **Detail on demand** expands the chart card in place. **Hovering one chart shows the same moment on all** (shared crosshair). A summary strip above shows uptime and current values.
- **Add host follows the style guide's create pattern:** one page, no wizard, which becomes the host's page once saved.
  1. **+ Add host**, on the Hosts list's filter row, opens an empty host page: display name, address (hostname or IP) and agent port (default 7475), platform (Docker, Linux, Windows), and chip color preset to the least-used one.
  2. **Save** registers the machine and lands on its page in **waiting for agent**, with a banner holding the bundle as a read-only code block with **Copy**, a one-line instruction for the platform, and when the token expires (15 minutes, `m1/agent-enrollment`).
  3. **The page updates live** as the hub dials: waiting for agent → enrolled → up. The banner goes once the agent is up.
  4. **A token that expires while the page is open** turns the banner into "Token expired" with **Issue new token**, which shows a fresh bundle in place.
  5. **The bundle is shown once:** leaving while the banner shows asks first. **Issue new token** in the host's Settings gives a fresh one.
  6. **A missing setting the bundle needs** doesn't block Save: the machine registers, and the banner names the setting with a link to it instead of a bundle.
- **Settings and the modules UI are their own spec,** [m1/settings-screens](settings-screens.md), so this one stays about 11 ACs. **Zones** live there too, whole: the zones list, the zone field on Add host and host Settings, and the zone chip on tiles and the header. This spec comes first, so it has no zones.
- **Host state is computed on the hub,** so the list, the host page and the Overview can't disagree: each machine carries its worst state and every current condition with its severity and reason.
- **Amended after agreement (2026-12-18): a chart line breaks where data is missing** (AC 9). A line drawn across an outage claims values nobody measured. The history query returns the normal distance between points (`pointIntervalMilliseconds`, [m1/metrics-store](metrics-store.md)); the line and its band break where two neighbouring points are more than 2.5 times that apart, so a single missed sample or a little jitter doesn't break them. The UI's `fetchMetrics` returns only the series so far, so this spec has to carry the distance through.
- **For this spec's question pass** (from `m1/metrics-store`, 2026-12-18):
  - **When a "latest" value stops counting as current:** the latest query returns the newest sample whatever its age, so a machine that is down, or an unplugged disk, keeps its last values for up to a day.
  - **A machine that is up but sends no metrics:** which condition it gets, and after how long. A stream that keeps failing shows up in no count.
  - **A chart whose query times out** shows its reason only after about 21 s, since a failed panel is retried once. Not retrying a 503 would halve that.
- **Later:** fleet graphs and recent events on the Overview (with alerts, M3).

## Acceptance criteria

### Hub

1. `GET /api/v1/machines` and `GET /api/v1/machines/{id}` return each machine's state (the worst of its conditions) and its conditions, each with severity (down, critical, warning, informational, healthy) and a one-line reason, following the mapping in Decisions. A table-driven test covers every condition and the worst-wins rule.
2. Registration assigns the least-used chip color (the first in default order on a tie, style guide §2). `PATCH /api/v1/machines/{id}` changes the display name, chip color (one of the eight) and icon override (Raspberry Pi, Linux server, Windows, NAS, or none for the hub's guess), validated and audited. The guessed icon follows Decisions, tested with fixture reports.
3. Meter thresholds are constants in one place, shared by the hub (for conditions and Needs attention reasons) and the UI (through the API, not copied). Disk and memory past a threshold, and a sensor past its own high or critical, add a condition with a reason (e.g. "/var 93% full") but don't change the machine's state.

### Screens

4. **Hosts** uses the list pattern in both layouts: a summary strip counting hosts by state, search by name and address, status and platform filters, needs-attention-first by default. **+ Add host** sits on the filter row.
5. A **host tile** shows the machine-type icon (a monochrome vendor mark or a line icon), name, state in words for problems, the hardware line (model, CPU, cores, memory), OS, CPU, memory and fullest-disk meters, the hottest temperature, and an "update available" chip. Problem tiles are tinted and give the reason. The **table** adds address, agent version, uptime and last seen.
6. The **Overview** has a hosts count card by state (each count links to Hosts filtered to it), **Needs attention** (every host or meter condition at warning or worse, worst first, each linking to its host), and **Hot spots** (highest CPU over the last 5 minutes, fullest disk, hottest sensor, each with its host chip). With no hosts it shows one line and **+ Add host**.
7. The **host page** header shows icon, name, state, hardware, OS, address, agent version and uptime. Each problem condition gets a banner with its fix where there is one (**Issue new token** for token expired, **Retry** for update failed). The section list has **System → Overview** and **Host → Settings**.
8. **Update agent** is a header action, enabled while an update is available and otherwise disabled with the reason as a tooltip. It confirms in a dialog (current → target version), then the header shows progress live, and a failure shows its reason with **Retry**.
9. The **host Overview** has the range picker, charts, detail on demand, shared crosshair and summary strip from Decisions, each chart bound to the metrics history query. Lines and bands break where data is missing (see Decisions), also between history and the first live sample. Short ranges append live samples; 7 d and 30 d refresh every minute.
10. **Grouped temperatures:** sensors are grouped as CPU, storage, network and board by their reported names, using one mapping table tested against fixture sensor names from Linux. Windows machines send none (`m1/metrics-collection`), so their page has no temperature chart. Each group shows its hottest sensor; expanding shows each sensor with its high and critical lines. Unknown sensors go to board.
11. **Host Settings** edits display name, chip color and icon (best guess or an override) in place with the Save/Discard bar, and has **Issue new token**, which confirms first, then shows the new bundle once in the same banner as Add host.
12. **Add host** follows the flow in Decisions, including the prompt before leaving while the bundle shows, and the banner naming a missing setting with a link to it. While waiting, the banner shows the time left on the token. At expiry it changes in place, live, to "Token expired" with **Issue new token** (no confirmation, since the old token is already dead), which shows the new bundle in the same banner and says the previous one won't work.

### End-to-end

13. Playwright, in Chromium and Firefox, against a hub with agents built from this repo running fixture collectors: add a host, copy its bundle, start the agent with it, and watch the page go waiting for agent → enrolled → up; the host's charts fill in; stopping the agent turns it red on Hosts, the Overview and its page within one heartbeat window plus the reconnect check. Every screen passes axe-core, and screenshot baselines cover a fleet fixture with one host in each state.

## Out of scope

- Zones, Settings and the modules UI ([m1/settings-screens](settings-screens.md)).
- Fleet graphs and recent events on the Overview (M3), alerts and paused hosts (M3), Services and Updates sections (M7), the terminal, Reboot and Pause actions.
- Custom host images (after M2), editable thresholds (M3 alert rules), deleting machines (M2).
