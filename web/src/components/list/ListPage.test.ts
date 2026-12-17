import { DOMWrapper, flushPromises, mount, type VueWrapper } from "@vue/test-utils";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { h, nextTick } from "vue";

import type { ListColumn, ListRow } from "../../lists/listModel";
import ListPage from "./ListPage.vue";

const Columns: ListColumn[] = [
  { key: "kind", label: "Kind" },
  { key: "load", label: "Load" },
];

const Rows: ListRow[] = [
  { id: "quiet", name: "quiet", state: "healthy", values: { kind: "Server", load: "5%" } },
  {
    id: "paused",
    name: "paused",
    state: "off",
    reason: "Paused since 3 March",
    values: { kind: "Router", load: "—" },
    actionLabel: "Resume",
  },
  {
    id: "broken",
    name: "broken",
    state: "down",
    reason: "No heartbeat for 12 minutes",
    values: { kind: "Server", load: "—" },
    actionLabel: "Investigate",
  },
  {
    id: "full",
    name: "full",
    state: "critical",
    reason: "Disk 96% full",
    values: { kind: "Server", load: "70%" },
  },
];

const Mounted: VueWrapper[] = [];

function mountList(overrides: Record<string, unknown> = {}) {
  const wrapper = mount(ListPage, {
    attachTo: document.body,
    props: {
      listId: "test",
      itemName: "hosts",
      columns: Columns,
      rows: Rows,
      emptyMessage: "No hosts yet.",
      ...overrides,
    },
  });
  Mounted.push(wrapper);
  return wrapper;
}

// The toolbar menus are popovers rendered into the body, outside the list's own element.
async function openMenu(label: string, position = 0): Promise<DOMWrapper<Element>> {
  const matching: HTMLButtonElement[] = [];
  for (const button of document.body.querySelectorAll("button"))
    if (button.textContent.trim() === label) matching.push(button);

  const button = matching[position];
  if (button === undefined) throw new Error(`no button "${label}"`);
  button.click();
  await flushPromises();
  const panel = document.body.querySelector(`[role=dialog][aria-label='${label}']`);
  if (panel === null) throw new Error(`menu "${label}" did not open`);
  return new DOMWrapper(panel);
}

function bodyRowNames(list: ReturnType<typeof mountList>): string[] {
  const names: string[] = [];
  for (const header of list.findAll("tbody th")) names.push(header.text());
  return names;
}

