import { flushPromises, type VueWrapper } from "@vue/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Router } from "vue-router";

import { ExposedZone, PlainZone } from "../fixtures/exampleMachines";
import { fixtureEnd } from "../fixtures/metricSeries";
import { NotFoundError, PanelLoadError } from "../screens/dataSources";
import {
  stubResizeObserver,
  testLiveChannel,
  type TestLiveChannel,
} from "../testing/screenTesting";
import {
  createZoneHub,
  holdWrites,
  mountZonePages,
  NewZoneId,
  type ZoneHub,
} from "../testing/zoneHub";

// Tests for spec m1/settings-screens, AC-5: Zones in Settings, a zone's page
// and New zone, with the rulings "The Zones list", "The zone chip", "A zone's
// page", "After any write", "A 404 for an object whose page is open" and the
// late answers of creating, deleting and saving a zone.

const RefetchMilliseconds = 15_000;
const ZonesAddress = "/settings?section=zones";
const LabAddress = `/settings/zones/${PlainZone.id}`;
// Well before the next read every 15 seconds.
const LiveMilliseconds = 1000;
const Fleet = { kind: "fleet" } as const;

let hub: ZoneHub;
let live: TestLiveChannel;
let page: VueWrapper;
let router: Router;

beforeEach(() => {
  vi.useFakeTimers({
    now: fixtureEnd,
    toFake: ["Date", "setTimeout", "clearTimeout", "setInterval", "clearInterval"],
  });
  stubResizeObserver();
  hub = createZoneHub([{ ...PlainZone, machineCount: 3 }, ExposedZone]);
  live = testLiveChannel();
});

