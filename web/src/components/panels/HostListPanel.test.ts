import { DOMWrapper, flushPromises, type VueWrapper } from "@vue/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Router } from "vue-router";

import type { components } from "../../api/openapi.gen";
import type { Screen } from "../../api/screen.gen";
import {
  exampleFleet,
  exampleMachine,
  ExposedZone,
  NeverConnected,
  PlainZone,
} from "../../fixtures/exampleMachines";
import { fixtureEnd } from "../../fixtures/metricSeries";
import { PanelLoadError, type ScreenDataSources } from "../../screens/dataSources";
import { GatheringMilliseconds } from "../../screens/refetchSoon";
import {
  mountWithScreens,
  testLiveChannel,
  type TestLiveChannel,
  testSources,
} from "../../testing/screenTesting";
import ScreenRenderer from "../screen/ScreenRenderer.vue";
// The screen as the hub serves it: what it binds to and follows is part of what's tested.
import declaration from "../../../../internal/hub/screens/core/hosts.json";

// m1/host-screens ACs 4 and 5, with the rulings "Both screens" and "Hosts (f1)".

type Machine = components["schemas"]["Machine"];

const HostsScreen = declaration as unknown as Screen;
const RefetchMilliseconds = 15_000;
const Juniper = "juniper-with-a-name-of-as-many-characters-as-the-hub-allows-here";

let wrapper: VueWrapper | undefined;
let live: TestLiveChannel;
let machines: Machine[];
const fetchOperation = vi.fn<ScreenDataSources["fetchOperation"]>();

beforeEach(() => {
  vi.useFakeTimers({
    toFake: ["Date", "setTimeout", "clearTimeout", "setInterval", "clearInterval"],
    now: fixtureEnd,
  });
  localStorage.clear();
  live = testLiveChannel();
  fetchOperation.mockReset();
  fetchOperation.mockImplementation(() => Promise.resolve({ machines, nextChipColor: "aqua" }));
});

afterEach(() => {
  wrapper?.unmount();
  wrapper = undefined;
  vi.useRealTimers();
  document.body.innerHTML = "";
});

async function pass(milliseconds: number) {
  await vi.advanceTimersByTimeAsync(milliseconds);
  await flushPromises();
}

async function showHosts(shown: Machine[], path = "/", screen = HostsScreen) {
  machines = shown;
  wrapper = await mountWithScreens(
    ScreenRenderer,
    { screenId: "hosts", fallbackTitle: "Hosts" },
    testSources({
      fetchScreen: () => Promise.resolve(screen),
      // The notice after a restore, on the same screen, has its own tests: there is none here.
      fetchOperation: (request, signal) =>
        request.operation === "getRestoreNotice"
          ? Promise.resolve({})
          : fetchOperation(request, signal),
    }),
    { live, path },
  );
  await pass(0);
  return wrapper;
}

function layout(name: "table" | "tiles") {
  localStorage.setItem("elohim.list.hosts.hosts", JSON.stringify({ layout: name }));
}

function tile(name: string): DOMWrapper<Element> {
  for (const candidate of wrapper?.findAll("li.rounded-card") ?? [])
    if (candidate.get("h2").text() === name) return candidate;

  throw new Error(`there is no tile ${name}`);
}

/** The counts above the list, each with its state. */
function strip(): string[] {
  const figures: string[] = [];
  for (const figure of wrapper?.findAll("ul[aria-label=Summary] li") ?? [])
    figures.push(figure.text());

  return figures;
}

/** The names of the hosts, as they're ordered in either layout. */
function names(): string[] {
  const found: string[] = [];
  for (const link of wrapper?.findAll("a[href^='/hosts/example-']") ?? []) found.push(link.text());
  return found;
}

/** The text of the cells on a row's first line, by their column's label in lower case. */
function cells(name: string): Record<string, string | undefined> {
  const headers = wrapper?.findAll("thead th").map((header) => header.text().toLowerCase()) ?? [];
  for (const row of wrapper?.findAll("tbody tr:first-child") ?? []) {
    const texts = row.findAll("th, td").map((cell) => cell.text());
    if (!texts[0]?.endsWith(name)) continue;
    return Object.fromEntries(headers.map((header, columnIndex) => [header, texts[columnIndex]]));
  }
  throw new Error(`there is no row ${name}`);
}

