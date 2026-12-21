import { flushPromises, type VueWrapper } from "@vue/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Router } from "vue-router";

import type { components } from "../api/openapi.gen";
import { exampleMachine } from "../fixtures/exampleMachines";
import { fixtureEnd } from "../fixtures/metricSeries";
import {
  ConflictError,
  NotFoundError,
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
} from "../testing/screenTesting";
import HostPage from "./HostPage.vue";

// Tests for spec m1/host-screens, AC-11: the host's Settings, from the
// declaration that the hub serves.

type Machine = components["schemas"]["Machine"];
type Save = ScreenDataSources["saveOperation"];

const RefetchMilliseconds = 15_000;

let page: VueWrapper;
/** What the hub has for the machine, or a failure to reject a read with. */
let stored: Machine | Error;

beforeEach(() => {
  vi.useFakeTimers({
    now: fixtureEnd,
    toFake: ["Date", "setTimeout", "clearTimeout", "setInterval", "clearInterval"],
  });
  stubResizeObserver();
  stored = exampleMachine();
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

/** Opens the Settings; `save` is what the hub does with a save, by default storing it. */
async function open(save: Save = storeChanges, sources: Partial<ScreenDataSources> = {}) {
  const saveOperation = vi.fn<Save>(save);
  page = await mountWithScreens(
    HostPage,
    {},
    hostSources({
      fetchOperation: ({ operation }) => {
        if (operation === "getMeterThresholds") return Promise.resolve(FixtureThresholds);
        if (operation === "getRelease") return Promise.resolve(VerifiedRelease);
        if (operation === "listZones") return Promise.resolve({ zones: [] });
        return stored instanceof Error ? Promise.reject(stored) : Promise.resolve(stored);
      },
      fetchMetrics: never,
      saveOperation,
      ...sources,
    }),
    {
      path: "/hosts/example-01?section=settings",
      routePattern: "/hosts/:machineId",
      live: testLiveChannel(),
    },
  );
  await flushPromises();
  return saveOperation;
}

/** Stores as the hub does, which keeps a hostname in lower case. */
const storeChanges: Save = (_, changes) => {
  if (stored instanceof Error) return Promise.reject(stored);
  const merged: Machine = { ...stored, ...changes };
  stored = { ...merged, address: merged.address.toLowerCase() };
  return Promise.resolve(stored);
};

/** A save that the test answers when it wants to. */
function heldSave() {
  let fulfill: ((answer: unknown) => void) | undefined;
  let reject: ((failure: Error) => void) | undefined;
  const save: Save = () =>
    new Promise((resolve, refuse) => {
      fulfill = resolve;
      reject = refuse;
    });
  return {
    save,
    answer: async (answer: unknown) => {
      fulfill?.(answer);
      await flushPromises();
    },
    fail: async (failure: Error) => {
      reject?.(failure);
      await flushPromises();
    },
  };
}

/** What the hub has from now on, and the refetch that brings it. */
async function change(machine: Machine | Error) {
  stored = machine;
  await pass(RefetchMilliseconds);
}

const form = () => page.get('[data-panel="settings"]');

function textField(label: string) {
  for (const candidate of form().findAll("label")) {
    if (candidate.text() === label)
      return form().get<HTMLInputElement>(`[id="${candidate.attributes("for") ?? ""}"]`);
  }
  throw new Error(`no field "${label}"`);
}
const valueOf = (label: string) => textField(label).element.value;

function radio(label: string) {
  for (const candidate of form().findAll("[role=radiogroup] label")) {
    if (candidate.text().replace(/^■\s*/, "") === label)
      return candidate.get<HTMLInputElement>("input");
  }
  throw new Error(`no choice "${label}"`);
}

const saveBar = () => page.find("[data-save-bar]");
function barButton(label: string) {
  for (const candidate of saveBar().findAll("button"))
    if (candidate.text() === label) return candidate;
  throw new Error(`no button "${label}" in the Save bar`);
}
async function press(label: string) {
  barButton(label).element.focus();
  await barButton(label).trigger("click");
  await flushPromises();
}

function describedBy(label: string): string {
  return form()
    .get(`[id="${textField(label).attributes("aria-describedby") ?? ""}"]`)
    .text();
}

describe("the fields", () => {
  it("show what the hub has, with nothing to save", async () => {
    stored = exampleMachine({ chipColor: "mint", iconOverride: "nas", icon: "nas" });
    await open();
    expect(valueOf("Display name")).toBe("aspen");
    expect(valueOf("Address")).toBe("192.0.2.21");
    expect(valueOf("Port")).toBe("7475");
    expect(radio("Mint").element.checked).toBe(true);
    expect(radio("NAS").element.checked).toBe(true);
    expect(saveBar().exists()).toBe(false);
  });

  it("say what an address can be, that the hub reconnects, and that the agent keeps its port", async () => {
    await open();
    expect(describedBy("Address")).toBe(
      "A hostname or an IP address. The hub reconnects at once to a new one.",
    );
    expect(describedBy("Port")).toContain("doesn't change the agent");
  });

  it("offer the eight colors by name", async () => {
    await open();
    const names: string[] = [];
    for (const label of form().findAll("[role=radiogroup]")[0]?.findAll("label") ?? [])
      names.push(label.text().replace(/^■\s*/, ""));
    expect(names).toEqual([
      "Aqua",
      "Violet",
      "Pink",
      "Teal",
      "Orchid",
      "Mint",
      "Magenta",
      "Periwinkle",
    ]);
  });

  it("say what the best guess is at the moment, also while another icon is chosen", async () => {
    const overridden = { iconOverride: "nas", icon: "nas" } as const;
    stored = exampleMachine({ ...overridden, guessedIcon: "linuxServer" });
    await open();
    expect(radio("Best guess: Linux server").element.checked).toBe(false);
    await change(exampleMachine({ ...overridden, guessedIcon: "raspberryPi" }));
    expect(radio("Best guess: Raspberry Pi").element.checked).toBe(false);
  });

  it("show what the hub sends as text", async () => {
    const markup = '<img src="x" onerror="alert(1)">';
    stored = exampleMachine({ displayName: markup });
    await open(() =>
      Promise.reject(new RefusedFieldsError("Refused.", new Map([["/address", markup]]))),
    );
    expect(valueOf("Display name")).toBe(markup);
    await textField("Address").setValue("nowhere");
    await press("Save");
    expect(describedBy("Address")).toBe(markup);
    expect(page.find("img").exists()).toBe(false);
  });
});

describe("what's typed", () => {
  it("is all that's sent, trimmed, and only for the fields that were changed", async () => {
    const saveOperation = await open();
    await textField("Display name").setValue("  attic pi ");
    await textField("Port").setValue(" 7476 ");
    await press("Save");
    expect(saveOperation.mock.calls).toEqual([
      [
        { operation: "changeMachine", parameters: { id: "example-01" } },
        { displayName: "attic pi", port: 7476 },
      ],
    ]);
  });

  it("is sent as null for the best guess, and by name for an icon and a color", async () => {
    stored = exampleMachine({ iconOverride: "nas", icon: "nas" });
    const saveOperation = await open();
    await radio("Best guess: Linux server").setValue();
    await radio("Teal").setValue();
    await press("Save");
    expect(saveOperation.mock.calls[0]?.[1]).toEqual({ iconOverride: null, chipColor: "teal" });
    await radio("Raspberry Pi").setValue();
    await press("Save");
    expect(saveOperation.mock.calls[1]?.[1]).toEqual({ iconOverride: "raspberryPi" });
  });

  it("isn't a change once it's what's stored again, or differs by spaces only", async () => {
    await open();
    await textField("Display name").setValue("birch");
    expect(saveBar().exists()).toBe(true);
    await textField("Display name").setValue("aspen");
    expect(saveBar().exists()).toBe(false);
    await textField("Display name").setValue("aspen ");
    expect(saveBar().exists()).toBe(false);
    // Nor is the space taken away under the cursor by a refetch of something else.
    await change(exampleMachine({ uptimeSeconds: 5 }));
    expect(valueOf("Display name")).toBe("aspen ");
  });

  it("stays when the hub has something new, while the other fields follow", async () => {
    const saveOperation = await open();
    await textField("Display name").setValue("typed here");
    await textField("Address").setValue("192.0.2.21 ");
    await change(
      exampleMachine({ displayName: "from another tab", address: "192.0.2.99", port: 7000 }),
    );
    expect(valueOf("Display name")).toBe("typed here");
    expect(valueOf("Address")).toBe("192.0.2.99");
    expect(valueOf("Port")).toBe("7000");
    await press("Save");
    expect(saveOperation.mock.calls[0]?.[1]).toEqual({ displayName: "typed here" });
  });

  it("follows the hub again once the hub has the same", async () => {
    await open();
    await textField("Display name").setValue("birch");
    await change(exampleMachine({ displayName: "birch" }));
    expect(saveBar().exists()).toBe(false);
    await change(exampleMachine({ displayName: "cedar" }));
    expect(valueOf("Display name")).toBe("cedar");
  });

  it("goes with Discard, to what the hub has by then", async () => {
    const saveOperation = await open();
    await textField("Display name").setValue("typed here");
    await textField("Port").setValue("x");
    await change(exampleMachine({ displayName: "from another tab" }));
    await press("Discard");
    expect(valueOf("Display name")).toBe("from another tab");
    expect(valueOf("Port")).toBe("7475");
    expect(saveBar().exists()).toBe(false);
    expect(document.activeElement).toBe(document.querySelector("h1"));
    expect(saveOperation).not.toHaveBeenCalled();
  });

  it("stays while the hub can't be reached", async () => {
    const failure = new PanelLoadError("Couldn't reach the hub.");
    await open();
    await textField("Address").setValue("192.0.2.50");
    await change(failure);
    expect(page.get("[data-stale]").text()).toContain(failure.message);
    expect(valueOf("Address")).toBe("192.0.2.50");
    await press("Save");
    expect(saveBar().get("[role=alert]").text()).toBe(`Not saved. ${failure.message}`);
    expect(valueOf("Address")).toBe("192.0.2.50");
  });
});

describe("the page's own checks", () => {
  it("are what's required, the length and the port's range, and keep Save off", async () => {
    const saveOperation = await open();
    for (const [label, typed, message] of [
      ["Display name", " ", "Enter a value."],
      ["Display name", "x".repeat(65), "Enter at most 64 characters."],
      ["Address", "", "Enter a value."],
      ["Address", "x".repeat(254), "Enter at most 253 characters."],
      ["Port", "", "Enter a value."],
      ["Port", "0", "Enter a whole number from 1 to 65535."],
      ["Port", "65536", "Enter a whole number from 1 to 65535."],
      ["Port", "80.5", "Enter a whole number."],
    ] as const) {
      await textField(label).setValue(typed);
      expect(textField(label).attributes("aria-invalid")).toBe("true");
      expect(describedBy(label)).toBe(message);
      await press("Save");
      expect(barButton("Save").attributes("aria-disabled")).toBe("true");
      await press("Discard");
    }
    expect(saveOperation).not.toHaveBeenCalled();
  });

  it("count the length without the spaces around it", async () => {
    const saveOperation = await open();
    await textField("Display name").setValue(` ${"x".repeat(64)} `);
    await press("Save");
    expect(saveOperation.mock.calls[0]?.[1]).toEqual({ displayName: "x".repeat(64) });
  });

  it("leave everything else about an address to the hub", async () => {
    const saveOperation = await open();
    await textField("Address").setValue("not an address!");
    await press("Save");
    expect(saveOperation.mock.calls[0]?.[1]).toEqual({ address: "not an address!" });
  });
});

describe("Save", () => {
  it("shows what the hub stored, at once and in the whole page", async () => {
    await open();
    await textField("Display name").setValue("birch");
    await textField("Address").setValue("BIRCH.Example");
    await press("Save");
    // Without a refetch: no time has passed.
    expect(valueOf("Address")).toBe("birch.example");
    expect(page.get("h1").text()).toBe("birch");
    expect(page.get('[data-panel="header"]').text()).toContain("birch.example:7475");
    expect(saveBar().exists()).toBe(false);
  });

  it("isn't undone by a read that began before it", async () => {
    const before = exampleMachine();
    let reads = 0;
    let answerRead: (() => void) | undefined;
    // Not answered at all, so that it can't cover up the earlier read.
    const firstReadAfterSaving = 3;
    const fetchOperation: ScreenDataSources["fetchOperation"] = ({ operation }) => {
      if (operation !== "getMachine") return Promise.resolve(VerifiedRelease);
      reads += 1;
      if (reads === 1) return Promise.resolve(before);
      if (reads >= firstReadAfterSaving) return never();
      return new Promise((resolve) => {
        answerRead = () => {
          resolve(before);
        };
      });
    };
    await open(storeChanges, { fetchOperation });
    await textField("Display name").setValue("birch");
    await pass(RefetchMilliseconds);
    expect(reads).toBe(2);
    await press("Save");
    answerRead?.();
    await flushPromises();
    expect(page.get("h1").text()).toBe("birch");
    expect(valueOf("Display name")).toBe("birch");
  });

  it("is one request for a double click, and says that it's at it", async () => {
    const { save, answer } = heldSave();
    const saveOperation = await open(save);
    await textField("Display name").setValue("birch");
    const button = barButton("Save");
    void button.trigger("click");
    void button.trigger("click");
    await flushPromises();
    expect(saveOperation).toHaveBeenCalledTimes(1);
    expect(button.attributes("aria-disabled")).toBe("true");
    expect(saveBar().text()).toContain("Saving…");
    await answer(exampleMachine({ displayName: "birch" }));
    expect(saveBar().exists()).toBe(false);
  });

  it("leaves what was typed meanwhile as the next change", async () => {
    const { save, answer } = heldSave();
    await open(save);
    await textField("Display name").setValue("birch");
    await textField("Address").setValue("192.0.2.50");
    await press("Save");
    await textField("Display name").setValue("birch two");
    stored = exampleMachine({ displayName: "birch", address: "192.0.2.50" });
    await answer(stored);
    expect(valueOf("Display name")).toBe("birch two");
    expect(saveBar().exists()).toBe(true);
    await press("Discard");
    expect(valueOf("Display name")).toBe("birch");
    expect(valueOf("Address")).toBe("192.0.2.50");
  });

  it("keeps what was typed meanwhile also if it's what was stored before", async () => {
    const { save, answer } = heldSave();
    await open(save);
    await textField("Display name").setValue("birch");
    await press("Save");
    await textField("Display name").setValue("aspen");
    expect(saveBar().exists()).toBe(true);
    stored = exampleMachine({ displayName: "birch" });
    await answer(stored);
    expect(valueOf("Display name")).toBe("aspen");
    expect(barButton("Save").attributes("aria-disabled")).toBeUndefined();
  });

  it("puts what the hub refuses at its fields, the focus in the first, and keeps the rest", async () => {
    const details = new Map([
      ["/port", "No such port."],
      ["/address", "Must be a hostname."],
    ]);
    const saveOperation = await open(() =>
      Promise.reject(new RefusedFieldsError("The hub answered 400.", details)),
    );
    await textField("Display name").setValue("birch");
    await textField("Address").setValue("a b");
    await textField("Port").setValue("1");
    await press("Save");
    expect(describedBy("Address")).toBe("Must be a hostname.");
    expect(describedBy("Port")).toBe("No such port.");
    expect(textField("Address").attributes("aria-invalid")).toBe("true");
    expect(document.activeElement).toBe(textField("Address").element);
    expect(saveBar().find("[role=alert]").exists()).toBe(false);
    expect([valueOf("Display name"), valueOf("Address"), valueOf("Port")]).toEqual([
      "birch",
      "a b",
      "1",
    ]);

    // Gone from a field once that's changed, and Save can be tried again.
    await textField("Address").setValue("a.b");
    expect(describedBy("Address")).toContain("A hostname or an IP address.");
    expect(describedBy("Port")).toBe("No such port.");
    await press("Save");
    expect(saveOperation).toHaveBeenCalledTimes(2);
  });

  it("moves the focus into a group of choices that the hub refuses", async () => {
    const details = new Map([["/chipColor", "No such color."]]);
    await open(() => Promise.reject(new RefusedFieldsError("The hub answered 400.", details)));
    await radio("Teal").setValue();
    await press("Save");
    expect(document.activeElement).toBe(radio("Teal").element);
  });

  it("doesn't blame what was changed while the hub was at it", async () => {
    const { save, fail } = heldSave();
    await open(save);
    await textField("Address").setValue("a b");
    await press("Save");
    await textField("Address").setValue("a.b");
    await fail(new RefusedFieldsError("Refused.", new Map([["/address", "Must be a hostname."]])));
    expect(textField("Address").attributes("aria-invalid")).toBeUndefined();
  });

  it("says at the address that another host has it and the port, until anything changes", async () => {
    const saveOperation = await open(() =>
      Promise.reject(new ConflictError("The hub answered 409 Conflict: Taken.")),
    );
    await textField("Port").setValue("7476");
    await press("Save");
    expect(describedBy("Address")).toBe("Another host already has this address and port.");
    expect(textField("Address").attributes("aria-invalid")).toBe("true");
    expect(document.activeElement).toBe(textField("Address").element);
    expect(saveBar().find("[role=alert]").exists()).toBe(false);
    // It's about the two together, so it goes with a change to either.
    await textField("Port").setValue("7477");
    expect(textField("Address").attributes("aria-invalid")).toBeUndefined();
    await press("Save");
    await textField("Display name").setValue("birch");
    expect(textField("Address").attributes("aria-invalid")).toBeUndefined();
    await press("Save");
    await press("Discard");
    expect(textField("Address").attributes("aria-invalid")).toBeUndefined();
    expect(saveOperation).toHaveBeenCalledTimes(3);
  });

  it("doesn't put a conflict at a field that was changed while the hub was at it", async () => {
    const { save, fail } = heldSave();
    await open(save);
    await textField("Address").setValue("192.0.2.50");
    await press("Save");
    await textField("Address").setValue("192.0.2.51");
    textField("Display name").element.focus();
    await fail(new ConflictError("The hub answered 409 Conflict: Taken."));
    expect(textField("Address").attributes("aria-invalid")).toBeUndefined();
    expect(page.text()).not.toContain("Another host already has this address and port.");
    expect(document.activeElement).toBe(textField("Display name").element);
  });

  // m1/settings-screens, "Errors at fields": named, not as a pointer; and what's
  // below a field's pointer is the field's.
  it("says in the Save bar what isn't about a field of the form", async () => {
    let failure: Error = new RefusedFieldsError(
      "Refused.",
      new Map([
        ["/zone", "Unknown field."],
        ["/address/0", "Not an address."],
      ]),
    );
    await open(() => Promise.reject(failure));
    await textField("Address").setValue("192.0.2.50");
    await press("Save");
    const message = () => saveBar().get("[role=alert]").text();
    expect(message()).toBe("Not saved. The hub refused zone: Unknown field.");
    expect(textField("Address").attributes("aria-invalid")).toBe("true");
    // It's about what was sent, so it goes with the next change.
    await textField("Port").setValue("7476");
    expect(saveBar().find("[role=alert]").exists()).toBe(false);

    const logged = vi.spyOn(console, "error").mockReturnValue(undefined);
    failure = new TypeError("undefined is not a function");
    await press("Save");
    expect(message()).toBe("Not saved. Something went wrong saving it.");
    expect(logged).toHaveBeenCalledWith(failure);
  });
});

// m1/settings-screens, Decisions: "a 404 for an object whose page is open means
// that it's gone", for every object's page.
describe("a host that's gone", () => {
  const createGoneError = () => new NotFoundError("The hub answered 404 Not Found.");
  const dialog = () => document.body.querySelector("[role=alertdialog]");

  it("has the not-found message in place of the page, with what was typed", async () => {
    await open();
    await textField("Address").setValue("192.0.2.50");
    textField("Address").element.focus();
    await change(createGoneError());
    expect(page.text()).toContain("There is no host with this ID.");
    expect(page.find("[data-panel]").exists()).toBe(false);
    expect(saveBar().exists()).toBe(false);
    expect(document.title).toBe("Elohim");
    expect(document.activeElement?.textContent).toBe("There is no host with this ID.");
    // There's nothing left to lose, so nothing asks.
    await page.get("main a, a[href='/hosts']").trigger("click");
    await flushPromises();
    expect(dialog()).toBeNull();
    expect(page.text()).toBe("elsewhere");
  });

  it("closes an open dialog", async () => {
    await open();
    for (const button of page.findAll("button"))
      if (button.text() === "Issue new token") await button.trigger("click");
    await flushPromises();
    expect(dialog()?.textContent).toContain("Issue a new token for aspen?");
    await change(createGoneError());
    expect(dialog()).toBeNull();
    expect(page.text()).toContain("There is no host with this ID.");
  });

  it("closes the question before leaving, and stays to say it", async () => {
    await open();
    await textField("Address").setValue("192.0.2.50");
    const { $router } = page.vm as unknown as { $router: Router };
    const leaving = $router.push("/hosts");
    await flushPromises();
    expect(dialog()?.textContent).toContain("Leave without saving?");
    await change(createGoneError());
    await leaving;
    expect(dialog()).toBeNull();
    expect(page.text()).toContain("There is no host with this ID.");
  });

  it("is noticed by a save, which reads the host again", async () => {
    await open(() => {
      stored = createGoneError();
      return Promise.reject(stored);
    });
    await textField("Address").setValue("192.0.2.50");
    await press("Save");
    // Without a refetch: no time has passed.
    expect(page.text()).toContain("There is no host with this ID.");
  });

  it("comes back only when the hub has it again", async () => {
    await open();
    await change(createGoneError());
    // What the hub can't say meanwhile doesn't bring back a page of old values.
    await change(new PanelLoadError("Couldn't reach the hub."));
    expect(page.text()).toContain("There is no host with this ID.");
    await change(exampleMachine({ displayName: "birch" }));
    expect(page.get("h1").text()).toBe("birch");
  });
});

describe("leaving", () => {
  const dialog = () => document.body.querySelector("[role=alertdialog]");
  async function goTo(path: string) {
    const { $router } = page.vm as unknown as { $router: Router };
    void $router.push(path);
    await flushPromises();
  }

  it("asks with unsaved changes, for another section too", async () => {
    await open();
    await textField("Display name").setValue("birch");
    await page.get('a[href="/hosts/example-01?section=overview"]').trigger("click");
    await flushPromises();
    expect(dialog()?.textContent).toContain("Leave without saving?");
    expect(valueOf("Display name")).toBe("birch");
  });

  it.each(["Save", "Discard"])("doesn't ask after %s", async (action) => {
    await open();
    await textField("Display name").setValue("birch");
    await press(action);
    await goTo("/hosts/example-01?section=overview");
    expect(dialog()).toBeNull();
    expect(page.find('[data-panel="settings"]').exists()).toBe(false);
    await goTo("/hosts");
    expect(page.text()).toBe("elsewhere");
  });

  it("drops what was typed, so that nothing asks any more", async () => {
    await open();
    await textField("Display name").setValue("birch");
    await goTo("/hosts/example-01?section=overview");
    for (const button of dialog()?.querySelectorAll("button") ?? [])
      if (button.textContent.includes("Discard changes and leave")) button.click();
    await pass(0);
    expect(page.find('[data-panel="settings"]').exists()).toBe(false);
    expect(saveBar().exists()).toBe(false);
    await goTo("/hosts/example-01?section=settings");
    expect(valueOf("Display name")).toBe("aspen");
  });
});
