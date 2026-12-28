# Elohim UI style guide

The rules every Elohim screen follows, whatever the feature. They're written so a new screen can be designed from them without a mockup.

- **What a specific screen shows** (Hosts, Docker, Proxy and so on) is in ARCHITECTURE.md §12, Screens.
- **How the UI is built** (embedded SPA, API contract, stack) is in ARCHITECTURE.md §12.

**Status: draft.** It comes from the first mockup round (desktop, dark theme). Visual details (palette, type, spacing, corners, elevation) were settled in the visual style pass (§6); components are built on Reka UI (ARCHITECTURE §17, Q11). Phone layouts get their own mockup pass.

The rules apply to first- and third-party modules alike. Modules don't ship UI code; they declare panels from the core-owned panel catalog (ARCHITECTURE.md §8). So the catalog's components enforce these rules, rather than each module having to follow them.

## 1. Principles

- **Configure once, apply everywhere.** A setting that applies to many machines is defined once and pushed to them, never configured machine by machine.
- **Fleet-wide first.** Each feature has one fleet-wide screen in the main nav. The machine is a filter there, not a place you navigate to.
  - When the same view appears inside one machine's page, it's pre-filtered to that machine. The scope is fixed (no removable filter chip): a line says what's shown and links to the fleet-wide view.
- **Quiet when healthy, loud when not.** A calm screen means nothing needs you. Problems are tinted, named in words, explained in one line and sorted first.
- **One dashboard.** Only the landing page is a dashboard. Every other section opens straight on its list, and the list's summary strip carries the counts a dashboard would show.
- **Native terminology.** Use each technology's own terms, not invented umbrella words. In Docker, a compose project is a *project*, not a "stack".
- **Consistency over cleverness.** Navigation, lists and editing each have one pattern. A new screen reuses them instead of inventing its own.

## 2. Color

| Meaning | Color | Notes |
|---|---|---|
| Down / unreachable | Red | The worst state. |
| Critical | Orange (amber) | |
| Warning | Yellow | |
| Healthy | Green | Usually just a small dot; healthy things stay quiet. |
| Informational (waiting for its agent, being updated) | Grey | Neither healthy nor a problem: a grey dot, no tint, said in its own words. Sorts after warning. |
| Deliberately off (a paused host, a disabled module) | Grey | |
| Links and primary actions | Blue | Reserved: nothing else is blue, so blue always means "clickable". |
| Exposed zone (faces the internet) | Purple | Reserved: only the zone chip of a zone marked exposed. Not a health state. |

- **Status colors mean health and nothing else.** Health includes Elohim's own view: a panel that can't load is in Warning (§5). No label, tag, chip or decoration uses a status hue or blue. The only exceptions are destructive buttons and field validation errors (below), both in Down red, both meaning "something is wrong or irreversible", and a wait after too many failed attempts to sign in, set the hub up or change the password, in Warning (§5).
- **A count that links** keeps its status color on the number, and the word beside it is the blue link.
- **Color is never the only signal.** The state is always written in words too.
- **Intensity carries meaning:**
  - **vivid** is status, blue and exposed purple, each with one reserved meaning;
  - **pastel** is identity (hosts);
  - **dusty** (mid-lightness, greyed-down) is chart categories;
  - **grey** is structure and healthy data.
- **Identity colors** (e.g. a user-picked color per machine) are pastels, from a palette with no status hues and no blue. They appear only on reference chips (■ name) where other objects point at that thing, to group rows at a glance. They never appear on the thing's own page, where color means status, except in the picker that sets the color: chips named by their color.
- **Zone chips are grey,** except a zone marked exposed, whose chip is purple: solid `#bc8cff` as text, tint `#302c3d`, border `#5d4b7a`. Users don't pick zone colors. Purple appears nowhere else: not in charts, tiles or tints beyond the chip.
- **Destructive buttons** (Delete, Prune) are neutral buttons with Down-red text (`#ff5f56`). The button's label always says what it does.
- **Field validation errors** use Down red: the field's border turns `#ff5f56`, and a message under it in `#ff5f56` with a ⚠ icon says what's wrong and how to fix it. The words carry the meaning; color is only the cue. The field gets `aria-invalid` and is tied to its message with `aria-describedby`.
- **Informational chips are grey,** with an icon where it helps (e.g. ↑ Update for pending updates). Something to know about isn't a health state.
- **The logo is monochrome,** so blue stays reserved for clickable things. Direction: the cube from Metatron's cube (a hexagon with its inner cube lines), drawn in a circle. It's a placeholder until the logo gets its own design pass.