async function chooseFilter(menuLabel: string, option: string) {
  for (const button of wrapper?.findAll("button") ?? [])
    if (button.text() === menuLabel) await button.trigger("click");

  await flushPromises();
  for (const label of document.body.querySelectorAll("[role=dialog] label"))
    if (label.textContent.trim() === option) label.querySelector("input")?.click();

  await flushPromises();
}

describe("the Hosts screen", () => {
  it("counts a host under each of its problems, what is in progress by itself and none deliberately off", async () => {
    await showHosts(exampleFleet);
    expect(strip()).toEqual(["1Down", "3Critical", "4Warning", "3In progress", "2Healthy"]);
  });

  it("finds a host with a critical problem and a warning under both, tinted critical in each", async () => {
    await showHosts(exampleFleet, "/?status=critical");
    expect(names()).toEqual(["cedar", "fir", Juniper]);
    expect(tile("cedar").classes()).toContain("bg-critical-tint");
    wrapper?.unmount();

    await showHosts(exampleFleet, "/?status=warning");
    // Still by health: what is critical comes first.
    expect(names()).toEqual(["cedar", Juniper, "hawthorn", "ironwood"]);
    expect(tile("cedar").classes()).toContain("bg-critical-tint");
    expect(tile("cedar").text()).toContain("/var 93% full");
    wrapper?.unmount();

    await showHosts(exampleFleet, "/?status=critical&status=warning");
    expect(names()).toEqual(["cedar", "fir", Juniper, "hawthorn", "ironwood"]);
  });

  it("never has a host in progress for an informational condition beside its health", async () => {
    // dogwood is healthy with an update available, juniper critical while one goes on.
    await showHosts(exampleFleet, "/?status=informational");
    expect(names()).toEqual(["elder", "ginkgo", "katsura"]);
    wrapper?.unmount();

    await showHosts(exampleFleet, "/?status=healthy");
    expect(names()).toEqual(["aspen", "dogwood"]);
  });

  it("counts by the health alone where the conditions can't be read", async () => {
    const unreadable: unknown[] = [
      undefined,
      "warning",
      [null, 3, {}, { severity: "resting" }, { severity: "toString" }, { severity: ["warning"] }],
    ];
    for (const conditions of unreadable) {
      const machine = { ...exampleMachine({ health: "critical" }), conditions };
      await showHosts([machine as Machine]);
      expect(strip()).toEqual(["0Down", "1Critical", "0Warning", "0In progress", "0Healthy"]);
      wrapper?.unmount();
    }
  });

  it("shows tiles until the table is chosen", async () => {
    const hosts = await showHosts(exampleFleet);
    expect(hosts.find("table").exists()).toBe(false);
    await hosts.get("button[aria-label='Table layout']").trigger("click");
    expect(hosts.find("table").exists()).toBe(true);
  });

  it("orders by health, then by name", async () => {
    await showHosts(exampleFleet);
    expect(names()).toEqual(
      // Down, critical, warning, in progress, healthy.
      ["birch"].concat(
        ["cedar", "fir", Juniper],
        ["hawthorn", "ironwood"],
        ["elder", "ginkgo", "katsura"],
        ["aspen", "dogwood"],
      ),
    );
  });

  it("links each name to the host's page, as the tile's one link", async () => {
    await showHosts(exampleFleet);
    const links = tile("aspen").findAll("a, button, [tabindex]");
    expect(links.map((link) => link.attributes("href"))).toEqual(["/hosts/example-01"]);
  });

  it("offers + Add host on the filter row, and with the words for a hub without hosts", async () => {
    const hosts = await showHosts(exampleFleet);
    expect(hosts.get("a[href='/hosts/new']").text()).toBe("Add host");
    wrapper?.unmount();

    const empty = await showHosts([]);
    expect(empty.text()).toContain("No hosts yet. Add one to start monitoring.");
    expect(empty.get("a[href='/hosts/new']").text()).toBe("Add host");
    expect(empty.text()).not.toContain("Healthy");
  });

  it("searches names and addresses, and nothing else", async () => {
    const hosts = await showHosts(exampleFleet);
    const search = hosts.get("input[type=search]");
    await search.setValue("CEDAR");
    expect(names()).toEqual(["cedar"]);
    await search.setValue("2001:db8");
    expect(names()).toEqual(["elder"]);
    // Others' hardware, OS and reason.
    for (const other of ["Ryzen", "Debian", "answer"]) {
      await search.setValue(other);
      expect(names()).toEqual([]);
    }
    expect(hosts.text()).toContain("No hosts match.");
  });
});

