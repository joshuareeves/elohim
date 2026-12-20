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
- **A host's state in M1 is the worst of its connection and its meters** (alerts and paused hosts arrive in M3). For the connection, the user's rule: is there a two-way connection, and do metrics flow?
  - **Down (red), no two-way connection:** down; certificate rejected (the hub closes the connection); token expired (the hub stops dialing until a new token is issued).
  - **Critical (orange), connected but no metrics:** incompatible (the handshake works, the protocol doesn't); certificate expired (the agent connects only to renew).
  - **Warning (yellow), metrics flow but something's off:** clock skewed; metrics dropped; update failed (the old agent is restored and keeps reporting; if it doesn't come back, it's down).
  - **Grey, informational:** waiting for agent, updating, update available.
  - **Healthy (green):** up.
  - A host with several conditions shows the worst; its page lists them all.
- **Meter thresholds in M1 are defaults** (they become default alert rules in M3): disk per mount 80% warning, 90% critical; memory used (not cache) 90% and 95%; temperature at each sensor's own *high* and *critical*, none where the sensor reports none; CPU none (busy is normal; sustained load is an M3 rule).
  - **A meter past a threshold counts for the host's state** like any other condition: a host with a critical disk is critical, with the reason "/var 93% full". It also colors the meter, with the state in words. *(Changed by the owner, 2026-12-20, on seeing the Overview: until then only the connection counted, so "1 Critical" stood above a list of three critical hosts. It's also what the state becomes in M3, where the thresholds are alert rules: [ARCHITECTURE §12](../../ARCHITECTURE.md#12-ui).)*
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
  - **A chart whose query timed out on the hub (503) isn't asked again on its own,** so its reason shows after 10 seconds instead of 21. One that has data to show keeps refetching, and says that it may be out of date.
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
  - d = what changes reaches the live channel, and what a declaration needs to follow it: the `fleet` topic, a refetch interval, and one request for panels that ask for the same; after b;
  - e1 = what the charts themselves need, beside the hub's tasks: line breaks, one time axis and crosshair, stacking, mirrored detail (AC 9);
  - e2 = the host Overview as a declared screen, with grouped temperatures, after a1, b, c, d and e1 (ACs 9, 10);
  - f1 = Hosts (ACs 4, 5), after d;
  - f2 = the Overview (AC 6), after f1;
  - g1 = the host page's header, banners and Update agent (ACs 7, 8), after e2 and f1;
  - g2 = Settings without the new token (AC 11), after a2 and g1;
  - h = Add host, the bundle and Issue new token (ACs 11, 12), after g2;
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
  - **The icon** is the override, or else the guess: `raspberryPi`, `windows`, `nas`, `linuxServer`, tried in that order. The API has the icon to show, the override and the guess, so Settings can say what the best guess is while another icon is chosen. Before the first report the platform decides. OS IDs are compared without regard to case. **TrueNAS needs the override in M1:** it calls itself Debian ([trials](install-bundles-trials.md)), and Elohim can't tell yet.
  - **Chip colors** are the eight names in lower case; the default order is the one the UI has: aqua, violet, pink, teal, orchid, mint, magenta, periwinkle. Registration takes an optional `chipColor`, and without one the hub assigns the least-used in the transaction that stores the host. The machine list says which one is next, for Add host's preset. Hosts from before get theirs in the migration, by the same rule, in the order they were stored.
  - **`PATCH`** is strict, like the settings': absent leaves a field as it is, `null` is allowed for the icon override only, all or nothing, every wrong field is named, and it answers with the machine. One audit entry names each changed field with its old and new value; a change that changes nothing has none. Platform can't be changed.
  - **`GET /api/v1/machines/{id}`** has the shape of a list entry, and 404 for an ID that is unknown or malformed.
  - **The address change (a2):**
    - Compared in stored form, so another spelling of the same address is no change. A host's own address is no conflict. Invalid input is reported before a conflict.
    - **The host's own goroutine ends its connection,** through the normal end of a connection and never through the hub's stop: it's woken, reads the record, and goes on if address and port are still the ones it dialed. It then dials at once, with the backoff started over. If the record can't be read, the connection ends too and is dialed again, since the hub can't tell whether the address is still right.
    - **A dial in progress is given up,** and nothing an attempt at the old address finds out is kept, or one machine with two addresses would count as up at the wrong one. Known limit: a metric batch already being written when the change is stored is kept, since the metrics are in a database of their own. It comes from the same machine's certificate.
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
    - **Disk usage** is one row for each mount, in the order of their paths: name, meter with the state in words past a threshold, used of total, and a small line of its history on the same time axis. So there's no limit of five and no "Other". A mount whose newest point is over a minute older than the chart's newest has no meter, and says when it was last seen. The meter and that judgment always come from the last hour, whatever the picked range: a point of 30 days is an average over up to 2.4 hours, and the row would contradict the strip above it.
    - **CPU detail:** by state as lines, the five largest and the sum of the rest; per core, the five busiest and the average of the rest, with a band from the lowest to the highest. A 32-thread machine stays readable.
    - **The summary strip** has the host's current values from the hub (uptime, CPU, memory, fullest disk, sensor), with their states, and "—" for one that isn't current. If the hub couldn't read the metrics, a warning says so.
    - **A card without any data is left out** where the declaration says so: load average and temperatures, so a Windows host has neither. The others say "No data in this range".
    - **Sensor groups:** one table in the UI from the chip's name at the start of the sensor's. CPU: `coretemp`, `k10temp`, `zenpower`, `x86_pkg_temp`, `cpu_thermal` and other `cpu…_thermal`. Storage: `nvme`, `drivetemp`. Network: `iwlwifi` and the network chips in the fixtures. Everything else is board, also a board chip's own reading of the CPU (`nct6791_cputin`), which the CPU's sensors have better. The test reads the names from the collector's fixtures. The demo's made-up group label goes.
    - **A sensor's high line** is drawn only if it's below its critical one; some chips report them the wrong way around. A line's label names its sensor where a chart's sensors have different marks.
    - **The memory thresholds say "used"** in their labels: they count for used memory only, and the line of cached memory often runs right along them.
    - **A card with an open detail doesn't stretch the card beside it.**
    - **Charts of the same width share their margins,** as wide as the widest labels among them need, so that the shared crosshair stands at the same place in all of them.
    - **In a narrow window** the panels stand below each other and nothing sticks out of its card. That isn't the phone layout, which has its own pass.
    - **The page** is screen `host` at `/hosts/:machineId`, with the section Overview. Header, banners and Settings are task g's.
- **Settled before building task f (ACs 4, 5, 6)** *(pre-build question pass, 2026-12-20)*. How the screens look is a first stab; the owner reacts to it on the screens.
  - **Two tasks:** f1 = Hosts, f2 = the Overview.
  - **Both screens:**
    - **An informational host has a state of its own in the UI:** a grey dot, no tint, after warning and before healthy in the order, and counted by itself as "In progress". On a tile, a row and the page its word is the condition's: "Waiting for agent", "Enrolled" or "Updating". Until now an unknown state was drawn as healthy, which would show a host that never connected in green. "Deliberately off" isn't offered on Hosts before hosts can be paused (M3).
    - **The reason shown is the hub's `healthCause`,** the condition the host's health comes from: the first in the list, except that a healthy host has none.
    - **What's missing never reads as calm.** If the hub couldn't read the metrics, a warning above the content says so, and that the states are then only about connections: a host with a full disk may show as healthy. "Nothing needs attention" then says that it's only about connections. A hot spot that's missing then says "Couldn't be read" and not "No data". An answer that fails as a whole is a panel that couldn't load, with Retry.
    - **They follow the `fleet` topic and refetch every 15 seconds.** Panels of one screen that ask for the same thing share one request, so they can't disagree.
    - **Without hosts:** "No hosts yet. Add one to start monitoring." and **+ Add host**, on both. The Overview shows only that, since "nothing needs attention" beside it would be a false calm.
    - **Add host is at `/hosts/new`.** No host has the ID "new".
    - **Current values are whole numbers, rounded down,** as the hub's reasons are: percentages and temperatures on tiles, in the table, in the hot spots and in the host page's strip and disk rows. 89.9% shown as 90% would seem to have reached a mark that it hasn't. Axes and readouts of charts keep their decimals.
    - **No badge on the Hosts item of the main navigation** in M1. It comes with alerts (M3).
  - **Hosts (f1):**
    - **One internal panel** takes the place of the host tiles panel. It's built on the list pattern and knows the API's machine, so the declaration language doesn't grow for what only hosts need. The one option it has says that the filters are in the address, which only the Hosts screen sets. The list pattern gains what any list can use: a link on the name, sorting by the value and not by its text, a filter beside Status, what the search looks at, a create action on the filter row that also shows when the list is empty, the default layout, and a tile body of its own.
    - **Tiles are the default layout** here. The style guide's plain tile stays the default elsewhere; things with vital signs may have a richer one.
    - **Health alone decides** tint, word and order. **The strip and the Status filter go by every problem a host has** (the owner's rule, 2026-12-20): a host with a critical disk and a warning for its memory counts, and is found, under Critical and under Warning. It looks the same in both, critical. The owner wants to judge this in real use; the fallback is to count each host once, by its worst problem. In progress and Healthy go by health, since a host with a problem is neither. The Overview counts the same way, so a count matches what its link opens. Hosts of the same health are in the order of their names.
    - **The Status and Platform filters are in the address** (`/hosts?status=down`), so links, reload and Back work. An unknown value is ignored. The search isn't. Platform: Docker, Linux, Windows, and Unknown where the host has none. The search looks at name and address.
    - **A tile** has the icon, name, state word and reason, hardware (model, CPU, cores, memory), OS, three meters, temperature and chips. CPU, memory and disk always have their row, with "—" and an empty bar when there's no current value, so tiles keep their height. The temperature row is left out without one. It's labeled "Temperature", with the sensor's name, and has the state color and word past a mark: the sensor shown is the worst one, which isn't always the hottest.
    - **Chips:** "Update available", and "Updating to v0.3.0" while one goes on. A failed update is a warning with its reason, not a chip.
    - **The table** has all of it as columns, meters as a percentage with the state in words past a threshold, and "—" where there's no value. Last seen is relative, with the full time as a tooltip, and "Never" before the first contact. **A row with a reason takes two lines** (the owner's idea): the name spans both, the values are on the first, and the reason has the second to itself, across all other columns. The State column then needs only the width of its word, so more columns fit. Other rows stay one line.
    - **The View menu** can hide everything but name, state and reason.
    - **The name is the one link** and the one tab stop of a tile or row; on a tile its click area is the whole tile. The kind of machine is said in words to a screen reader. Long names are cut with the full text as a tooltip; hardware and OS take two lines at most.
    - **The order follows every refetch.** Focus stays on the same host's link and the page doesn't scroll. A new order isn't announced: a list that speaks every 15 seconds is worse than none. The number of hosts is, when it really changed. If the hub can't be reached, the notice says from when the data is.
  - **The Overview (f2):**
    - **One internal panel, `overview`,** takes the place of the Needs attention and Hot spots panels, with the counts as its third card: the hub gives one answer, so the cards load, fail and go stale together. The declaration's links from items go with the old panels, since nothing else used them.
    - **The count card** has the total and a count for each state. The number keeps its status color, and the word beside it is the link, in blue. Zeros link too, with the number in grey: a red 0 would look like a problem.
    - **Needs attention has no limit** on its rows in M1. "… and 4 more" has the severity the hub gives it and links to the host.
    - **Hot spots:** "Busiest CPU (5 min)", "Fullest disk" with its mount, "Hottest sensor" with its name, each with its host's chip as a link. One without a value says "No data".
  - **Tests:** f1 and f2 bring component tests for every state named here, tests with a fake clock and channel for both ways of refetching, and one browser run with axe of both screens on an empty hub. The fleet's screenshots are task i's.
- **Settled before building tasks g and h (ACs 7, 8, 11, 12)** *(pre-build question pass, 2026-12-20)*. How the page looks is a first stab here too.
  - **How it's built:** the page stays the declared screen `host`. The renderer gains a page for objects: a header, groups in the section list, and panels above every section. Header and banners are internal panel types. Settings and Add host use the form panel in a new mode for stored things (values that follow the hub, Save and Discard, the hub's errors at their fields), with choices that have labels and a swatch; only core screens may bind it to an operation that writes. [m1/settings-screens](settings-screens.md) reuses that form.
  - **The page:**
    - **It reads the host first.** An unknown ID is one message with a link to Hosts, and no panels. A first load that failed is one warning with Retry. A later one that fails keeps what's there, with the stale notice. It follows the host's topic and refetches every 15 seconds.
    - **The header** leaves out facts it doesn't have. The address is `address:port`, an IPv6 one in brackets. A host that isn't up shows "last seen" in place of its uptime, with the full time reachable by keyboard, which it isn't in the table, where the name is the only tab stop. State words, hardware line and chips are the ones f1 makes for Hosts. If the state comes from a meter, the header gives its reason ("/var 93% full") beside it, since meters have no banner.
    - **Identity colors** appear on the host's own page only in the color picker, as chips named by their color.
    - **The browser's tab** has the host's name too ("pi1 · Elohim"), so several open hosts can be told apart.
    - **In a narrow window the section list stands above the content,** on every page with sections, until the phone layout has its own pass.
    - **Only the core groups sections:** a module that declares a group is refused. Allowing it later is compatible, taking it away isn't.
    - **The `note` panel type goes with task g2,** which gives Settings its content.
  - **Banners:**
    - **One for each condition about the connection** at warning or worse, in the hub's order and words, with "since" where it's known and "last seen" for the condition `down`. A test goes through the API's list of condition codes, so a new one can't be forgotten.
    - **None for meters:** the summary strip and the charts show them, and a full disk and ten hot sensors would push the page off the screen. None for an update that is available or goes on: the header shows it.
    - **Token expired and token rejected are the enrollment banner in another form,** so there's one banner and one button.
    - **The enrollment banner is neutral grey while nothing is wrong.** A host that's down with a new token shows both: down in red, and the enrollment banner.
    - **Certificate rejected, incompatible, and down after a failed update** say that a reinstall with a new token from Settings fixes it, and have no button: a button would suggest it's always the fix. The failed update itself is told only in its own banner.
  - **Update agent:**
    - Enabled for an available update and after a failed one, while the host is up. Otherwise the tooltip says why: an update goes on, the host isn't up, the agent's version isn't known yet, the hub has no verified release, or the agent already runs the hub's release.
    - **The dialog** names both versions in words, doesn't call it an upgrade since the hub's release can be the older one, and says that the agent restarts.
    - **While it goes on:** "Updating to v0.3.0" and since when, beside the state.
    - **A failure is shown in one place,** its banner, with Retry. The sentences are a table in the UI by the API's failure codes, taken from [updating-agents](../../updating-agents.md), so that a new code fails the build.
    - A refused request (another tab was first) shows the hub's reason beside the button, and the page refetches.
  - **Settings:**
    - **Save sends only the fields that were changed,** so two tabs don't undo each other. Untouched fields follow the hub; a changed one keeps what was typed. The last save wins.
    - **Leaving with unsaved changes asks,** also when switching to another section of the page.
    - **The hub checks the address;** its message shows at the field: "Enter a hostname or an IP address." An IP address that it can't dial (unspecified, multicast, IPv6 with a zone) keeps a message that says so. *(The owner, 2026-12-20: whoever uses this knows what a hostname looks like.)* The page checks only what's required, the length and the port's range. Spaces around name and address are removed. An address another host has: "Another host already has this address and port." at the address field, in red like the others.
    - **No confirmation for a new address:** the hint says that the hub reconnects at once and that the port here doesn't change the agent.
  - **Issue new token:**
    - **In Settings it has a Platform choice beside it,** preset to the host's. It belongs to this action and not to Save. Without it, a host added with the wrong platform could never be fixed.
    - **There it always confirms:** a running agent keeps working until a new one enrolls, and a token that wasn't used yet stops working. In a banner it never confirms. It waits while the form has unsaved changes, or the bundle could have the old port.
  - **The hub says what became of the token:** one more field for each machine, `tokenState`: usable, used, expired or rejected. Without it the page can't tell a token that was used from one that ran out on a host that's enrolled already, and on one that's up the hub says nothing about its token at all. It's part of task h.
  - **The bundle:**
    - **It lives in one place in the page's memory,** by host: the bundle or why there is none, when the token expires, and the port in it. The token and the pin that come beside it are dropped at once. Never in the query cache, the URL, the browser's history or storage, a log or an error message. A test looks in all of them.
    - **It's dropped** when the token is used, expires or is rejected, when the page is left, and when another tab issued a newer one; the banner then says that this one won't work.
    - **Leaving asks while a bundle shows,** also when closing the tab and after Copy. Switching sections keeps it and doesn't ask.
    - **If the enrollment was interrupted,** the banner says that the token was used and the agent hasn't answered, with **Issue new token**.
    - **After a changed port,** a bundle that shows the old one is marked as wrong, with **Issue new token**.
    - **Only Copy, no download:** a download would leave the token on disk.
  - **Time left** is in whole minutes ("about 12 minutes left") by the browser's clock, and isn't read aloud. At zero the page waits for the hub. The expiry is tested with a fake clock and hub answers: a hub option for a shorter token would be new surface just for a test.
  - **Answers that arrive late, and the bundle against other changes** *(review of task h)*:
    - **A token that runs out or is refused while its bundle shows** turns the banner into "Token expired" or the rejected form, with **Issue new token**, also on a host that's up. On a host whose agent is up, that banner is a warning, since the agent still runs. "Agent is up" is said only when the token was used.
    - **An answer that comes after the page was left** keeps nothing and moves nobody: no bundle is kept and Add host doesn't go to the new host's page. The host is registered; its page then says the bundle was shown once, with **Issue new token**.
    - **Leaving with unsaved changes while a bundle shows** asks one question that names both. The question follows the page while it's open; once nothing would be lost any more, the page leaves as asked. On Add host, a hub answer that comes while the question is open takes the user to the new host's page instead, since leaving would lose the bundle.
    - **Save waits while a token is being issued,** as Issue new token waits for unsaved changes, so the bundle's port is the one the hub used.
  - **No bundle:** a warning banner for each cause. It shows no time left, since there's no bundle to use the token with *(review of task h)*. A missing setting is named by its label, with a link to `/settings?section=agent-distribution`; until settings-screens is built, that page is still a placeholder. A hub still fetching its release says to try again in a moment, one that failed gives its reason, and a development build says that it has none. **The page never offers the bare token and pin instead:** that would be a second way to install, with the token on the screen.
  - **Instructions,** for a first install and a new token alike:
    - Docker or TrueNAS app: "Save this as `compose.yaml` on the host and run `docker compose up -d` in its folder. On TrueNAS, paste it as a custom app's YAML."
    - Linux service (systemd): "Paste this into a root shell on the host (`sudo -i`)."
    - Windows service: "Paste this into Windows PowerShell opened with Run as administrator, not PowerShell 7."
  - **Add host:**
    - The Save bar is there from the start, with Save disabled and its reason until name and address are filled. Discard goes back to Hosts.
    - After Save the host's page takes the place of the empty one in the browser's history, so Back doesn't return to a filled form.
    - The color is sent only if it was changed, so two hosts added at once don't get the same one.
    - An address that's taken: "A host with this address and port is already registered. Open it from Hosts and issue a new token there." That also covers a save whose answer got lost.
  - **Keyboard and screen reader:** the enrollment banner isn't read aloud as a whole, or a screen reader would speak the script with the token in it. Only its status line is: "Waiting for the agent", "Agent enrolled", "Token expired", and at last "Agent is up". After Save and after Issue new token the focus goes to the banner. When it changes while it has the focus, the focus goes to its button.
- **Settled before building tasks b and d (AC 3, and what the screens need from the hub)** *(pre-build question pass, 2026-12-20)*:
  - **One more rule for `metricsDropped`:** while the clock is skewed, samples dropped as too far ahead don't count for it: it's the same cause.
  - **Current values (b):**
    - **Where they are:** each machine in the list, and the single one, has its meters (CPU, memory, its fullest disk, its sensor), each a value with a state, plus uptime, and `healthCause`, the condition its health comes from. What isn't current is absent. One place in the hub joins the machines with their latest samples, for the list, the single machine and the Overview.
    - **"Has metrics"** means that the hub stored a sample of the host within the last 2 minutes, by its own clock. Without that a host that just came back would show its values from before the outage. Known limits: for up to 15 s after it comes back, a backfilled sample can be its newest, and after an outage of under 2 minutes its values are the ones from before it. Waiting for a sample of the new connection would blank every host's meters at each reconnect.
    - **If the metrics can't be read in time,** the machines are still served, without meters and with a flag that says so. Hosts must not disappear because a chart's database is slow.
    - **Only the series the collector sends count:** CPU and memory without labels, disks with exactly `mount`, sensors with exactly `sensor`. An agent can send anything under these names. A disk needs both used and total, and a total above 0. Ratios are kept within 0 and 1, and temperatures outside −40 to 125 °C are ignored.
    - **At most 10 meter conditions for each host,** the worst first, and one more that says how many others there are. Long mount and sensor names are shortened in the reason. These are the only reasons with text from the agent in them.
    - **Total memory** in the hardware line is a fact about the machine, so it's the latest sample whatever its age. It goes a day after the last sample.
  - **Thresholds (b):** reached counts as past, on the exact ratio; the reason rounds the percentage down, so it never claims one that wasn't reached. The lower mark and a sensor's high are warnings, the higher one and a sensor's critical are critical, and critical is checked first. A sensor's marks have to be current, as its value has. `GET /api/v1/metrics/thresholds` has the constants. A chart's declaration names the meter whose thresholds it draws, never the numbers, and the page reads them from there (task e).
  - **The Overview (b)** is one operation, `getOverview`: the counts, Needs attention and the hot spots. Only a hot spot can be missing, and one flag says whether the metrics couldn't be read.
    - **Counts** are the number of hosts with at least one condition of that severity, for down, critical and warning; informational and healthy are by health. A host with problems of two severities counts in both, so the counts can add up to more than the total, which has each host once. Each count is the number of different hosts with a row of that severity in Needs attention, and of the hosts its link opens.
    - **Needs attention has a row for each condition** at warning or worse: worst first, then by host name, then by code and label. A host with two problems has two rows.
    - **The busiest CPU** is the average of a host's samples in the 5 minutes before its newest one. By the highest single sample, some host would be near 100% most of the time.
    - **The hottest sensor is the highest temperature.** A tile shows the sensor in the worst state instead, and the hottest when none is worse, or it would look fine while Needs attention reports another sensor.
  - **Live updates (d):**
    - **The store says which samples it stored,** and only those are published and count as the newest published. A sample counts as new if it isn't older than the newest one published before its batch, since all samples of a collection have one time.
    - **Only samples taken in the last minute are published,** by the agent's clock as the hub knows it. A backfill comes oldest first, so without this its beginning would be published whole, and could get a slow page disconnected. Known limit: after a host's clock is set back, its samples aren't published for about as long as it was set back. Charts still get them at each refetch.
    - **They go out after they're stored and before they're acknowledged,** one event for each series name in a batch, split at 256 samples.
    - **The topic for the fleet** is called `fleet` and has no machine. Core screens only.
    - **What is compared every 2 seconds:** which machines there are, their names, addresses and ports, colors and icons, the health that their connection gives them, the codes of those conditions and their update. Not the meters, not their conditions and not the reasons' text, which come with the refetch every 15 seconds, so the comparison never reads the metrics database. Each changed machine gets one event on its own topic, and the fleet one for all of them, so a host that flaps can't flood a page.
    - **Events of both topics are empty objects,** in the schema too, and the demo's follow.
    - **The comparison runs with or without a page open.** If it can't read the machines, it keeps what it knew and logs once.
    - **The live channel starts before the dialer and closes after it.** Publishing to a topic that nobody follows costs nothing.
  - **"Enrolled" may be too short to see** (AC 13): the agent's first heartbeat follows within a moment. The end-to-end test asserts waiting for agent, then up, and never red in between.
  - **The page doesn't trust its own clock for the token (h):** at zero it waits for the hub to say that the token expired.
- **Settled before building task i (AC 13)** *(pre-build question pass, 2026-12-20)*:
  - **Nothing for tests goes into the programs we ship:** no flag, setting or build tag. Where a test needs a program that the shipped one can't be, it's a Go test binary (`go test -c`) that calls the package's own code:
    - **The hub** with a release signed by a test key, as the installation tests already run it. The shipped hub trusts only the keys built into it, and a development build has no release, so it can't show a bundle.
    - **The agent** with a collector that sends made-up values, all below the marks, so a nearly full disk on the machine that runs the test can't turn the host critical. Enrollment, heartbeat and streaming are the shipped code. The real collectors have their own tests ([m1/metrics-collection](metrics-collection.md)).
  - **The bundle is the Docker one,** and the test starts the agent as a process, with the pin, the token and the port read from the text that **Copy** wrote. So a wrong value in the bundle fails the test. Running the bundle itself would change the real machine; the installation tests do that inside containers ([m1/install-bundles](install-bundles.md)). The agent listens on loopback only.
  - **Each browser has a hub, a data folder and an agent of its own,** so the counts are exact and the tests that need an empty hub aren't disturbed. Everything started is stopped by process ID, also after a failure, and the namespace that the browsers run in takes all of it down if the run is killed.
  - **Never red in between** is checked in every answer the page got and in every state word it showed, from Save until it's up. The check is strict. If the moment between the hub's two writes ever makes it fail, the hub is corrected and not the test.
  - **Charts fill in:** CPU, memory and network each get a line of at least two points without a reload. Samples come every 15 seconds, so that's about half a minute.
  - **Turns red:** the agent is stopped with SIGTERM, and Hosts, the Overview and the host's page, all open before that, show it down within 15 seconds. An agent that freezes takes up to a minute, which the heartbeat's own tests cover with a fake clock.
  - **Copy works in both browsers** by recording what the page gives to the clipboard, since Firefox lets no test read it. Chromium reads the real clipboard too.
  - **The fleet's pictures come from made-up answers and a fixed clock:** a real hub can't have an expired certificate or a fixed time. One host in each state, for Hosts as tiles and as table and for the Overview. For the host's page: down, critical, warning, and waiting for its agent; the healthy ones exist. Conditions beyond that have component tests. Pictures that show the same as one of the panel gallery replace it. No picture of a filtered list, since the counting rule may still change.
  - **axe runs on:** Settings (untouched, changed, with an error at a field), Add host (empty, with the bundle, expired, without a bundle), Issue new token, the question before leaving, an unknown host, Hosts with no match, and the live flow while waiting, up and down. Task i adds what the earlier tasks haven't.
  - **Pictures are compared on the machine they were made on,** as now. `task e2e-update` makes new ones the same way that `task e2e` compares them. Which machine counts once GitHub runs the checks is decided then.
- **Later:** fleet graphs and recent events on the Overview (with alerts, M3).

## Acceptance criteria

### Hub

1. `GET /api/v1/machines` and `GET /api/v1/machines/{id}` return each machine's state and its conditions, each with severity (down, critical, warning, informational, healthy) and a one-line reason, following the mapping in Decisions. The state is the worst of the conditions, those of meters included (AC 3); informational ones count only while the host isn't connected. A table-driven test covers every condition and the worst-wins rule.
2. Registration assigns the least-used chip color (the first in default order on a tie, style guide §2). `PATCH /api/v1/machines/{id}` changes the display name, address (a hostname or an IP address), port, chip color (one of the eight) and icon override (Raspberry Pi, Linux server, Windows, NAS, or none for the hub's guess), validated and audited. A changed address or port takes effect at once: the hub drops its connection and dials the new one. The guessed icon follows Decisions, tested with fixture reports.
3. Meter thresholds are constants in one place, shared by the hub (for conditions and Needs attention reasons) and the UI (through the API, not copied). Disk and memory past a threshold, and a sensor past its own high or critical, add a condition with a reason (e.g. "/var 93% full"), which counts for the machine's state like any other.

### Screens

4. **Hosts** uses the list pattern in both layouts: a summary strip counting hosts by state, search by name and address, status and platform filters (a host with several problems is under each of their states), needs-attention-first by default. **+ Add host** sits on the filter row.
5. A **host tile** shows the machine-type icon, name, state in words for problems, the hardware line (model, CPU, cores, memory), OS, CPU, memory and fullest-disk meters, the temperature of its worst or else hottest sensor, and a chip for an update that is available or goes on. Problem tiles are tinted and give the reason. The **table** adds address, agent version, uptime and last seen.
6. The **Overview** has a hosts count card by state (each count links to Hosts filtered to it), **Needs attention** (every host or meter condition at warning or worse, worst first, each linking to its host), and **Hot spots** (highest CPU over the last 5 minutes, fullest disk, hottest sensor, each with its host chip). With no hosts it shows one line and **+ Add host**.
7. The **host page** header shows icon, name, state, hardware, OS, address, agent version and uptime. Each condition about the connection at warning or worse gets a banner with its fix where there is one (**Issue new token** for token expired, **Retry** for update failed). The section list has **System → Overview** and **Host → Settings**.
8. **Update agent** is a header action, enabled while an update is available and otherwise disabled with the reason as a tooltip. It confirms in a dialog (current → target version), then the header shows progress live, and a failure shows its reason with **Retry**.
9. The **host Overview** has the range picker, charts, detail on demand, shared crosshair and summary strip from Decisions, each chart bound to the metrics history query. Lines and bands break where data is missing (see Decisions), also between history and the first live sample. 1 h appends live samples and refetches every 5 minutes; the longer ranges refetch every minute.
10. **Grouped temperatures:** sensors are grouped as CPU, storage, network and board by their reported names, using one mapping table tested against fixture sensor names from Linux. Windows machines send none (`m1/metrics-collection`), so their page has no temperature chart. Each group shows its hottest sensor; expanding shows each sensor with its high and critical lines. Unknown sensors go to board.
11. **Host Settings** edits display name, address (a hostname or an IP address), port, chip color and icon (best guess or an override) in place with the Save/Discard bar, and has **Issue new token**, which confirms first, then shows the new bundle once in the same banner as Add host.
12. **Add host** follows the flow in Decisions, including the prompt before leaving while the bundle shows, and the banner naming a missing setting with a link to it. While waiting, the banner shows the time left on the token. At expiry it changes in place, live, to "Token expired" with **Issue new token** (no confirmation, since the old token is already dead), which shows the new bundle in the same banner and says the previous one won't work.

### End-to-end

13. Playwright, in Chromium and Firefox, against a hub and an agent built from this repo, the agent with made-up metrics: add a host, copy its bundle, start the agent with the bundle's values, and watch the page go waiting for agent → up, never red in between (enrolled may be too short to see); the host's charts fill in; stopping the agent turns it red on Hosts, the Overview and its page within 15 seconds. Every screen passes axe-core, and screenshot baselines cover a fleet fixture with one host in each state.

## Out of scope

- Zones, Settings and the modules UI ([m1/settings-screens](settings-screens.md)).
- Fleet graphs and recent events on the Overview (M3), alerts and paused hosts (M3), Services and Updates sections (M7), the terminal, Reboot and Pause actions.
- Custom host images (after M2), editable thresholds (M3 alert rules), deleting machines (M2).