### Status palette

Each status has three tokens:
- **Solid:** the dot, tag, state word, reason line, meter fill, threshold line and nav badge.
- **Tint:** the problem-row and tile background.
- **Border:** the problem-row and tile border.

| Status | Solid | Tint | Border |
|---|---|---|---|
| Down | `#ff5f56` | `#3b272a` | `#9d444b` |
| Critical | `#f0883e` | `#302724` | `#6c4731` |
| Warning | `#e3b341` | `#2b2824` | `#5b4d31` |
| Healthy | `#3fb950` | — | — |
| Deliberately off | `text-secondary` | — | — |

- **Tints get stronger with severity,** so a Down row is noticed before a Critical one. The Down tint leans slightly crimson, away from Critical's orange.
- **Text on a solid** (tags, badges) is the `page` grey.
- Every solid passes 4.5:1 as text on its own tint and on a card.

### Blue

One hue (261°) in two shades: a deeper one for filled controls, a lighter one for text, so links read as bright as the body text around them.

| Use | Color | Hover |
|---|---|---|
| Fill: primary buttons, switched-on toggles, focus rings, selection | `#4c8dff` | `#6ea2ff` |
| Text: links, text buttons | `#6ea2ff` | `#9cc0ff` |

Text on the fill uses the `page` grey (5.9:1). Link text passes 4.5:1 on every surface (6.8:1 on a card).

### Diffs

Diffs use greyed-down versions of red and green, not the status colors: a diff isn't status, and stays clearly apart from a problem row beside it. Each line keeps its − or + prefix.

| Line | Text | Background |
|---|---|---|
| Removed | `#d49a99` | `#302b2d` |
| Added | `#97b591` | `#292e2c` |

### Identity palette

Eight pastels, alternating two lightness levels so neighbors stay apart. They sit in the two hue ranges that no status color or blue uses: teal to aqua, and violet to pink. The default order goes down the left column, then the right one.

| Name | Value | | Name | Value |
|---|---|---|---|---|
| Aqua | `#6ce6f2` | | Orchid | `#e9befe` |
| Violet | `#b3a1fd` | | Mint | `#8fefc4` |
| Pink | `#feb1c8` | | Magenta | `#ea97da` |
| Teal | `#52cbbc` | | Periwinkle | `#c6d3fe` |

- **Colors can repeat.** The name is always beside the chip, so a shared color still reads. Hosts that belong together (two piholes) can share on purpose.
- **A new host gets the least-used color,** the first in default order on a tie. The user can change it.

### Meters and charts

- **Meters are grey while healthy.** Past a threshold they take the status color, with the state in words beside the number.
- **Chart colors follow what the series are:**

| Series | Color |
|---|---|
| One series | Light grey |
| A pair (in/out, read/write) | One grey, mirrored around the axis; by label (one per interface or disk), each label has one dusty color on both sides |
| Parts of a whole (memory used / cache / free) | Stacked areas in grey shades, in order, each fill clearly apart from the next |
| Hosts | Each host's identity color |
| Other categories (sensor groups, containers, interfaces) | The dusty palette in a fixed order; at most 5, the rest as "Other" in grey, whose label says whether it is their sum, average or highest |
| Thresholds | The status color, dashed |

- **Every colored series has a direct label** at its line's end, not only a legend.
- **Axis steps are round in the unit shown:** bytes step in KiB, MiB or GiB (5, 10, 15 GiB), never in decimal steps relabeled.
- **A value never wraps away from its unit,** and a range stays on one line.
- **Series never change color.** A line past a threshold keeps its own color; the dashed threshold line and a value label at the peak show the breach. Two lines past a threshold together stay distinguishable.