afterEach(() => {
  page.unmount();
  document.body.innerHTML = "";
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

async function pass(milliseconds: number) {
  await vi.advanceTimersByTimeAsync(milliseconds);
  await flushPromises();
}

async function open(path: string) {
  ({ wrapper: page, router } = await mountZonePages(path, hub, live));
  await flushPromises();
}

async function goTo(path: string) {
  void router.push(path);
  await flushPromises();
}

const address = () => router.currentRoute.value.fullPath;
const dialog = () => document.body.querySelector("[role=alertdialog]");
const header = () => page.get("header");
const form = () => page.get('[data-panel="settings"], [data-panel="new-zone"]');
const chip = () => page.get('[data-panel="chip"] [data-zone-chip]');

function button(label: string, within: Pick<VueWrapper, "findAll"> = page) {
  for (const candidate of within.findAll("button"))
    if (candidate.text() === label) return candidate;
  throw new Error(`no button "${label}"`);
}

async function press(label: string) {
  await button(label).trigger("click");
  await flushPromises();
}

async function answer(label: string) {
  for (const candidate of dialog()?.querySelectorAll("button") ?? [])
    if (candidate.textContent.trim() === label) candidate.click();
  await flushPromises();
}

function nameField() {
  return form().get<HTMLInputElement>("input[type=text], input:not([type])");
}

function exposedBox() {
  return form().get<HTMLInputElement>("input[type=checkbox]");
}

function rowNames(): string[] {
  const names: string[] = [];
  for (const name of page.findAll("tbody th")) names.push(name.text());
  return names;
}

describe("the Zones list", () => {
  it("is first under Fleet, a table without summary strip, State column or Status filter, sorted by name", async () => {
    hub.zones.push({
      id: "alphazoneaaaaaaaaaaaaaaaaa",
      name: "alpha",
      exposed: false,
      machineCount: 0,
    });
    await open(ZonesAddress);
    expect(page.get("nav[aria-label=Sections] a").text()).toBe("Zones");
    expect(rowNames()).toEqual(["alpha", "DMZ", "Lab"]);
    expect(page.findAll("thead th").map((heading) => heading.text())).toEqual([
      "Name",
      "Chip",
      "Exposed",
      "Hosts",
    ]);
    expect(page.get("thead th").attributes("aria-sort")).toBe("ascending");
    expect(page.find("ul[aria-label=Summary]").exists()).toBe(false);
    expect(page.find("button[aria-label='Tile layout']").exists()).toBe(false);
    expect(page.findAll("button").map((candidate) => candidate.text())).not.toContain("Status");
    expect(page.find('a[href="/settings/zones/new"]').text()).toContain("New zone");
  });

  it("has each zone's chip, whether it's exposed, its hosts, and a link to its page", async () => {
    await open(ZonesAddress);
    const [dmz, lab] = page.findAll("tbody tr");
    expect(dmz?.findAll("td").map((cell) => cell.text())).toEqual(["DMZ(exposed)", "Yes", "1"]);
    expect(dmz?.get("[data-zone-chip]").classes()).toContain("text-exposed");
    expect(lab?.findAll("td").map((cell) => cell.text())).toEqual(["Lab", "No", "3"]);
    expect(lab?.get("th a").attributes("href")).toBe(LabAddress);
    expect(lab?.get("[data-zone-chip]").find("a").exists()).toBe(false);
  });

  it("says what a zone is while there are none, and leads to New zone", async () => {
    hub.zones = [];
    await open(ZonesAddress);
    expect(page.text()).toContain(
      "No zones yet. A zone is a label for hosts, such as those that face the internet.",
    );
    expect(page.get('a[href="/settings/zones/new"]').text()).toBe("New zone");
  });

  it("is read every 15 seconds", async () => {
    await open(ZonesAddress);
    hub.zones[0] = { ...PlainZone, machineCount: 4 };
    await pass(RefetchMilliseconds);
    expect(page.findAll("tbody tr")[1]?.findAll("td")[2]?.text()).toBe("4");
  });

  it("follows the fleet", async () => {
    await open(ZonesAddress);
    hub.zones[0] = { ...PlainZone, machineCount: 4 };
    live.emit(Fleet, {});
    await pass(LiveMilliseconds);
    expect(page.findAll("tbody tr")[1]?.findAll("td")[2]?.text()).toBe("4");
  });
});

describe("a zone's page", () => {
  it("has the name, the hosts linked to Hosts filtered to it, and Delete zone at the right of the header", async () => {
    await open(LabAddress);
    expect(header().get("h1").text()).toBe("Lab");
    expect(header().get("a").text()).toBe("3 hosts");
    expect(header().get("a").attributes("href")).toBe(`/hosts?zone=${PlainZone.id}`);
    expect(button("Delete zone", header()).exists()).toBe(true);
    const breadcrumbs = page.get("nav[aria-label=Breadcrumb]");
    expect(
      breadcrumbs.findAll("li").map((breadcrumb) => breadcrumb.text().replace(/^\//, "")),
    ).toEqual(["Settings", "Zones", "Lab"]);
    expect(breadcrumbs.findAll("a").map((link) => link.attributes("href"))).toEqual([
      "/settings",
      ZonesAddress,
    ]);
  });

  it("follows the fleet", async () => {
    await open(LabAddress);
    hub.zones[0] = { ...PlainZone, name: "Edge", exposed: true, machineCount: 4 };
    live.emit(Fleet, {});
    await pass(LiveMilliseconds);
    expect(header().text()).toContain("Edge");
    expect(header().text()).toContain("4 hosts");
    expect(nameField().element.value).toBe("Edge");
    expect(exposedBox().element.checked).toBe(true);
  });

  it("says no hosts without a link while none is in it", async () => {
    await open(`/settings/zones/${ExposedZone.id}`);
    hub.zones[1] = { ...ExposedZone, machineCount: 0 };
    await pass(RefetchMilliseconds);
    expect(header().text()).toContain("No hosts");
    expect(header().find("p a").exists()).toBe(false);
  });

  it("has Exposed as a checkbox that waits for Save, whose hint says it's only a label", async () => {
    await open(LabAddress);
    expect(form().text()).toContain(
      "The zone faces the internet. It's only a label: it changes nothing about what a host may do.",
    );
    await exposedBox().setValue(true);
    expect(hub.changes).toEqual([]);
    await press("Save");
    expect(hub.changes).toEqual([{ exposed: true }]);
    expect(hub.zones[0]?.exposed).toBe(true);
  });

  it("shows the chip as it will look, following what's typed", async () => {
    await open(LabAddress);
    expect(chip().text()).toBe("Lab");
    await nameField().setValue("Edge");
    expect(chip().text()).toBe("Edge");
    expect(chip().classes()).not.toContain("text-exposed");
    await exposedBox().setValue(true);
    expect(chip().text()).toBe("Edge(exposed)");
    expect(chip().classes()).toContain("text-exposed");
    expect(header().get("h1").text()).toBe("Lab");
  });

  it("says at the name that another zone has it", async () => {
    await open(LabAddress);
    await nameField().setValue("dmz");
    await press("Save");
    expect(form().text()).toContain("Another zone already has this name.");
  });

  it("reads the zone again after a save answered with 404, which ends in the not-found message", async () => {
    await open(LabAddress);
    await nameField().setValue("Edge");
    hub.failure = new NotFoundError("The hub answered 404 Not Found.");
    hub.zones = [ExposedZone];
    await press("Save");
    expect(page.text()).toContain("There is no zone with this ID.");
    expect(page.get("a[href='/settings?section=zones']").text()).toBe("Go to Zones");
  });

  it("is gone with its dialog when the hub says so", async () => {
    await open(LabAddress);
    await press("Delete zone");
    expect(dialog()).not.toBeNull();
    hub.zones = [ExposedZone];
    await pass(RefetchMilliseconds);
    expect(dialog()).toBeNull();
    expect(page.text()).toContain("There is no zone with this ID.");
  });
});

describe("Delete zone", () => {
  it("always asks first, with how many hosts lose the zone", async () => {
    await open(LabAddress);
    await press("Delete zone");
    expect(dialog()?.textContent).toContain("Delete Lab?");
    expect(dialog()?.textContent).toContain("3 hosts are in it, and will be in no zone.");
    await answer("Cancel");
    expect(hub.deletions).toEqual([]);
    page.unmount();

    await open(`/settings/zones/${ExposedZone.id}`);
    hub.zones[1] = { ...ExposedZone, machineCount: 0 };
    await pass(RefetchMilliseconds);
    await press("Delete zone");
    expect(dialog()?.textContent).toContain("No host is in it.");
  });

  it("has the number the hub says while the dialog is open", async () => {
    await open(LabAddress);
    await press("Delete zone");
    hub.zones[0] = { ...PlainZone, machineCount: 1 };
    await pass(RefetchMilliseconds);
    expect(dialog()?.textContent).toContain("1 host is in it, and will be in no zone.");
  });

  it("puts Zones in place of the page, without asking about unsaved changes", async () => {
    await open(ZonesAddress);
    await goTo(LabAddress);
    await nameField().setValue("Edge");
    await press("Delete zone");
    await answer("Delete zone");
    expect(dialog()).toBeNull();
    expect(hub.deletions).toEqual([PlainZone.id]);
    expect(address()).toBe(ZonesAddress);
    expect(rowNames()).toEqual(["DMZ"]);
    router.back();
    await flushPromises();
    expect(address()).not.toBe(LabAddress);
  });

  it("goes to Zones also when the zone was gone already", async () => {
    await open(LabAddress);
    await press("Delete zone");
    hub.failure = new NotFoundError("The hub answered 404 Not Found.");
    await answer("Delete zone");
    expect(address()).toBe(ZonesAddress);
  });

  // The ruling on deleting a zone: also once a read found it gone meanwhile.
  it.each([
    ["the hub deletes it", true],
    ["it was gone already", false],
  ])("goes to Zones when %s after a read found the zone gone", async (_, isDeletedByTheAnswer) => {
    await open(LabAddress);
    const release = holdWrites(hub);
    await press("Delete zone");
    await answer("Delete zone");
    hub.zones = [ExposedZone];
    await pass(RefetchMilliseconds);
    expect(page.text()).toContain("There is no zone with this ID.");
    // The fake hub deletes only when it answers: the read above ran as if it had already.
    if (isDeletedByTheAnswer) hub.zones.push(PlainZone);
    release();
    await flushPromises();
    expect(hub.zones).toEqual([ExposedZone]);
    expect(address()).toBe(ZonesAddress);
  });

  it.each([
    ["a hash", "#main"],
    ["a query", "?section=zone"],
  ])("goes to Zones also after %s changed on the page meanwhile", async (_, hashOrQuery) => {
    await open(LabAddress);
    const release = holdWrites(hub);
    await press("Delete zone");
    await answer("Delete zone");
    await goTo(LabAddress + hashOrQuery);
    expect(address()).toBe(LabAddress + hashOrQuery);
    release();
    await flushPromises();
    expect(address()).toBe(ZonesAddress);
  });

  it("asks the hub once, however often it's pressed, and holds Save meanwhile", async () => {
    await open(LabAddress);
    await nameField().setValue("Edge");
    const release = holdWrites(hub);
    await press("Delete zone");
    await answer("Delete zone");
    await press("Delete zone");
    expect(dialog()).toBeNull();
    expect(button("Delete zone").attributes("aria-disabled")).toBe("true");
    expect(button("Save").attributes("aria-disabled")).toBe("true");
    await press("Save");
    expect(hub.changes).toEqual([]);
    release();
    await flushPromises();
    expect(hub.deletions).toEqual([PlainZone.id]);
    expect(address()).toBe(ZonesAddress);
  });

  it("isn't offered while a save is under way", async () => {
    await open(LabAddress);
    const release = holdWrites(hub);
    await nameField().setValue("Edge");
    await press("Save");
    expect(button("Delete zone").attributes("aria-disabled")).toBe("true");
    await press("Delete zone");
    expect(dialog()).toBeNull();
    release();
    await flushPromises();
    expect(button("Delete zone").attributes("aria-disabled")).toBeUndefined();
  });

  it("says why it failed, and reads the zone again", async () => {
    await open(LabAddress);
    await press("Delete zone");
    hub.failure = new PanelLoadError("Couldn't reach the hub.");
    const readsBefore = hub.reads.get("getZone") ?? 0;
    await answer("Delete zone");
    expect(address()).toBe(LabAddress);
    expect(header().get("[role=status]").text()).toBe(
      "Couldn't delete the zone. Couldn't reach the hub.",
    );
    expect(hub.reads.get("getZone")).toBeGreaterThan(readsBefore);
    expect(button("Delete zone").attributes("aria-disabled")).toBeUndefined();
  });

  it("lets the page be left meanwhile without asking, and the answer moves nobody", async () => {
    await open(LabAddress);
    await nameField().setValue("Edge");
    const release = holdWrites(hub);
    await press("Delete zone");
    await answer("Delete zone");
    await goTo("/hosts");
    expect(dialog()).toBeNull();
    expect(address()).toBe("/hosts");
    release();
    await flushPromises();
    expect(hub.deletions).toEqual([PlainZone.id]);
    expect(address()).toBe("/hosts");
  });
});

describe("New zone", () => {
  it("is the same page, empty, with the Save bar from the start, which waits for a name", async () => {
    await open("/settings/zones/new");
    expect(page.get("h1").text()).toBe("New zone");
    expect(nameField().element.value).toBe("");
    expect(exposedBox().element.checked).toBe(false);
    expect(button("Save").attributes("aria-disabled")).toBe("true");
    expect(page.text()).toContain("Fill in Name first.");
    expect(page.text()).toContain("The chip shows once the zone has a name.");
  });

  it("makes the zone, whose page takes its place, with the chip following what's typed", async () => {
    await open(ZonesAddress);
    await goTo("/settings/zones/new");
    await nameField().setValue("Edge");
    await exposedBox().setValue(true);
    expect(chip().text()).toBe("Edge(exposed)");
    await press("Save");
    expect(hub.creations).toEqual([{ name: "Edge", exposed: true }]);
    expect(address()).toBe(`/settings/zones/${NewZoneId}`);
    expect(header().get("h1").text()).toBe("Edge");
    router.back();
    await flushPromises();
    expect(address()).toBe(ZonesAddress);
  });

  it("never shows Zones from what was read before a zone was made or deleted", async () => {
    await open(ZonesAddress);
    expect(rowNames()).toEqual(["DMZ", "Lab"]);
    await goTo("/settings/zones/new");
    await nameField().setValue("Edge");
    await press("Save");
    let release = () => {};
    hub.listHold = new Promise((resolve) => {
      release = resolve;
    });
    await goTo(ZonesAddress);
    expect(rowNames()).toEqual([]);
    release();
    await flushPromises();
    expect(rowNames()).toEqual(["DMZ", "Edge", "Lab"]);
  });

  it("never shows Zones from what was read before a zone was deleted", async () => {
    await open(ZonesAddress);
    await goTo(LabAddress);
    await press("Delete zone");
    let release = () => {};
    hub.listHold = new Promise((resolve) => {
      release = resolve;
    });
    await answer("Delete zone");
    expect(address()).toBe(ZonesAddress);
    expect(rowNames()).toEqual([]);
    release();
    await flushPromises();
    expect(rowNames()).toEqual(["DMZ"]);
  });

  it("says that a zone has the name when an answer got lost, and where to find it", async () => {
    hub.zones.push({ id: NewZoneId, name: "Edge", exposed: false, machineCount: 0 });
    await open("/settings/zones/new");
    await nameField().setValue("edge");
    await press("Save");
    expect(form().text()).toContain("A zone with this name already exists. Open it from Zones.");
    expect(address()).toBe("/settings/zones/new");
  });

  it("moves nobody when the hub answers after it was left", async () => {
    await open("/settings/zones/new");
    await nameField().setValue("Edge");
    const release = holdWrites(hub);
    await press("Save");
    await goTo("/hosts");
    await answer("Discard changes and leave");
    expect(address()).toBe("/hosts");
    release();
    await flushPromises();
    expect(hub.creations).toEqual([{ name: "Edge", exposed: false }]);
    expect(address()).toBe("/hosts");
  });

  it("leaves as asked when the hub answers while the question before leaving is open", async () => {
    await open("/settings/zones/new");
    await nameField().setValue("Edge");
    const release = holdWrites(hub);
    await press("Save");
    await goTo("/hosts");
    expect(dialog()?.textContent).toContain("Leave without saving?");
    release();
    await flushPromises();
    expect(dialog()).toBeNull();
    expect(address()).toBe("/hosts");
  });

  it("goes back to Zones with Discard", async () => {
    await open("/settings/zones/new");
    await nameField().setValue("Edge");
    await press("Discard");
    expect(address()).toBe(ZonesAddress);
    expect(dialog()).toBeNull();
  });
});
