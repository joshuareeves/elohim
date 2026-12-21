import { flushPromises, type VueWrapper } from "@vue/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { components } from "../api/openapi.gen";
import { exampleMachine, ExposedZone, PlainZone } from "../fixtures/exampleMachines";
import { fixtureEnd } from "../fixtures/metricSeries";
import {
  type OperationRequest,
  PanelLoadError,
  RefusedFieldsError,
  type ScreenDataSources,
} from "../screens/dataSources";
import { FixtureThresholds, hostSources, VerifiedRelease } from "../testing/hostScreen";
import {
  mountWithScreens,
  never,
  stubResizeObserver,
  testLiveChannel,
  type TestLiveChannel,
} from "../testing/screenTesting";
import HostPage from "./HostPage.vue";

// Tests for spec m1/settings-screens, AC-6: the zone field in a host's
// Settings, with the rulings "The zone field" and its late answers.

type Machine = components["schemas"]["Machine"];
type Save = ScreenDataSources["saveOperation"];
type Zone = components["schemas"]["Zone"];

let page: VueWrapper;
let live: TestLiveChannel;
let stored: Machine;
/** What the hub answers for the zones: the zones, or a failure. */
let zones: Zone[] | Error;
let zoneReads: number;

beforeEach(() => {
  vi.useFakeTimers({
    now: fixtureEnd,
    toFake: ["Date", "setTimeout", "clearTimeout", "setInterval", "clearInterval"],
  });
  stubResizeObserver();
  live = testLiveChannel();
  stored = exampleMachine();
  zones = [ExposedZone, PlainZone];
  zoneReads = 0;
});