#### Dusty palette

Five earth tones after the banded rock of a painted desert, in default order. They're greyed down enough not to read as status or blue, and all pass 3:1 on a card.

| Name | Hex |
|---|---|
| Oxblood | `#9b6269` |
| Mesa | `#889aae` |
| Lavender | `#9982a4` |
| Sandstone | `#c0ae95` |
| Scrub | `#808b71` |

## 3. Navigation

- **Main nav:** an icon rail on the left, with tooltips and labels that can expand. A nav item can carry a badge for things that need attention.
- **The user's account** is a person icon at the bottom of the rail, with the name and role beside it when the rail is expanded. It opens a menu with the name, the role, "Your account" and "Sign out". "Your account" is a page of its own, not a part of Settings, which is about the hub.
- **Sub-navigation:** any page with sub-pages uses a **vertical section list** on the left of the content, never top tabs.
  - Sections can sit in groups under small headings. The catalog defines the groups; modules don't.
  - A section can carry a badge in the status colors: orange for critical, yellow for warning, grey for plain counts.
  - On a phone the list becomes a dropdown.
  - Use the list even for a page that starts with two sections. Pages grow, and the pattern stays the same.
- **Breadcrumbs** on every object page: section / list / object.
- **Command palette** (Ctrl+K) to jump anywhere.

## 4. Lists

Every list has the same parts, top to bottom:

1. **Summary strip:** counts by state.
2. **Search** and **filter chips** ("+ Status"). Applied filters show as chips that can be removed.
3. **Toolbar** at the right of the same row, adapting to the layout (modeled on Arcane):
   - **Paging:** "1–20 of 23" with previous / next.
   - **Layout toggle:** table and tile icons side by side. A tile shows the row's name as its title and the visible fields as label/value pairs; a list of things with vital signs may have a tile of its own, with meters (hosts). The choice is remembered per user, per list.
     - **Both layouts** for lists of things you manage, each with a state and a few vital signs: hosts, projects, containers, certificates.
     - **Table only** for long lists of uniform records read line by line: services, packages, audit entries, alert history. These have no toggle and no Sort by menu.
     - **Logs aren't a list.** They're a log stream: monospace, newest last, filters, live-tail toggle, opened pre-filled.
   - **Sort by** menu (field, then ascending / descending), **tiles only**. A table sorts by its column headers instead.
   - **View** menu: rows per page, plus **Columns** in a table (and Wrap text) or **Show on tiles** for tiles. Choices are remembered per user, per list.
   - Sorting defaults to **Needs attention first** in both layouts. Lists of records over time (audit, history) default to **newest first** instead.
4. The list itself.

**A list can open pre-filtered** when that's what you almost always want (e.g. only what still needs you). The filter shows as an applied chip you can remove, never as a hidden default.

**Row actions** are one short button in the last column, named for what it does in that row's state (e.g. Acknowledge while something is firing, Dismiss once it's resolved).

**Actions belong to the list they act on.** A create button ("+ New …") or bulk action (Prune) sits at the right end of its own list's filter row or summary bar, never in the page header, even on a page with only one list.

