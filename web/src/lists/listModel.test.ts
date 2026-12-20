import { beforeEach, describe, expect, it } from "vitest";

import {
  AttentionSortKey,
  countByState,
  defaultPreferences,
  filterRows,
  type ListRow,
  loadPreferences,
  pageOf,
  savePreferences,
  sortRows,
} from "./listModel";

function row(id: string, state: ListRow["state"], values: Record<string, string> = {}): ListRow {
  return { id, name: id, state, values };
}

function ids(rows: ListRow[]): string[] {
  const found: string[] = [];
  for (const item of rows) found.push(item.id);
  return found;
}

const mixed = [
  row("healthy-b", "healthy"),
  row("off-a", "off"),
  row("warning-a", "warning"),
  row("down-a", "down"),
  row("healthy-a", "healthy"),
  row("critical-a", "critical"),
];

// AC-4: default order is needs-attention-first; deliberately-off rows sort last.
describe("sortRows", () => {
  it("puts the worst state first, deliberately-off last, and sorts by name within a state", () => {
    expect(ids(sortRows(mixed, AttentionSortKey, "ascending"))).toEqual([
      "down-a",
      "critical-a",
      "warning-a",
      "healthy-a",
      "healthy-b",
      "off-a",
    ]);
  });

  it("sorts by a column in the chosen direction, numbers naturally", () => {
    const rows = [
      row("a", "healthy", { load: "9%" }),
      row("b", "down", { load: "10%" }),
      row("c", "healthy", { load: "2%" }),
    ];

    expect(ids(sortRows(rows, "load", "ascending"))).toEqual(["c", "a", "b"]);
    expect(ids(sortRows(rows, "load", "descending"))).toEqual(["b", "a", "c"]);
  });

  // m1/host-screens, "Both screens" and "Hosts (f1)".
  it("puts what is in progress after the problems and before what is healthy", () => {
    const rows = [...mixed, row("informational-a", "informational")];
    expect(ids(sortRows(rows, AttentionSortKey, "ascending")).slice(2, 5)).toEqual([
      "warning-a",
      "informational-a",
      "healthy-a",
    ]);
  });

  it("sorts by a row's values where it has them, with none last in both directions", () => {
    const uptimes: [id: string, text: string, seconds: number | undefined][] = [
      ["a", "2 days", 172_800],
      ["b", "3 h", 10_800],
      ["c", "—", undefined],
      ["d", "40 min", 2_400],
    ];
    const rows: ListRow[] = [];
    for (const [id, uptime, seconds] of uptimes)
      rows.push({ ...row(id, "healthy", { uptime }), sortValues: { uptime: seconds } });

    expect(ids(sortRows(rows, "uptime", "ascending"))).toEqual(["d", "b", "a", "c"]);
    expect(ids(sortRows(rows, "uptime", "descending"))).toEqual(["a", "b", "d", "c"]);
  });

  it("does not change the rows it is given", () => {
    const before = ids(mixed);
    sortRows(mixed, AttentionSortKey, "ascending");
    expect(ids(mixed)).toEqual(before);
  });
});

// AC-4: the summary strip's counts by state; search and filter chips.
describe("countByState and filterRows", () => {
  it("counts every state, including zero", () => {
    expect(countByState(mixed)).toEqual({
      down: 1,
      critical: 1,
      warning: 1,
      informational: 0,
      healthy: 2,
      off: 1,
    });
  });

  it("searches names, reasons and cells, ignoring case", () => {
    const rows = [
      row("alpha", "healthy", { kind: "Router" }),
      { ...row("beta", "down"), reason: "No heartbeat" },
      row("gamma", "healthy"),
    ];

    expect(ids(filterRows(rows, "ROUTER", {}))).toEqual(["alpha"]);
    expect(ids(filterRows(rows, " heartbeat ", {}))).toEqual(["beta"]);
    expect(ids(filterRows(rows, "", {}))).toEqual(["alpha", "beta", "gamma"]);
  });

  it("keeps only the chosen states", () => {
    expect(ids(filterRows(mixed, "", { status: ["down", "off"] }))).toEqual(["off-a", "down-a"]);
  });

  // m1/host-screens, "Hosts (f1)": a row with problems of several states.
  it("counts and finds a row under each of its states, once, and orders it by its own", () => {
    const rows: ListRow[] = [
      row("warning-a", "warning"),
      { ...row("critical-a", "critical"), furtherStates: ["critical", "warning", "warning"] },
      { ...row("healthy-a", "healthy"), furtherStates: [] },
    ];

    expect(countByState(rows)).toMatchObject({ down: 0, critical: 1, warning: 2, healthy: 1 });
    expect(ids(filterRows(rows, "", { status: ["critical"] }))).toEqual(["critical-a"]);
    const both = filterRows(rows, "", { status: ["critical", "warning"] });
    expect(ids(both)).toEqual(["warning-a", "critical-a"]);
    const warnings = filterRows(rows, "", { status: ["warning"] });
    expect(ids(sortRows(warnings, AttentionSortKey, "ascending"))).toEqual([
      "critical-a",
      "warning-a",
    ]);
  });
});