afterEach(() => {
  page.unmount();
  document.body.innerHTML = "";
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

function readHub({ operation }: OperationRequest): Promise<unknown> {
  if (operation === "getMeterThresholds") return Promise.resolve(FixtureThresholds);
  if (operation === "getRelease") return Promise.resolve(VerifiedRelease);
  if (operation === "listZones") {
    zoneReads += 1;
    return zones instanceof Error ? Promise.reject(zones) : Promise.resolve({ zones });
  }
  return Promise.resolve(stored);
}

/** Stores as the hub does: the zone's name and whether it's exposed come with its ID. */
const storeChanges: Save = (_, changes) => {
  const merged: Machine = { ...stored, ...changes };
  const zone = zones instanceof Error ? undefined : zones.find(({ id }) => id === merged.zoneId);
  stored = {
    ...merged,
    zoneId: zone?.id,
    zone: zone && { name: zone.name, exposed: zone.exposed },
  };
  return Promise.resolve(stored);
};

async function open(save: Save = storeChanges) {
  const saveOperation = vi.fn<Save>(save);
  page = await mountWithScreens(
    HostPage,
    {},
    hostSources({ fetchOperation: readHub, fetchMetrics: never, saveOperation }),
    { path: "/hosts/example-01?section=settings", routePattern: "/hosts/:machineId", live },
  );
  await flushPromises();
  return saveOperation;
}

const form = () => page.get('[data-panel="settings"]');
const zoneField = () => form().get<HTMLSelectElement>("[data-fetched-choices] select");
const options = () =>
  zoneField()
    .findAll("option")
    .map((option) => option.text());
const shownZone = () => zoneField().element.selectedOptions[0]?.text;

function fieldLabels(): string[] {
  const labels: string[] = [];
  for (const label of form().findAll("label, [role=radiogroup] > span"))
    if (!label.element.closest("[role=radiogroup] label")) labels.push(label.text());
  return labels;
}

async function pick(value: string) {
  await zoneField().setValue(value);
  await flushPromises();
}

async function save() {
  for (const button of page.findAll("[data-save-bar] button"))
    if (button.text() === "Save") await button.trigger("click");
  await flushPromises();
}

function message(): string {
  return form()
    .get(`[id="${zoneField().attributes("aria-describedby") ?? ""}"]`)
    .text();
}

describe("the zone field", () => {
  it("is a dropdown after Port, No zone first and exposed zones marked", async () => {
    await open();
    const labels = fieldLabels();
    expect(labels.indexOf("Zone")).toBe(labels.indexOf("Port") + 1);
    expect(options()).toEqual(["No zone", "DMZ (exposed)", "Lab"]);
    expect(shownZone()).toBe("No zone");
  });

  it("saves the zone picked, and No zone as none", async () => {
    const saveOperation = await open();
    await pick(PlainZone.id);
    await save();
    expect(saveOperation).toHaveBeenLastCalledWith(expect.anything(), { zoneId: PlainZone.id });
    expect(shownZone()).toBe("Lab");

    await pick("");
    await save();
    expect(saveOperation).toHaveBeenLastCalledWith(expect.anything(), { zoneId: null });
  });

  it("says where zones are made while there are none", async () => {
    zones = [];
    await open();
    expect(options()).toEqual(["No zone"]);
    expect(message()).toBe("There are no zones yet. They're made in Settings, under Zones.");
  });

  it("is disabled with the host's zone and Retry while the zones can't be read, and the rest can be saved", async () => {
    stored = exampleMachine({ zoneId: PlainZone.id, zone: { name: "Lab", exposed: false } });
    zones = new PanelLoadError("Couldn't reach the hub.");
    const saveOperation = await open();
    expect(zoneField().element.disabled).toBe(true);
    expect(shownZone()).toBe("Lab");
    expect(form().text()).toContain(
      "The choices of Zone couldn't be read. Couldn't reach the hub.",
    );

    const name = form().get<HTMLInputElement>("input");
    await name.setValue("birch");
    await save();
    expect(saveOperation).toHaveBeenLastCalledWith(expect.anything(), { displayName: "birch" });

    zones = [ExposedZone, PlainZone];
    for (const button of form().findAll("button"))
      if (button.text() === "Retry") await button.trigger("click");
    await flushPromises();
    expect(zoneField().element.disabled).toBe(false);
    expect(options()).toEqual(["No zone", "DMZ (exposed)", "Lab"]);
    expect(form().text()).not.toContain("couldn't be read");
  });

  it("adds the host's zone by the host's name for it while the zones don't have it yet", async () => {
    stored = exampleMachine({
      zoneId: "newzoneaaaaaaaaaaaaaaaaaaa",
      zone: { name: "New", exposed: true },
    });
    await open();
    expect(options()).toEqual(["No zone", "DMZ (exposed)", "Lab", "New (exposed)"]);
    expect(shownZone()).toBe("New (exposed)");
  });

  it("keeps a zone picked and deleted elsewhere by its last name, and says at the field when Save finds it gone", async () => {
    await open((request, changes) =>
      changes.zoneId === ExposedZone.id
        ? Promise.reject(
            new RefusedFieldsError(
              "The hub answered 400 Bad Request.",
              new Map([["/zoneId", "No zone has this ID."]]),
            ),
          )
        : storeChanges(request, changes),
    );
    await pick(ExposedZone.id);
    zones = [PlainZone];
    live.setState("reconnecting");
    live.setState("live");
    await flushPromises();
    expect(options()).toEqual(["No zone", "Lab", "DMZ (exposed)"]);
    expect(shownZone()).toBe("DMZ (exposed)");

    const readsBefore = zoneReads;
    await save();
    expect(message()).toBe("No zone has this ID.");
    expect(zoneField().attributes("aria-invalid")).toBe("true");
    expect(zoneReads).toBeGreaterThan(readsBefore);
  });

  it("reads the zones again after a reconnect", async () => {
    await open();
    zones = [PlainZone];
    live.setState("reconnecting");
    expect(options()).toEqual(["No zone", "DMZ (exposed)", "Lab"]);
    live.setState("live");
    await flushPromises();
    expect(options()).toEqual(["No zone", "Lab"]);
  });

  it("shows a zone's name as text, whatever is in it", async () => {
    const markup = "<img src=x onerror=alert(1)>";
    zones = [{ ...PlainZone, name: markup }];
    await open();
    expect(options()).toContain(markup);
    expect(page.find("img").exists()).toBe(false);
  });
});