describe("the filters in the address", () => {
  function router(): Router {
    if (wrapper === undefined) throw new Error("nothing is mounted");
    return wrapper.vm.$router;
  }

  it("open the list filtered, so a link or a reload shows the same hosts", async () => {
    const hosts = await showHosts(exampleFleet, "/?status=down&status=informational");
    expect(names()).toEqual(["birch", "elder", "ginkgo", "katsura"]);
    expect(hosts.find("button[aria-label='Remove filter Status: In progress']").exists()).toBe(
      true,
    );
  });

  it("follow a choice, and Back takes it back", async () => {
    await showHosts(exampleFleet);
    await chooseFilter("Status", "Down");
    expect(router().currentRoute.value.fullPath).toBe("/?status=down");
    expect(names()).toEqual(["birch"]);

    router().back();
    await pass(0);
    expect(router().currentRoute.value.fullPath).toBe("/");
    expect(names()).toHaveLength(exampleFleet.length);
  });

  it("have the platform, with Unknown for a host without one", async () => {
    await showHosts(exampleFleet, "/?platform=windows");
    expect(names()).toEqual(["dogwood"]);
    await chooseFilter("Platform", "Unknown");
    expect(router().currentRoute.value.query.platform).toEqual(["windows", "unknown"]);
    expect(names()).toHaveLength(2);
    expect(document.body.querySelector("[role=dialog]")?.textContent).toMatch(
      /^\s*Docker\s*Linux\s*Windows\s*Unknown\s*$/,
    );
  });

  it("ignore a value that isn't one, alone or beside one that is", async () => {
    const hosts = await showHosts(exampleFleet, "/?status=off&platform=toString&status");
    expect(names()).toHaveLength(exampleFleet.length);
    expect(hosts.find("button[aria-label^='Remove filter']").exists()).toBe(false);
    wrapper?.unmount();

    await showHosts(exampleFleet, "/?status=nonsense&status=down");
    expect(names()).toEqual(["birch"]);
  });

  it("are cleared where no host passes them, the rest of the address kept, and the search isn't in it", async () => {
    const hosts = await showHosts(exampleFleet, "/?status=critical&platform=windows&other=1");
    await hosts.get("input[type=search]").setValue("fir");
    await pass(0);
    expect(router().currentRoute.value.fullPath).toBe("/?status=critical&platform=windows&other=1");
    expect(hosts.text()).toContain("No hosts match.");
    for (const button of hosts.findAll("button"))
      if (button.text() === "Clear filters") await button.trigger("click");

    await flushPromises();
    expect(router().currentRoute.value.fullPath).toBe("/?other=1");
    expect(names()).toHaveLength(exampleFleet.length);
  });
});