// m1/host-screens, "Hosts (f1)": what the list pattern gained.
describe("filterRows with filters and search text of the list's own", () => {
  const rows: ListRow[] = [
    { ...row("a", "down"), filterValues: { platform: "linux" } },
    { ...row("b", "healthy"), filterValues: { platform: "linux" } },
    { ...row("c", "down"), filterValues: { platform: "windows" } },
    row("d", "down"),
  ];

  it("keeps rows with one of the values chosen of every filter that has a choice", () => {
    expect(ids(filterRows(rows, "", { platform: ["linux"] }))).toEqual(["a", "b"]);
    expect(ids(filterRows(rows, "", { platform: ["linux"], status: ["down"] }))).toEqual(["a"]);
    expect(ids(filterRows(rows, "", { platform: ["linux", "windows"], status: [] }))).toEqual([
      "a",
      "b",
      "c",
    ]);
  });

  it("searches only the search text of a row that has one", () => {
    const worded = [{ ...row("a", "down", { kind: "Router" }), searchText: "a\n192.0.2.1" }];
    expect(ids(filterRows(worded, "192.0", {}))).toEqual(["a"]);
    expect(ids(filterRows(worded, "router", {}))).toEqual([]);
  });
});

// AC-4: paging "1–20 of 23".
describe("pageOf", () => {
  const rows = Array.from({ length: 23 }, (_, position) => row(`r${String(position)}`, "healthy"));

  it("reports the shown range and total", () => {
    const first = pageOf(rows, 1, 20);
    expect([first.firstShown, first.lastShown, first.total, first.pageCount]).toEqual([
      1, 20, 23, 2,
    ]);
    expect(first.rows).toHaveLength(20);

    const second = pageOf(rows, 2, 20);
    expect([second.firstShown, second.lastShown]).toEqual([21, 23]);
    expect(second.rows).toHaveLength(3);
  });

  it("clamps the page when the rows shrink, so a page is never empty", () => {
    const fewer = pageOf(rows.slice(0, 15), 2, 20);
    expect([fewer.page, fewer.firstShown, fewer.lastShown, fewer.total]).toEqual([1, 1, 15, 15]);
    expect(fewer.rows).toHaveLength(15);

    const past = pageOf(rows, 9, 20);
    expect([past.page, past.firstShown, past.lastShown]).toEqual([2, 21, 23]);
    expect(pageOf(rows, 0, 20).page).toBe(1);
  });

  it("handles no rows", () => {
    const empty = pageOf([], 1, 20);
    expect([empty.firstShown, empty.lastShown, empty.total, empty.pageCount]).toEqual([0, 0, 0, 1]);
  });
});

// AC-4: choices are remembered per list, in the browser.
describe("preferences", () => {
  beforeEach(() => {
    localStorage.clear();
  });

  it("starts from the defaults", () => {
    expect(loadPreferences("hosts", ["kind"])).toEqual(defaultPreferences);
  });

  it("remembers choices per list", () => {
    savePreferences("hosts", {
      ...defaultPreferences,
      layout: "tiles",
      pageSize: 50,
      hiddenColumns: new Set(["kind"]),
      textWrapped: true,
    });

    expect(loadPreferences("hosts", ["kind"]).layout).toBe("tiles");
    expect(loadPreferences("hosts", ["kind"]).pageSize).toBe(50);
    expect(loadPreferences("hosts", ["kind"]).hiddenColumns).toEqual(new Set(["kind"]));
    expect(loadPreferences("hosts", ["kind"]).textWrapped).toBe(true);
    expect(loadPreferences("projects", ["kind"])).toEqual(defaultPreferences);
  });

  it("starts from the list's own layout until one is chosen", () => {
    expect(loadPreferences("hosts", [], "tiles").layout).toBe("tiles");
    savePreferences("hosts", { ...defaultPreferences, layout: "table" });
    expect(loadPreferences("hosts", [], "tiles").layout).toBe("table");
  });

  it("distrusts what storage holds", () => {
    localStorage.setItem(
      "elohim.list.hosts",
      JSON.stringify({
        layout: "grid",
        sortKey: "gone",
        sortDirection: 3,
        pageSize: 7,
        hiddenColumns: ["gone", 5, "kind"],
      }),
    );

    const loaded = loadPreferences("hosts", ["kind"]);
    expect(loaded.layout).toBe("table");
    expect(loaded.sortKey).toBe(AttentionSortKey);
    expect(loaded.sortDirection).toBe("ascending");
    expect(loaded.pageSize).toBe(20);
    expect(loaded.hiddenColumns).toEqual(new Set(["kind"]));
  });

  it("falls back to the defaults on corrupt JSON", () => {
    localStorage.setItem("elohim.list.hosts", "{not json");

    expect(loadPreferences("hosts", [])).toEqual(defaultPreferences);
  });
});