Problem rows and tiles:
- are tinted in their status color on every cell (a tile's icon included);
- say their state in words instead of a dot;
- give the reason in one line. In a table that line is the row's second one: it runs across all columns but the name, which spans both lines;
- sort first.

**A list of things without health** (zones) leaves out what is about it: no summary strip, State column or Status filter, and it's sorted by name.

Deliberately-off items are grey, show why and since when instead of live data, sort last and are counted separately in the summary strip. A forgotten item stays visible without alerting.

## 5. Pages, creating and editing

- **Every object, however small, has one full page** where it's both viewed and edited. Creating opens the same page empty. There are no modal forms. *(Revisit after real use.)*
- **No slide-out panels for management.** A slide-out is at most a quick peek.
- **Object page header:** icon, name and state, then the key facts in one line, then one-shot actions at the right.
- **Edits happen in place:**
  - A sticky **Save / Discard** bar appears once something changes.
  - Leaving with unsaved changes asks first.
  - Validation shows inline, next to the field, in Down red (§2).
  - A field that holds a list is a text field of several lines, one entry on each. Left empty, it's an empty list, never the default: a button under it, "Use the default", fills that in, and is disabled while the field shows it.
- **A switch takes effect at once; fields and checkboxes wait for Save.** So something that waits for Save is never drawn as a switch.
- **Changes pushed to machines get a review step** before Apply: a diff of what changes and which machines it reaches.
- **Dialogs are only for confirmations and one-shot actions** (delete, restart, rename). The dialog of a one-shot action may ask for a code from the authenticator app, as restoring the hub does.
- **Actions that don't apply are shown disabled, with the reason as a tooltip,** rather than hidden.
- **What the user's role doesn't allow is disabled too, with the role as the reason** ("Your role, Viewer, doesn't allow this."), before any other reason.
  - A link to a page that creates something becomes a disabled button. That page, opened by its address, says why in place of its form.
  - A form shows the stored values, disabled but not dimmed beyond reading, with the reason in one line above.
  - Navigation, reading and the user's own account stay the same.
- **Problems on a page get a banner at the top** with the fix action in it (e.g. Retry now). The notice after a restore of the hub has several things to say, so it has a heading and a paragraph for each. It's a Warning while any host needs something, and grey after that.
- **A panel or list that fails to load** shows its message in the Warning tint, border and text, with a ⚠ icon, the reason, and Retry. It's Elohim's view that's impaired, not a confirmed outage, so it's never Down; if the host itself is down, its own Down status says so.
- **Show what's nearby when it's needed.** An editor shows the reference data it needs alongside, with click-to-insert, so you never leave to look something up.
- **Live data opens pre-filled.** Logs and streams show recent history at once; live tail is a toggle, and nothing waits for you to press "stream".
- **Module settings are catalog forms** rendered from the module's config schema.
- **No toggles for things that should just work.** If an option is always right, it's automatic, not a setting.
- **Risky options are off by default** and say plainly what turning them on means.

### Pages outside the app shell

Setup, sign-in and its steps, "Connecting to the hub…" and "The hub isn't available" show in place of the app shell while nobody is signed in, or the app can't tell. So do the recovery codes of a second factor that was set up while signing in, until Continue. "The hub is restarting…" covers the app shell in the same way while a restored hub starts again.

- **They share one layout:** a strip on the left with the logo and the name, in the rail's color, and the title and form beside it, 280px wide. Below 768px the strip is a bar above them.
- **The address stays the one that was opened,** and that page shows once the user is in. The browser tab doesn't name it.
- **While the app waits for the hub's first answer,** nothing shows, and after a second "Connecting to the hub…". A page that the browser brings back from its memory is hidden in the same way until the hub has said who is signed in. If it's the same user, the page shows again as it was.
- **These are forms with their own button,** not a Save bar, and so is changing the password on the user's account page. The button stays enabled while an attempt has to wait. Only one is sent at a time.
- **A hint says from the start what a password must be.** An error shows only after submitting, next to its field, in Down red (§2). What isn't about a field, such as a wait or a hub that can't be reached, shows above the button in the Warning text color with a ⚠ icon.
- **The focus** is on the first field, or on the title of a page that has something to read or scan before it, after an error on the field it's about, and after signing in on the page's heading. Why the page shows is a line above the form, which screen readers also announce.

## 6. Visual style

- **One look, at mockup v1's density:** 13px table text, 12px secondary text.
  - *Zones as the layout* was dropped: it conflicts with **Fleet-wide first**, where the zone is a filter and a chip, not a place you go.
  - A denser *ops-console* look wasn't needed: v1 is already dense.
- **Dark by default,** with generous contrast (text at least 4.5:1).
- **Type:** Roboto for the UI and Roboto Mono for code, logs, IDs and diffs (see Type below).
- **Cards** for grouped content, **chips** for labels, **badges** for counts.
- **Icons:** simple line icons, no emoji. An object's icon shows its kind (e.g. the machine type).
  - **Machine-type icons may be vendor marks** (Raspberry Pi, Windows, TrueNAS), always monochrome in the icon grey, like [Simple Icons](https://simpleicons.org). Never in brand colors: they'd collide with blue and the status hues. Each vendor's trademark rules still apply.
- **A QR code is dark on light in every theme** (`text` as the background, `page` for the modules): some apps can't scan a light one on dark.
- **Touch targets:** decided in the phone pass, on a real phone. Desktop controls are 36px tall in mockup v1, short of 44px.

### Neutrals

Neutral grey, with no cool or warm cast. Every grey in the UI is one of these.

| Token | Value | Used for |
|---|---|---|
| `rail` | `#0c0d10` | Main nav rail |
| `page` | `#111214` | Page background |
| `inset` | `#151619` | Section list, table header |
| `card` | `#1a1b1e` | Cards, tiles, inputs |
| `hover` | `#1f2023` | Row and item hover |
| `selected` | `#252629` | Current nav item, selected segment |
| `divider` | `#28292c` | Lines between rows |
| `border` | `#303134` | Card and control borders |
| `border-strong` | `#434447` | Hovered card, emphasized border |
| `text` | `#ebecef` | Headings and primary text |
| `text-2` | `#cfd0d3` | Table cells, body text inside cards |
| `text-secondary` | `#96979a` | Labels, metadata, icon buttons (5.9:1 on `card`, 5.2:1 on `selected`) |

There's no fainter text grey: anything quieter than `text-secondary` would fail 4.5:1.

### Type

Roboto and Roboto Mono, from one superfamily. Six sizes, three weights.

| Size / line height | Weight | Used for |
|---|---|---|
| 26 / 32px | 600 | Metric numbers (host CPU, overview counts) |
| 20 / 26px | 600 | Page titles, list and object pages alike |
| 15 / 20px | 600 | Card and section headings |
| 13 / 18px | 400, 500 | Body text everywhere: tables, cards, forms |
| 12 / 16px | 400, 500 | Secondary text, chips, labels, column headers; Roboto Mono for code |
| 11 / 14px | 500 | Badge counts; section-list group headings (uppercase, 0.06em tracking) |

- **Weights:** 400 for text; 500 for names and column headers; 600 for headings and metric numbers. Nothing bolder.
- **Uppercase** only for section-list group headings.
- **Numbers use tabular figures** (`font-variant-numeric: tabular-nums`), so columns line up and live values don't jitter.
- **Fonts ship with the app,** never from a font CDN. The security standard's CSP is `default-src 'self'`, and a CDN would see every page load. The files are small (a few woff2 files) and come from the hub like the rest of the UI.
- **Font stacks fall back to system fonts:** `Roboto, system-ui, sans-serif` and `'Roboto Mono', ui-monospace, monospace`, with `font-display: swap` so text never waits on a font.

### Spacing, corners and elevation

- **Spacing** is on a 4px grid, plus 2 and 6 for tight spots: 2, 4, 6, 8, 12, 16, 24, 32.

| Where | Value |
|---|---|
| Page padding | 24px |
| Gap between page sections | 24px |
| Card padding | 16px (12px on small tiles) |
| Gap between cards | 12px |
| Gap between related items in a row | 8px |
| Table cells | 12px × 12px (42px rows at 13px text, about mockup v1's density) |
| Control height | 36px |

- **Corners:**
  - 4px for chips and tags;
  - 6px for controls (buttons, inputs, filter chips, segments);
  - 8px for cards, tiles, menus and nav items;
  - fully round for badges, dots and meter bars.
- **Elevation:** surfaces are flat, separated by the neutral steps and borders. Only floating layers (menus, popovers, tooltips) get a shadow, and they all share one: `0 8px 24px rgba(0,0,0,.5)`.

## References

- **Mockup v1:** the "Elohim mockup v1" design canvas in claude.ai (owner-private).
- **Inspiration:** UniFi (single pane of glass), Arcane v3 (Docker projects), Beszel (host tiles). Nginx Proxy Manager is the counter-example for section dashboards.