// m1/settings-screens AC-6, with the rulings "The zone chip" and "The zone filter".
describe("zones", () => {
  function router(): Router {
    if (wrapper === undefined) throw new Error("nothing is mounted");
    return wrapper.vm.$router;
  }

  function chip(element: DOMWrapper<Element>) {
    return element.get("[data-zone-chip]");
  }

  function zoneOptions(): string[] {
    const texts: string[] = [];
    for (const label of document.body.querySelectorAll("[role=dialog] label"))
      texts.push(label.textContent.trim());
    return texts;
  }

  async function openZoneMenu() {
    for (const button of wrapper?.findAll("button") ?? [])
      if (button.text() === "Zone") await button.trigger("click");
    await flushPromises();
  }

  it("are a chip on a host's tile: purple with a globe and words for an exposed one, grey otherwise", async () => {
    await showHosts(exampleFleet);
    const exposed = chip(tile("aspen"));
    expect(exposed.text()).toBe("DMZ(exposed)");
    expect(exposed.classes()).toContain("text-exposed");
    expect(exposed.find("svg").exists()).toBe(true);
    expect(exposed.get(".sr-only").text()).toBe("(exposed)");
    expect(exposed.find("a").exists()).toBe(false);

    const plain = chip(tile("cedar"));
    expect(plain.text()).toBe("Lab");
    expect(plain.classes()).not.toContain("text-exposed");
    expect(plain.find("svg").exists()).toBe(false);
    expect(tile("birch").find("[data-zone-chip]").exists()).toBe(false);
  });

  it("are a Zone column of the table, right after State, which sorts by the zone's name", async () => {
    layout("table");
    const hosts = await showHosts(exampleFleet);
    const headings = hosts.findAll("thead th").map((heading) => heading.text());
    expect(headings.slice(1, 3)).toEqual(["State", "Zone"]);
    expect(cells("aspen").zone).toBe("DMZ(exposed)");
    expect(cells("cedar").zone).toBe("Lab");
    expect(cells("birch").zone).toBe("—No value");
    for (const button of hosts.findAll("thead button"))
      if (button.text() === "Zone") await button.trigger("click");
    await flushPromises();
    expect(names().slice(0, 2)).toEqual(["aspen", "cedar"]);
  });

  it("filter by the zone's ID in the address, with none for hosts in none", async () => {
    await showHosts(exampleFleet, `/?zone=${PlainZone.id}`);
    expect(names()).toEqual(["cedar"]);
    await chooseFilter("Zone", "DMZ");
    expect(router().currentRoute.value.query.zone).toEqual([PlainZone.id, ExposedZone.id]);
    expect(names()).toEqual(["cedar", "aspen"]);
    wrapper?.unmount();

    await showHosts(exampleFleet, "/?zone=none");
    expect(names()).toHaveLength(exampleFleet.length - 2);
    expect(names()).not.toContain("aspen");
  });

  it("offer the zones that the hosts are in, by name, and No zone, and no filter while none is in one", async () => {
    await showHosts(exampleFleet);
    await openZoneMenu();
    expect(zoneOptions()).toEqual(["No zone", "DMZ", "Lab"]);
    wrapper?.unmount();

    const withoutZones: Machine[] = [];
    for (const machine of exampleFleet)
      withoutZones.push({ ...machine, zoneId: undefined, zone: undefined });
    const hosts = await showHosts(withoutZones);
    expect(hosts.findAll("button").map((button) => button.text())).not.toContain("Zone");
  });

  it("keep a chosen zone when its last host leaves it, so that no hosts match", async () => {
    const hosts = await showHosts(exampleFleet, `/?zone=${ExposedZone.id}`);
    expect(names()).toEqual(["aspen"]);
    machines = exampleFleet.filter((machine) => machine.id !== "example-01");
    await pass(RefetchMilliseconds);
    expect(hosts.text()).toContain("No hosts match.");
    expect(hosts.find("button[aria-label='Remove filter Zone: DMZ']").exists()).toBe(true);
    expect(router().currentRoute.value.query.zone).toBe(ExposedZone.id);
  });

  it("keep a chosen zone that no host is in, and ignore what can't be a zone's ID", async () => {
    const hosts = await showHosts(exampleFleet, "/?zone=unknownzoneaaaaaaaaaaaaaaa&zone=../x");
    expect(hosts.text()).toContain("No hosts match.");
    expect(hosts.find("button[aria-label='Remove filter Zone: Unknown zone']").exists()).toBe(true);
    expect(hosts.findAll("button[aria-label^='Remove filter']")).toHaveLength(1);
  });
});

