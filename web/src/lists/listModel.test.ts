import { beforeEach, describe, expect, it } from "vitest";

import {
  attentionSortKey,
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
    expect(ids(sortRows(mixed, attentionSortKey, "ascending"))).toEqual([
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

  it("does not change the rows it is given", () => {
    const before = ids(mixed);
    sortRows(mixed, attentionSortKey, "ascending");
    expect(ids(mixed)).toEqual(before);
  });
});

// AC-4: the summary strip's counts by state; search and filter chips.
describe("countByState and filterRows", () => {
  it("counts every state, including zero", () => {
    expect(countByState(mixed)).toEqual({ down: 1, critical: 1, warning: 1, healthy: 2, off: 1 });
  });

  it("searches names, reasons and cells, ignoring case", () => {
    const rows = [
      row("alpha", "healthy", { kind: "Router" }),
      { ...row("beta", "down"), reason: "No heartbeat" },
      row("gamma", "healthy"),
    ];

    expect(ids(filterRows(rows, "ROUTER", new Set()))).toEqual(["alpha"]);
    expect(ids(filterRows(rows, " heartbeat ", new Set()))).toEqual(["beta"]);
    expect(ids(filterRows(rows, "", new Set()))).toEqual(["alpha", "beta", "gamma"]);
  });

  it("keeps only the chosen states", () => {
    expect(ids(filterRows(mixed, "", new Set(["down", "off"])))).toEqual(["off-a", "down-a"]);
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
    expect(loaded.sortKey).toBe(attentionSortKey);
    expect(loaded.sortDirection).toBe("ascending");
    expect(loaded.pageSize).toBe(20);
    expect(loaded.hiddenColumns).toEqual(new Set(["kind"]));
  });

  it("falls back to the defaults on corrupt JSON", () => {
    localStorage.setItem("elohim.list.hosts", "{not json");

    expect(loadPreferences("hosts", [])).toEqual(defaultPreferences);
  });
});
