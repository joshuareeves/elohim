# Spec m1/host-screens

**Status:** In build · **Milestone:** M1 · **Depends on:** [m1/ui-shell](ui-shell.md), [m1/install-bundles](install-bundles.md), [m1/metrics-collection](metrics-collection.md), [m1/metrics-store](metrics-store.md) · [M1 index](README.md)

The M1 screens, built on [m1/ui-shell](ui-shell.md): the Overview landing page, Hosts (tiles and table), the host page with its history, and the Add host flow. It ends in the real thing: add a host, paste its bundle, watch it come up and see its history.

## Decisions

- **Screens follow [ARCHITECTURE §12](../../ARCHITECTURE.md#12-ui) and the [UI style guide](../../design/ui-style-guide.md),** limited to what M1's features can fill: no alerts (M3), Docker (M4), proxy (M5), SSH (M6), services or updates (M7).

- **M1 screens and controls:**
  - **Overview:** a hosts count card by state; **Needs attention** (every host in a red, orange or yellow state, worst first); **Hot spots** (busiest CPU, fullest disk, hottest sensor).
  - **Hosts:** tiles and table per §12; the table adds agent version and uptime, and an "update available" chip.
  - **Host page:** header with **Update agent** when an update is available, and its progress. **Overview:** CPU, memory, disk, network and grouped temperatures, with history over a range picker. **Settings:** name, address, port, chip color, and **Issue new token** (shows a new bundle once).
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
- **Machine-type icon: the hub's best guess, which the user can override** in the host's Settings. Icons are line icons, one per kind (see the rulings below). The guess: a hardware model starting "Raspberry Pi" → Pi; Windows → Windows; an OS ID of TrueNAS or Unraid → NAS; anything else → Linux server. The hardware line comes from the agent report's hardware model, CPU and cores (amended in `m1/agent-enrollment` AC 15), plus total memory from metrics.
- **Host Overview charts** (a first stab; expect reshuffling, which is an edit to the screen's declaration, not code):
  - **Range picker:** 1 h, 6 h, 24 h, 7 d, 30 d, matching the store's tiers; default 1 h, remembered (in the browser in M1). 1 h appends live samples and refetches every 5 minutes; the longer ranges refetch every minute.
  - **Charts, in order:** CPU usage (detail: by state and per core); load average (1, 5, 15 min); memory used / cached / free as parts of a whole (detail: swap); disk usage per mount as meters with history; disk I/O read/write mirrored (detail: per device); network receive/transmit mirrored, physical interfaces together (detail: per interface); temperatures grouped, each group's hottest (detail: each sensor with its high and critical lines).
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
- **Settled before building, where the specs built since differ from this one** *(2026-12-20)*:
  - **Informational conditions never change a connected host's state.** An update that is available would otherwise turn a healthy host grey, and the style guide says that something to know about isn't a health state. So an up host with an update available, or one under way, stays healthy with a chip. A host is informational only while it waits for its agent, or while its agent is away because of an update.
  - **An agent that goes away during its update isn't down:** it restarts, so the connection always drops. The host is then "updating" until it's back or the update's 10 minutes are over; after that it's down, with the failed update as a second condition.
  - **Token rejected** was missing from the mapping: down, like token expired, with **Issue new token**, since the hub stops dialing until there is one.
  - **Connected, but no metrics (critical):** up for 2 minutes with no sample stored in the last 2, whatever the cause. It's judged by when the hub stored a sample, not by the sample's own time, so a wrong clock or a backfill can't confuse it. A clock more than 60 s ahead gives both this and clock skewed, since the hub then drops every sample.
  - **Metrics dropped (warning):** a rejected batch, or a sample dropped as too far ahead, over the series limit or too frequent, within the last 5 minutes. Samples that were repeated or too old are normal on a healthy machine and never count ([m1/metrics-store](metrics-store.md)).
  - **A latest value is current** if the host is up and has metrics, and the value is from the host's newest collection or at most a minute older. The comparison is with the host's own newest sample, so a clock that is off doesn't matter. Anything else isn't shown as a value, doesn't add a condition and isn't a hot spot: a down host has no meters, and an unplugged disk goes away.
  - **The update's progress** is "Updating to v0.3.0" and since when: the hub knows no more.
  - **Network totals come from the agent.** A bond's or VLAN's traffic also counts on the interface under it, so summing interfaces would count it twice, and adding up the peaks of merged points would draw a band that never happened. The agent knows each interface's kind, so it sends four more series without labels: total received, sent, read and written bytes per second. Received and sent count physical interfaces only. The charts show the totals; the detail shows each interface or device.
  - **Live updates:** the topics so far are per machine, and a list needs all of them, also a machine that was just added. One more topic says that something in the fleet changed. The hub compares the machines' states every 2 seconds and publishes what changed, so a condition that begins by the passing of time (a token runs out, metrics stop) reaches the page like any other. Events carry no state: the page refetches. Samples are published as they're stored, but only those newer than the newest one already published for the machine, so a backfill doesn't flood the page.
  - **The numbers on Hosts and the Overview** refetch every 15 seconds. Charts refetch too (every minute, or every 5 minutes at 1 h), which fills in what an agent backfilled.
  - **A chart whose query timed out on the hub (503) isn't asked again on its own,** so its reason shows after 10 seconds instead of 21.
  - **The bundle is kept in the page's memory only.** After a reload the page of a waiting host says that the bundle was shown once, with **Issue new token**.
  - **Icons are our own line icons for every kind,** without vendor marks: the style guide allows marks but leaves each vendor's trademark rules to be checked, and this repository is public. A mark can replace a line icon later.
- **Added by the owner (2026-12-20): a host's address and port can be changed in its Settings.** A typo in Add host would otherwise leave an entry that nobody can fix or delete before M2, and a machine with a new IP address would stay down for good.
  - **The address is a hostname or an IP address,** in one field, here and on Add host. Both follow the rules registration has ([m1/agent-enrollment](agent-enrollment.md)): an invalid one is refused at the field, and an address and port that another host has is refused with 409. The field says that either works.
  - **The hub closes its connection and dials the new address at once.** Nothing else about the host changes: an enrolled one keeps its certificate, and the hub accepts only an agent that presents it, so a wrong address shows as down or certificate rejected and never as another machine's data.
  - **Changing the port here doesn't change the agent:** it's the port the hub dials. The field says so. While a host waits for its agent, a changed port makes the bundle already shown wrong, since the port is in it; the page says so, with **Issue new token**.
- **Tasks** *(2026-12-20)*, in this order except where noted:
  - a1 = the hub's contract: state and conditions, reading one machine, changing its name, color and icon, chip color, icon guess (ACs 1, 2);
  - a2 = changing the address and port, and the hub's connection following them (AC 2);
  - b = thresholds, the current values of each host, and the Overview's data (AC 3 and what ACs 5 and 6 need from the hub);
  - c = the agent's four totals, beside a;
  - d = what changes reaches the live channel, after a;
  - e1 = what the charts themselves need, beside the hub's tasks: line breaks, one time axis and crosshair, stacking, mirrored detail (AC 9);
  - e2 = the host Overview as a declared screen, with grouped temperatures, after a1, b, c, d and e1 (ACs 9, 10);
  - f = Hosts and the Overview (ACs 4–6);
  - g = the host page's header, banners, Update agent and Settings (ACs 7, 8, 11);
  - h = Add host and the bundle (AC 12);
  - i = the end-to-end tests and screenshot baselines (AC 13).
- **Settled before building tasks a1 and a2 (ACs 1, 2)** *(pre-build question pass, 2026-12-20)*:
  - **In the API, the host's state is `health`** (`down`, `critical`, `warning`, `informational`, `healthy`), beside the `state` that is already there, which stays what it is: the state of the hub's connection. So do `clockSkewed`, `rejectedBatches`, `droppedSamples` and `update`.
  - **A condition** has a `code`, a `severity` (one of the first four), a one-line `reason` and, where the hub knows it, `since` in Unix milliseconds. The UI picks banners and fixes by the code. Reasons are fixed English sentences, with no time and no text from the agent in them. Worst first, then in the order of this table:

    | Code | Severity | When |
    |---|---|---|
    | `down` | down | enrolled, and not connected or no heartbeat answered yet, unless one of the next rows or `enrolled` or `updating` says it better |
    | `certificateRejected` | down | the last attempt met a certificate the hub doesn't accept |
    | `tokenExpired`, `tokenRejected` | down | not enrolled, as `state` has it |
    | `incompatible`, `certificateExpired` | critical | as `state` has it |
    | `noMetrics` | critical | up for 2 minutes, no sample stored in the last 2 |
    | `clockSkewed`, `metricsDropped` | warning | only while up |
    | `updateFailed` | warning | whether or not the host is connected |
    | `waitingForAgent` | informational | not enrolled, with a token that can still be used; also an enrolled host that isn't up and has such a token |
    | `enrolled` | informational | the certificate was issued but not presented yet, and nothing above says why (a rejected certificate or token, a protocol the hub doesn't speak), or presented by an agent never heard from that is connected now |
    | `updating` | informational | an update goes on |
    | `updateAvailable` | informational | whether or not the host is connected |

  - **Healthy is a state and never a condition:** a healthy host lists its informational conditions or nothing.
  - **`updating` replaces `down`,** and only that: while an update goes on, a certificate that is rejected or a protocol the hub doesn't speak still shows at once. Whether one goes on is read from the stored update and its 10 minutes, so it also holds right after the hub restarts, before it has verified its release. If the agent is gone for good, the host is down after the 10 minutes; `updateFailed` is listed beside it as long as the update's target is still the hub's release.
  - **An enrolled host with a new token** keeps the state its certificate gives it: down stays down until an agent enrolls. The informational `waitingForAgent` beside it gives the page its banner and time left. An expired token adds nothing on an enrolled host.
  - **Red for a moment, accepted:** every host until its first heartbeat after the hub restarts (a second or two, up to ten for one that doesn't answer), and one host for about a second when its certificate is renewed, its address changes, or its update has ended and the new agent's first heartbeat is on its way. A new host doesn't show red between enrolling and its first heartbeat, except in a read that falls between the hub's two writes at that moment; the next read is right again. Nothing notifies anyone yet; M3's rules decide how long a host has to be down before it counts.
  - **`noMetrics`** needs two times the dialer keeps in memory for each host: when the current connection came up, and when a batch last stored at least one sample.
  - **The icon** is the override, or else the guess: `raspberryPi`, `windows`, `nas`, `linuxServer`, tried in that order. The API has both the icon to show and the override. Before the first report the platform decides. OS IDs are compared without regard to case. **TrueNAS needs the override in M1:** it calls itself Debian ([trials](install-bundles-trials.md)), and Elohim can't tell yet.
  - **Chip colors** are the eight names in lower case; the default order is the one the UI has: aqua, violet, pink, teal, orchid, mint, magenta, periwinkle. Registration takes an optional `chipColor`, and without one the hub assigns the least-used in the transaction that stores the host. The machine list says which one is next, for Add host's preset. Hosts from before get theirs in the migration, by the same rule, in the order they were stored.
  - **`PATCH`** is strict, like the settings': absent leaves a field as it is, `null` is allowed for the icon override only, all or nothing, every wrong field is named, and it answers with the machine. One audit entry names each changed field with its old and new value; a change that changes nothing has none. Platform can't be changed.
  - **`GET /api/v1/machines/{id}`** has the shape of a list entry, and 404 for an ID that is unknown or malformed.
  - **The address change (a2):**
    - Compared in stored form, so another spelling of the same address is no change. A host's own address is no conflict. Invalid input is reported before a conflict.
    - **The host's own goroutine ends its connection,** through the normal end of a connection and never through the hub's stop: it's woken, reads the record, and goes on if address and port are still the ones it dialed. It then dials at once, with the backoff started over.
    - **A dial in progress is given up,** and nothing an attempt at the old address finds out is kept, or one machine with two addresses would count as up at the wrong one.
    - **An enrollment exchange, a renewal and an update's answer are finished first** (20 s at most), since stopping between their steps would cost the token or lose the update's outcome.
    - Until the new address has answered, the host is down, whatever the old address last said. Last seen, the agent's report, counts and history stay, as does an update that goes on.
    - A host the hub isn't dialing, because its token expired, just stores the change.
    - **The limit on audit entries for rejected certificates starts over,** so a certificate rejected at the new address is audited even if the old address used up the day's entry. Each such start needs a change that is audited itself.
- **Settled before building tasks e1 and e2 (ACs 9, 10)** *(pre-build question pass, 2026-12-20)*. How the charts look is a first stab; the owner reacts to it on the screens.
  - **In the charts (e1):**
    - **One time axis for a section:** every chart shows the picked range up to now, not the stretch that has data. A host that's been down for two hours shows two empty hours at the right.
    - **The shared crosshair is a moment in time.** Every chart in the section draws it with its values; only the one under the pointer or with the focus shows the readout and announces it. A line has a value there only if it has a point within one point interval, else the readout says "no data". Arrow keys move it, Escape and leaving clear it.
    - **Breaks:** `fetchMetrics` passes the point interval on. The line and its band break where two points are more than 2.5 times it apart; exactly 2.5 times is no break. Appended samples are judged by 15 s, and the first of them by the longer of 15 s and the history's interval, since a merged point stands at the start of its time. A live sample shows at once, also when its time is a little past the axis's clock. Mirrored lines break each on its own. A point alone between two gaps is a dot. What sums up several series (a group's hottest, "Other") breaks only where none of them has a point.
    - **"Other" says what it is:** the sum, the average or the highest of the rest, declared for each chart, with sum as the default. It adds up temperatures today.
    - **Parts of a whole are stacked areas** of the averages, without bands. Each part keeps its color by its declared place, also where one is missing, as cached memory is on Windows. Only moments at which every part that has any data has a point are drawn.
    - **Mirrored detail:** with a label, a pair has one color for each interface or device, the first metric above the axis and the second below, at most five and the sum of the rest. A bond and its members both count there (known limit).
    - **The five colored series are the largest over the range,** chosen at each fetch and not at each live sample, so colors don't jump.
    - **Label values can be left out, ordered and named** in the declaration: no idle in the CPU states, load average as 1, 5 and 15 min.
    - **For a screen reader,** a chart's text has the range, the latest value, the lowest and highest, and since when there's no data. No data table.
  - **In the screen (e2):**
    - **The range picker belongs to the section** in the declaration, above its panels, and counts for all its metrics panels. The choice is remembered for the screen, so it's the same for every host. Changing it keeps the old charts until the new ones are there.
    - **Only 1 h appends live samples.** It's the only range whose points aren't merged: the others would get a tail of single samples that changes shape at each refetch. They refetch every minute; 1 h does every 5 minutes. The intervals are constants in the renderer. The API binding gets an optional refresh interval, for values such as the strip's and the lists'.
    - **Detail on demand** is declared in its panel: up to four charts, which open below the main one in the same card, and fetch and follow only while open. Closed again after a reload.
    - **Ratios of two metrics** are computed in the page from two series with the same labels, declared in the chart. A point without a total, or with 0, is left out.
    - **Memory** is drawn in percent of the total, so the thresholds are lines in the chart, with bytes in the readout.
    - **Disk usage** is one row for each mount, in the order of their paths: name, meter with the state in words past a threshold, used of total, and a small line of its history on the same time axis. So there's no limit of five and no "Other". A mount whose newest point is over a minute older than the chart's newest has no meter, and says when it was last seen.
    - **CPU detail:** by state as lines, the five largest and the sum of the rest; per core, the five busiest and the average of the rest, with a band from the lowest to the highest. A 32-thread machine stays readable.
    - **The summary strip** has the host's current values from the hub (uptime, CPU, memory, fullest disk, sensor), with their states, and "—" for one that isn't current.
    - **A card without any data is left out** where the declaration says so: load average and temperatures, so a Windows host has neither. The others say "No data in this range".
    - **Sensor groups:** one table in the UI from the chip's name at the start of the sensor's. CPU: `coretemp`, `k10temp`, `zenpower`, `x86_pkg_temp`, `cpu_thermal` and other `cpu…_thermal`. Storage: `nvme`, `drivetemp`. Network: `iwlwifi` and the network chips in the fixtures. Everything else is board, also a board chip's own reading of the CPU (`nct6791_cputin`), which the CPU's sensors have better. The test reads the names from the collector's fixtures. The demo's made-up group label goes.
    - **A sensor's high line** is drawn only if it's below its critical one; some chips report them the wrong way around.
    - **The page** is screen `host` at `/hosts/:machineId`, with the section Overview. Header, banners and Settings are task g's.
- **Later:** fleet graphs and recent events on the Overview (with alerts, M3).

## Acceptance criteria

### Hub

1. `GET /api/v1/machines` and `GET /api/v1/machines/{id}` return each machine's state and its conditions, each with severity (down, critical, warning, informational, healthy) and a one-line reason, following the mapping in Decisions. The state is the worst of the conditions about its connectivity; informational ones count only while the host isn't connected, and meter conditions never (AC 3). A table-driven test covers every condition and the worst-wins rule.
2. Registration assigns the least-used chip color (the first in default order on a tie, style guide §2). `PATCH /api/v1/machines/{id}` changes the display name, address (a hostname or an IP address), port, chip color (one of the eight) and icon override (Raspberry Pi, Linux server, Windows, NAS, or none for the hub's guess), validated and audited. A changed address or port takes effect at once: the hub drops its connection and dials the new one. The guessed icon follows Decisions, tested with fixture reports.
3. Meter thresholds are constants in one place, shared by the hub (for conditions and Needs attention reasons) and the UI (through the API, not copied). Disk and memory past a threshold, and a sensor past its own high or critical, add a condition with a reason (e.g. "/var 93% full") but don't change the machine's state.

### Screens

4. **Hosts** uses the list pattern in both layouts: a summary strip counting hosts by state, search by name and address, status and platform filters, needs-attention-first by default. **+ Add host** sits on the filter row.
5. A **host tile** shows the machine-type icon, name, state in words for problems, the hardware line (model, CPU, cores, memory), OS, CPU, memory and fullest-disk meters, the hottest temperature, and an "update available" chip. Problem tiles are tinted and give the reason. The **table** adds address, agent version, uptime and last seen.
6. The **Overview** has a hosts count card by state (each count links to Hosts filtered to it), **Needs attention** (every host or meter condition at warning or worse, worst first, each linking to its host), and **Hot spots** (highest CPU over the last 5 minutes, fullest disk, hottest sensor, each with its host chip). With no hosts it shows one line and **+ Add host**.
7. The **host page** header shows icon, name, state, hardware, OS, address, agent version and uptime. Each problem condition gets a banner with its fix where there is one (**Issue new token** for token expired, **Retry** for update failed). The section list has **System → Overview** and **Host → Settings**.
8. **Update agent** is a header action, enabled while an update is available and otherwise disabled with the reason as a tooltip. It confirms in a dialog (current → target version), then the header shows progress live, and a failure shows its reason with **Retry**.
9. The **host Overview** has the range picker, charts, detail on demand, shared crosshair and summary strip from Decisions, each chart bound to the metrics history query. Lines and bands break where data is missing (see Decisions), also between history and the first live sample. 1 h appends live samples and refetches every 5 minutes; the longer ranges refetch every minute.
10. **Grouped temperatures:** sensors are grouped as CPU, storage, network and board by their reported names, using one mapping table tested against fixture sensor names from Linux. Windows machines send none (`m1/metrics-collection`), so their page has no temperature chart. Each group shows its hottest sensor; expanding shows each sensor with its high and critical lines. Unknown sensors go to board.
11. **Host Settings** edits display name, address (a hostname or an IP address), port, chip color and icon (best guess or an override) in place with the Save/Discard bar, and has **Issue new token**, which confirms first, then shows the new bundle once in the same banner as Add host.
12. **Add host** follows the flow in Decisions, including the prompt before leaving while the bundle shows, and the banner naming a missing setting with a link to it. While waiting, the banner shows the time left on the token. At expiry it changes in place, live, to "Token expired" with **Issue new token** (no confirmation, since the old token is already dead), which shows the new bundle in the same banner and says the previous one won't work.

### End-to-end

13. Playwright, in Chromium and Firefox, against a hub with agents built from this repo running fixture collectors: add a host, copy its bundle, start the agent with it, and watch the page go waiting for agent → enrolled → up; the host's charts fill in; stopping the agent turns it red on Hosts, the Overview and its page within one heartbeat window plus the reconnect check. Every screen passes axe-core, and screenshot baselines cover a fleet fixture with one host in each state.

## Out of scope

- Zones, Settings and the modules UI ([m1/settings-screens](settings-screens.md)).
- Fleet graphs and recent events on the Overview (M3), alerts and paused hosts (M3), Services and Updates sections (M7), the terminal, Reboot and Pause actions.
- Custom host images (after M2), editable thresholds (M3 alert rules), deleting machines (M2).