describe("a host list that isn't its screen's list", () => {
  it("keeps its filters to itself and leaves the address alone", async () => {
    const withoutOptions = structuredClone(HostsScreen);
    for (const section of withoutOptions.sections)
      for (const panel of section.panels) delete panel.options;

    const hosts = await showHosts(exampleFleet, "/?status=down", withoutOptions);
    expect(names()).toHaveLength(exampleFleet.length);
    await chooseFilter("Status", "Warning");
    expect(names()).toEqual(["cedar", Juniper, "hawthorn", "ironwood"]);
    expect(hosts.vm.$router.currentRoute.value.fullPath).toBe("/?status=down");
  });
});

describe("a host's tile", () => {
  it("has the kind of machine, state, hardware, OS, meters and temperature", async () => {
    await showHosts(exampleFleet);
    const aspen = tile("aspen");
    expect(aspen.find("svg").exists()).toBe(true);
    const hidden = aspen.findAll(".sr-only").map((words) => words.text());
    // m1/settings-screens AC-6: its zone is exposed.
    expect(hidden).toEqual(["Linux server", "Healthy", "(exposed)"]);
    expect(aspen.text()).toContain(
      "Intel NUC12 · Intel Core i5-1240P · 16\u00a0cores · 32\u00a0GiBDebian 13",
    );
    expect(aspen.findAll("[role=meter]").map((meter) => meter.attributes("aria-label"))).toEqual([
      "CPU",
      "Memory",
      "Disk /",
    ]);
    expect(aspen.text()).toContain("CPU12%Memory48%Disk/61%");
    expect(aspen.text()).toContain("Temperaturecoretemp Package id 047 °C");
  });

  it.each([
    ["birch", "bg-down-tint", "Down", "The agent doesn't answer the hub."],
    ["fir", "bg-critical-tint", "Critical", "no metrics arrive from it."],
    ["cedar", "bg-critical-tint", "Critical", "/var 93% full"],
    ["hawthorn", "bg-warning-tint", "Warning", "The host's clock is too far off the hub's."],
  ])("of a problem is tinted with its state and reason: %s", async (name, tint, word, reason) => {
    await showHosts(exampleFleet);
    expect(tile(name).classes()).toContain(tint);
    expect(tile(name).text()).toContain(word);
    expect(tile(name).text()).toContain(reason);
  });

  it.each([
    ["elder", "Waiting for agent", "The hub waits for an agent to enroll with the token."],
    ["katsura", "Enrolled", "waits for its first answer."],
    ["ginkgo", "Updating", "The agent is being updated."],
  ])(
    "that is in progress has a grey dot, its own word and no tint: %s",
    async (name, word, reason) => {
      await showHosts(exampleFleet);
      const shown = tile(name);
      expect(shown.classes()).toContain("bg-card");
      expect(shown.find(".rounded-full.size-2.bg-text-secondary").exists()).toBe(true);
      expect(shown.find(".bg-healthy").exists()).toBe(false);
      expect(shown.text()).toContain(word);
      expect(shown.text()).toContain(reason);
    },
  );

  it("with a state the page doesn't know is a warning, never healthy", async () => {
    await showHosts([exampleMachine({ health: "resting" as Machine["health"] })]);
    expect(tile("aspen").classes()).toContain("bg-warning-tint");
    expect(tile("aspen").text()).toContain("Unknown state");
    expect(tile("aspen").find(".bg-healthy").exists()).toBe(false);
  });

  it("rounds percentages and the temperature down, as the hub's reasons do", async () => {
    const meters: Machine["meters"] = {
      cpu: { value: 0.899, state: "healthy" },
      memory: { value: 0.29, state: "healthy" },
      disk: { value: 1, state: "critical", name: "/" },
      temperature: { value: 79.6, state: "healthy" },
    };
    const full = { code: "diskHigh", severity: "critical", reason: "/ 100% full" } as const;
    await showHosts([
      exampleMachine({ meters, health: "critical", healthCause: full, conditions: [full] }),
    ]);
    expect(tile("aspen").text()).toContain("CPU89%Memory29%Disk/Critical100%");
    expect(tile("aspen").text()).toContain("Temperature79 °C");
    expect(tile("aspen").get("[role=meter]").attributes()).toMatchObject({
      "aria-valuenow": "89",
      "aria-valuetext": "89%",
    });
    await wrapper?.get("button[aria-label='Table layout']").trigger("click");
    expect(cells("aspen")).toMatchObject({
      cpu: "89%",
      memory: "29%",
      disk: "100%Critical/",
      temperature: "79 °C",
    });
  });

  it("without current values keeps its meters' rows, empty, and no temperature", async () => {
    await showHosts(exampleFleet);
    const down = tile("birch");
    expect(down.find("[role=meter]").exists()).toBe(false);
    expect(down.findAll("[data-empty-bar]")).toHaveLength(3);
    expect(down.text()).toContain("CPU—No valueMemory—No valueDisk—No value");
    expect(down.text()).not.toContain("%");
    expect(down.text()).not.toContain("Temperature");
    // What the machine is doesn't go away with its values.
    expect(down.text()).toContain("Intel NUC12");
  });

  it("that never connected has no hardware and OS, and the same meters' rows", async () => {
    await showHosts([exampleMachine({ ...NeverConnected, meters: {} })]);
    expect(tile("aspen").text()).not.toContain("·");
    expect(tile("aspen").text()).not.toContain("Debian");
    expect(tile("aspen").findAll("[data-empty-bar]")).toHaveLength(3);
  });

  it("colors a meter and the temperature past a mark, with the state in words", async () => {
    await showHosts(exampleFleet);
    const cedar = tile("cedar");
    expect(cedar.text()).toContain("MemoryWarning91%Disk/varCritical93%");
    expect(cedar.text()).toContain("Temperaturedrivetemp sdbWarning71 °C");
    expect(cedar.findAll("[role=meter] .bg-critical")).toHaveLength(1);
    expect(cedar.findAll(".text-warning").map((text) => text.text())).toEqual([
      "Warning",
      "91%",
      "Warning",
      "71 °C",
    ]);
  });

  it("has a chip for an update that is available or goes on, and none for one that failed", async () => {
    await showHosts(exampleFleet);
    expect(tile("dogwood").text()).toContain("↑Update available");
    expect(tile("ginkgo").text()).toContain("Updating to v0.3.0");
    expect(tile("aspen").text()).not.toContain("pdat");
    const failed = tile("ironwood").text();
    expect(failed).toContain("WarningThe last update of the agent failed.");
    expect(failed).not.toContain("v0.3.0");
    expect(failed).not.toContain("available");
  });

  it("shows agent data as text, whatever is in it", async () => {
    const markup = "<img src=x onerror=alert(1)>";
    const agent = exampleMachine().agent;
    await showHosts([
      exampleMachine({
        agent: agent && { ...agent, hardwareModel: markup, osId: markup },
        meters: {
          disk: { value: 0.5, state: "healthy", name: markup },
          temperature: { value: 50, state: "healthy", name: markup },
        },
      }),
    ]);
    expect(tile("aspen").find("img").exists()).toBe(false);
    expect(tile("aspen").text().split(markup)).toHaveLength(5);
  });

  it("keeps only name, state and reason with everything hidden in the View menu", async () => {
    const hosts = await showHosts(exampleFleet);
    for (const button of hosts.findAll("button"))
      if (button.text() === "View") await button.trigger("click");

    await flushPromises();
    const menu = new DOMWrapper(document.body).get("[role=dialog][aria-label=View]");
    const boxes = menu.findAll("input[type=checkbox]");
    expect(menu.text()).toContain("Temperature");
    expect(menu.text()).not.toContain("Agent version");
    for (const box of boxes) await box.setValue(false);
    expect(tile("birch").text()).toBe("Linux serverbirchDownThe agent doesn't answer the hub.");
    expect(tile("dogwood").text()).toBe("WindowsdogwoodHealthy");
  });
});