describe("ListPage", () => {
  beforeEach(() => {
    localStorage.clear();
  });

  afterEach(() => {
    for (const wrapper of Mounted) wrapper.unmount();
    Mounted.length = 0;
    document.body.innerHTML = "";
  });

  // AC-4: summary strip.
  it("shows counts by state, with deliberately-off counted separately", () => {
    const summary = mountList().get("ul[aria-label=Summary]").text();

    expect(summary).toContain("1Down");
    expect(summary).toContain("1Critical");
    expect(summary).toContain("0Warning");
    expect(summary).toContain("1Healthy");
    expect(summary).toContain("1Deliberately off");
  });

  // AC-4: needs-attention-first by default; problems tinted with words and a reason; off grey and last.
  it("orders needs-attention-first, with problem rows tinted, worded and explained", () => {
    const list = mountList();

    expect(bodyRowNames(list)).toEqual(["broken", "full", "quiet", "paused"]);
    const brokenRow = list.findAll("tbody tr")[0];
    expect(brokenRow?.classes()).toContain("bg-down-tint");
    expect(brokenRow?.text()).toContain("Down");
    expect(brokenRow?.text()).toContain("No heartbeat for 12 minutes");
    const pausedRow = list.findAll("tbody tr")[3];
    expect(pausedRow?.classes()).not.toContain("bg-down-tint");
    expect(pausedRow?.text()).toContain("Paused since 3 March");
    expect(pausedRow?.find("td .text-text-secondary").exists()).toBe(true);
  });

  // AC-4: a problem row keeps its tint on hover; other rows take the hover step and the divider line.
  it("keeps a problem row's tint on hover and separates other rows with dividers", () => {
    const [problem, , healthy, off] = mountList().findAll("tbody tr");

    expect(problem?.classes()).toContain("bg-down-tint");
    expect(problem?.classes()).not.toContain("hover:bg-hover");
    expect(problem?.classes()).toContain("border-down-border");
    for (const plainRow of [healthy, off]) {
      expect(plainRow?.classes()).toContain("hover:bg-hover");
      expect(plainRow?.classes()).toContain("border-divider");
      expect(plainRow?.classes()).not.toContain("border-border");
    }
  });

  // AC-4: a healthy row is a quiet dot, with its word only for screen readers.
  it("shows healthy as a dot with a hidden word", () => {
    const healthyRow = mountList().findAll("tbody tr")[2];

    expect(healthyRow?.get(".sr-only").text()).toBe("Healthy");
    expect(healthyRow?.find(".bg-healthy").exists()).toBe(true);
  });

  // AC-4: search.
  it("searches rows", async () => {
    const list = mountList();
    await list.get("input[type=search]").setValue("router");

    expect(bodyRowNames(list)).toEqual(["paused"]);
  });

  // AC-4: filter chips can be added and removed.
  it("filters by status with a removable chip", async () => {
    const list = mountList();
    const statusMenu = await openMenu("Status");
    await statusMenu.findAll("input")[0]?.setValue(true);

    expect(bodyRowNames(list)).toEqual(["broken"]);
    const chip = list.get("button[aria-label='Remove filter Status: Down']");
    await chip.trigger("click");
    expect(bodyRowNames(list)).toHaveLength(4);
  });

  it("says when nothing matches and offers to clear the filters", async () => {
    const list = mountList();
    await list.get("input[type=search]").setValue("zzz");

    expect(list.text()).toContain("No hosts match.");
    await list.get("button.text-link").trigger("click");
    expect(bodyRowNames(list)).toHaveLength(4);
  });

  // AC-4: paging.
  it("pages with '1–20 of 23'", async () => {
    const many: ListRow[] = [];
    for (let position = 0; position < 23; position += 1) {
      many.push({
        id: `r${String(position)}`,
        name: `r${String(position).padStart(2, "0")}`,
        state: "healthy",
        values: {},
      });
    }
    const list = mountList({ rows: many });

    expect(list.text()).toContain("1–20 of 23");
    expect(list.get("button[aria-label='Previous page']").attributes("disabled")).toBeDefined();
    await list.get("button[aria-label='Next page']").trigger("click");
    expect(list.text()).toContain("21–23 of 23");
    expect(list.get("button[aria-label='Next page']").attributes("disabled")).toBeDefined();
  });

  // AC-4: table/tile toggle remembered per list; Sort by on tiles only.
  it("toggles to tiles, shows Sort by only there, and remembers the choice", async () => {
    const list = mountList();
    expect(list.text()).not.toContain("Sort by");

    await list.get("button[aria-label='Tile layout']").trigger("click");
    await nextTick();
    expect(list.find("table").exists()).toBe(false);
    expect(list.findAll("li h2").map((title) => title.text())).toEqual([
      "broken",
      "full",
      "quiet",
      "paused",
    ]);
    expect(list.text()).toContain("Sort by");
    expect(list.get("button[aria-label='Tile layout']").attributes("aria-pressed")).toBe("true");

    const remembered = mountList();
    expect(remembered.find("table").exists()).toBe(false);
    const otherList = mountList({ listId: "other" });
    expect(otherList.find("table").exists()).toBe(true);
  });

  // AC-4: problem tiles are tinted, icon included, and say their state and reason.
  it("tints problem tiles and their icon", async () => {
    const list = mountList();
    await list.get("button[aria-label='Tile layout']").trigger("click");
    const brokenTile = list.findAll("li.rounded-card")[0];

    expect(brokenTile?.classes()).toContain("bg-down-tint");
    expect(brokenTile?.find("span.bg-down-tint").exists()).toBe(true);
    expect(brokenTile?.text()).toContain("Down");
    expect(brokenTile?.text()).toContain("No heartbeat for 12 minutes");
  });

  it("sorts tiles by a chosen field", async () => {
    const list = mountList();
    await list.get("button[aria-label='Tile layout']").trigger("click");
    const sortMenu = await openMenu("Sort by");
    await sortMenu.findAll("input[type=radio]")[1]?.setValue(true);
    await sortMenu.get("input[value=descending]").setValue(true);

    expect(list.findAll("li h2").map((title) => title.text())).toEqual([
      "quiet",
      "paused",
      "full",
      "broken",
    ]);
  });

  // AC-4: table headers sort; State restores needs-attention-first.
  it("sorts a table by its headers and back by State", async () => {
    const list = mountList();
    await list.findAll("thead button")[0]?.trigger("click");
    expect(bodyRowNames(list)).toEqual(["broken", "full", "paused", "quiet"]);
    expect(list.findAll("thead th")[0]?.attributes("aria-sort")).toBe("ascending");

    await list.findAll("thead button")[0]?.trigger("click");
    expect(bodyRowNames(list)).toEqual(["quiet", "paused", "full", "broken"]);

    await list.findAll("thead button")[1]?.trigger("click");
    expect(bodyRowNames(list)).toEqual(["broken", "full", "quiet", "paused"]);
  });

  // AC-4: View menu hides columns.
  it("hides a column from the View menu", async () => {
    const list = mountList();
    const viewMenu = await openMenu("View");
    await viewMenu.findAll("input[type=checkbox]")[0]?.setValue(false);

    const headers: string[] = [];
    for (const header of list.findAll("thead th")) headers.push(header.text());
    expect(headers).not.toContain("Kind");
    expect(headers).toContain("Load");
  });

  // AC-4: Wrap text is a table option in the View menu, remembered per list.
  it("wraps table text from the View menu, only for tables, and remembers it", async () => {
    const list = mountList();
    expect(list.get("table").classes()).toContain("whitespace-nowrap");

    const viewMenu = await openMenu("View");
    const checkboxes = viewMenu.findAll("input[type=checkbox]");
    await checkboxes[checkboxes.length - 1]?.setValue(true);
    expect(list.get("table").classes()).not.toContain("whitespace-nowrap");
    expect(viewMenu.text()).toContain("Wrap text");
    expect(JSON.parse(localStorage.getItem("elohim.list.test") ?? "{}")).toMatchObject({
      textWrapped: true,
    });

    document.body.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    await flushPromises();
    await list.get("button[aria-label='Tile layout']").trigger("click");
    const tilesViewMenu = await openMenu("View");
    expect(tilesViewMenu.text()).not.toContain("Wrap text");
    expect(tilesViewMenu.text()).toContain("Show on tiles");
  });

  it("hides columns per layout and remembers them as lists of keys", async () => {
    const list = mountList();
    const viewMenu = await openMenu("View");
    await viewMenu.findAll("input[type=checkbox]")[1]?.setValue(false);

    expect(JSON.parse(localStorage.getItem("elohim.list.test") ?? "{}")).toMatchObject({
      hiddenColumns: ["load"],
      hiddenTileFields: [],
    });
    expect(list.findAll("thead th")).toHaveLength(4);
  });

  // AC-4: a new search, status filter or page size goes back to page 1, where the problems are.
  it("returns to page 1 when the search, a status filter or the page size changes", async () => {
    const many: ListRow[] = [];
    for (let position = 0; position < 23; position += 1) {
      many.push({
        id: `r${String(position)}`,
        name: `r${String(position).padStart(2, "0")}`,
        state: position === 22 ? "down" : "healthy",
        values: {},
      });
    }
    const list = mountList({ rows: many });
    const nextPage = () => list.get("button[aria-label='Next page']").trigger("click");

    await nextPage();
    expect(list.text()).toContain("21–23 of 23");
    await list.get("input[type=search]").setValue("r");
    expect(list.text()).toContain("1–20 of 23");

    await nextPage();
    const statusMenu = await openMenu("Status");
    await statusMenu.findAll("input")[3]?.setValue(true);
    expect(list.text()).toContain("1–20 of 22");

    await nextPage();
    document.body.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    await flushPromises();
    const viewMenu = await openMenu("View");
    await viewMenu.findAll("input[type=radio]")[0]?.setValue(true);
    expect(list.text()).toContain("1–10 of 22");
  });

  // AC-4: the page follows the rows, so shrinking rows never leave "21–15 of 15" over an empty table.
  it("stays on a page that exists when the rows shrink", async () => {
    const many: ListRow[] = [];
    for (let position = 0; position < 23; position += 1) {
      many.push({
        id: `r${String(position)}`,
        name: `r${String(position).padStart(2, "0")}`,
        state: "healthy",
        values: {},
      });
    }
    const list = mountList({ rows: many });
    await list.get("button[aria-label='Next page']").trigger("click");
    expect(list.text()).toContain("21–23 of 23");

    await list.setProps({ rows: many.slice(0, 15) });
    expect(list.text()).toContain("1–15 of 15");
    expect(list.findAll("tbody tr")).toHaveLength(15);
    expect(list.get("button[aria-label='Next page']").attributes("disabled")).toBeDefined();
  });

  it("names each list's radio groups apart, so two lists on a page don't share one", async () => {
    // Ids are only unique within one app, so both lists go in the same one.
    const properties = { itemName: "hosts", columns: Columns, rows: Rows, emptyMessage: "None." };
    Mounted.push(
      mount(
        {
          render: () => [
            h(ListPage, { ...properties, listId: "first" }),
            h(ListPage, { ...properties, listId: "second" }),
          ],
        },
        { attachTo: document.body },
      ),
    );
    const groupNames: string[][] = [];
    for (const position of [0, 1]) {
      const menu = await openMenu("View", position);
      const names: string[] = [];
      for (const radio of menu.element.querySelectorAll("input[type=radio]"))
        names.push(radio.getAttribute("name") ?? "");
      groupNames.push(names);
      document.body.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
      await flushPromises();
    }

    expect(groupNames[0]?.length).toBeGreaterThan(0);
    expect(groupNames[0]?.[0]).not.toBe(groupNames[1]?.[0]);
  });

  // AC-4: table-only lists have no toggle and no Sort by.
  it("has no layout toggle for a table-only list, even if tiles were remembered", () => {
    localStorage.setItem("elohim.list.test", JSON.stringify({ layout: "tiles" }));
    const list = mountList({ tilesAllowed: false });

    expect(list.find("[aria-label=Layout]").exists()).toBe(false);
    expect(list.find("table").exists()).toBe(true);
    expect(list.text()).not.toContain("Sort by");
  });

  // AC-4: row action named for what it does.
  it("emits the row action", async () => {
    const list = mountList();
    await list.findAll("tbody button")[0]?.trigger("click");

    expect(list.emitted("rowAction")?.[0]?.[0]).toMatchObject({ id: "broken" });
    expect(list.findAll("tbody tr")[0]?.text()).toContain("Investigate");
  });

  // AC-4: loading, error and empty states.
  it("shows a loading state", () => {
    const list = mountList({ loading: true, rows: [] });

    expect(list.get("[role=status]").text()).toContain("Loading hosts");
    expect(list.find("table").exists()).toBe(false);
  });

  it("shows an error with a Retry action", async () => {
    const list = mountList({ errorMessage: "The hub didn't answer within 10 s.", rows: [] });

    expect(list.get("[role=alert]").text()).toContain("Couldn't load hosts");
    expect(list.get("[role=alert]").text()).toContain("The hub didn't answer within 10 s.");
    // A load error is Warning, never Down (style guide §2): our view is impaired, not a confirmed outage.
    const alert = list.get("[role=alert]");
    expect(alert.classes()).toEqual(
      expect.arrayContaining(["bg-warning-tint", "border-warning-border"]),
    );
    expect(alert.get("p.text-warning").text()).toBe("Couldn't load hosts");
    expect(alert.html()).not.toMatch(/down/);
    expect(list.find("[role=alert] svg").exists()).toBe(true);
    await list.get("[role=alert] button").trigger("click");
    expect(list.emitted("retry")).toHaveLength(1);
  });

  it("shows the empty message when there are no rows", () => {
    const list = mountList({ rows: [] });

    expect(list.text()).toContain("No hosts yet.");
    expect(list.find("input[type=search]").exists()).toBe(false);
  });
});