describe("the hosts table", () => {
  beforeEach(() => {
    layout("table");
  });

  it("has everything a tile has, with address, agent version, uptime and last seen", async () => {
    const hosts = await showHosts(exampleFleet);
    expect(cells("cedar")).toMatchObject({
      name: "NAScedar",
      state: "Critical",
      cpu: "7%",
      memory: "91%Warning",
      disk: "93%Critical/var",
      temperature: "71 °CWarningdrivetemp sdb",
      update: "—No value",
      address: "cedar.example.test",
      hardware:
        "Example Storage Server X8 · AMD EPYC 3151 4-Core Processor · 8\u00a0cores · 32\u00a0GiB",
      os: "Debian 12",
      "agent version": "v0.3.0",
      uptime: "21 days",
      "last seen": "12 s ago",
    });
    expect(cells("dogwood").update).toBe("↑Update available");
    expect(cells("birch").state).toBe("Down");
    expect(hosts.findAll("tbody tr + tr").map((reason) => reason.text())[0]).toBe(
      "The agent doesn't answer the hub.",
    );
    expect(hosts.get("thead").text()).not.toContain("Action");
  });

  it("says — where there's no value, and Never before the first contact", async () => {
    await showHosts(exampleFleet);
    const empty = "—No value";
    expect(cells("elder")).toMatchObject({
      state: "Waiting for agent",
      cpu: empty,
      memory: empty,
      disk: empty,
      temperature: empty,
      hardware: empty,
      os: empty,
      "agent version": empty,
      uptime: empty,
      "last seen": "Never",
    });
  });

  it("has the full time of last seen as a tooltip, and the name as the row's one tab stop", async () => {
    const hosts = await showHosts(exampleFleet);
    const row = hosts.findAll("tbody")[0];
    expect(row?.text()).toContain("2 h ago");
    await row?.get("time").trigger("pointermove");
    await pass(1000);
    expect(document.body.querySelector("[role=tooltip]")?.textContent).toBe("1 Dec 2026, 09:55");
    expect(row?.findAll("a, button, [tabindex]")).toHaveLength(1);
  });

  it("never shows a host seen in the future, by a clock that is behind the hub's", async () => {
    await showHosts([exampleMachine({ lastSeenAt: fixtureEnd + 90_000 })]);
    expect(cells("aspen")["last seen"]).toBe("0 s ago");
  });

  it("sorts by the values, with those without one last", async () => {
    const hosts = await showHosts(exampleFleet);
    const sortBy = async (label: string) => {
      for (const button of hosts.findAll("thead button"))
        if (button.text() === label) await button.trigger("click");
    };
    await sortBy("CPU");
    // 7% before 12%, and both before 34%, which their texts don't say.
    expect(names().slice(0, 6)).toEqual([
      "cedar",
      "aspen",
      "hawthorn",
      "ironwood",
      "dogwood",
      Juniper,
    ]);
    await sortBy("CPU");
    expect(names()[0]).toMatch(/^juniper/);
    expect(names().slice(6)).toEqual(["birch", "elder", "fir", "ginkgo", "katsura"]);

    await sortBy("Last seen");
    expect(names()[0]).toBe("birch");
    expect(names().slice(-2)).toEqual(["elder", "katsura"]);
  });
});

describe("a hub answer that isn't as it should be", () => {
  it("shows every machine without an ID, each as a row of its own", async () => {
    const nameless = (displayName: string) =>
      ({ ...exampleMachine({ displayName }), id: undefined }) as unknown as Machine;
    await showHosts([nameless("birch"), nameless("aspen")]);
    machines = [nameless("birch"), nameless("cedar")];
    await pass(RefetchMilliseconds);
    expect(tile("birch").find("a").exists()).toBe(false);
    expect(tile("cedar").text()).toContain("CPU12%");
    expect(wrapper?.findAll("li.rounded-card")).toHaveLength(2);
  });

  it("keeps the panel up with a last seen that no date can hold", async () => {
    layout("table");
    await showHosts([exampleMachine({ lastSeenAt: 8.64e15 + 1 })]);
    expect(cells("aspen")["last seen"]).toBe("Never");
  });
});

describe("what the hub can't say", () => {
  it("is said above the hosts when it couldn't read its metrics, with what their states then mean", async () => {
    const hosts = await showHosts([
      exampleMachine({ metricsUnavailable: true, meters: {}, uptimeSeconds: undefined }),
    ]);
    const notice = hosts.get("[role=status] > [data-banner].bg-warning-tint");
    expect(notice.text()).toBe(
      "The hub couldn't read its metrics, so values are missing and the states are only about connections: a host with a full disk may show as healthy.",
    );
    const list = hosts.get("section[aria-label=hosts]").element;
    expect(
      notice.element.compareDocumentPosition(list) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
    expect(tile("aspen").findAll("[data-empty-bar]")).toHaveLength(3);
    wrapper?.unmount();

    expect(
      (await showHosts(exampleFleet))
        .find("[role=status] > [data-banner].bg-warning-tint")
        .exists(),
    ).toBe(false);
  });

  it("is a list that couldn't load, with Retry, when the first load fails", async () => {
    fetchOperation.mockRejectedValueOnce(new PanelLoadError("Couldn't reach the hub."));
    const hosts = await showHosts(exampleFleet);
    const alert = hosts.get("[role=alert]");
    expect(alert.get("h2").text()).toBe("Hosts");
    expect(alert.text()).toContain("Couldn't load. Couldn't reach the hub.");
    expect(hosts.text()).not.toContain("No hosts yet");

    await alert.get("button").trigger("click");
    await pass(0);
    expect(hosts.find("[role=alert]").exists()).toBe(false);
    expect(names()).toHaveLength(exampleFleet.length);
  });

  it("keeps the hosts when the hub can't be reached later, and says from when they are", async () => {
    const hosts = await showHosts(exampleFleet);
    fetchOperation.mockRejectedValue(new PanelLoadError("Couldn't reach the hub."));
    await pass(10 * RefetchMilliseconds);
    expect(hosts.get("[data-stale]").text()).toContain(
      "Couldn't refresh, so this may be out of date. It's from 1 Dec 2026, 12:00. Couldn't reach the hub.",
    );
    expect(names()).toHaveLength(exampleFleet.length);
  });
});

describe("live updates", () => {
  const Broken: Partial<Machine> = {
    health: "down",
    healthCause: { code: "down", severity: "down", reason: "The agent doesn't answer the hub." },
  };

  it("come with every refetch, 15 seconds after the last one", async () => {
    await showHosts([exampleMachine()]);
    machines = [exampleMachine(Broken)];
    await pass(RefetchMilliseconds - 1);
    expect(fetchOperation).toHaveBeenCalledTimes(1);
    expect(tile("aspen").text()).not.toContain("Down");
    await pass(1);
    expect(fetchOperation).toHaveBeenCalledTimes(2);
    expect(tile("aspen").text()).toContain("Down");
  });

  it("come at once when something in the fleet changed", async () => {
    await showHosts([exampleMachine()]);
    expect(live.followed()).toEqual(["fleet"]);
    const countRegion = wrapper?.get("[aria-live=polite]").element;
    expect(countRegion?.textContent.trim()).toBe("1–1 of 1");
    machines = [exampleMachine(Broken), exampleMachine({ id: "example-02", displayName: "birch" })];
    live.emit({ kind: "fleet" }, {});
    await pass(GatheringMilliseconds);
    expect(names()).toEqual(["aspen", "birch"]);
    expect(tile("aspen").text()).toContain("Down");
    // The number of hosts really changed, so it's announced.
    expect(wrapper?.get("[aria-live=polite]").element).toBe(countRegion);
    expect(countRegion?.textContent.trim()).toBe("1–2 of 2");
  });

  it("reorder the hosts, with the focus on the same one's link and nothing announced", async () => {
    const aspen = exampleMachine();
    const birch = exampleMachine({ id: "example-02", displayName: "birch" });
    const hosts = await showHosts([aspen, birch]);
    const link = hosts.get<HTMLElement>("a[href='/hosts/example-02']").element;
    link.focus();
    const announced = () =>
      hosts.findAll("[role=status], [role=alert], [aria-live]").map((region) => region.text());
    const before = announced();

    machines = [aspen, { ...birch, ...Broken }];
    await pass(RefetchMilliseconds);
    expect(names()).toEqual(["birch", "aspen"]);
    expect(document.activeElement).toBe(link);
    expect(announced()).toEqual(before);

    machines = [{ ...aspen, ...Broken }, birch];
    await pass(RefetchMilliseconds);
    expect(names()).toEqual(["aspen", "birch"]);
    expect(document.activeElement).toBe(link);
  });
});
