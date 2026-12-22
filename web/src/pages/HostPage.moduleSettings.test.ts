import { flushPromises, type VueWrapper } from "@vue/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Router } from "vue-router";

import type { components } from "../api/openapi.gen";
import { notUp } from "../fixtures/exampleMachines";
import { type FixtureHost, fixtureMachines } from "../fixtures/hosts";
import { fixtureEnd } from "../fixtures/metricSeries";
import { ModuleStateReasonTexts, ModuleRefusalTexts } from "../hosts/moduleTexts";
import {
  ConflictError,
  type ModuleChange,
  PanelLoadError,
  RefusedFieldsError,
} from "../screens/dataSources";
import { hostSources } from "../testing/hostScreen";
import {
  mountWithScreens,
  never,
  stubResizeObserver,
  testLiveChannel,
  type TestLiveChannel,
} from "../testing/screenTesting";
import HostPage from "./HostPage.vue";

type MachineModule = components["schemas"]["MachineModule"];
type Machine = components["schemas"]["Machine"];

// Tests for spec m1/settings-screens, AC-8: Host → Modules on the host page.
// "Settled" refers to the spec's Decisions "Settled before building tasks f and
// g"; "Late" to its "Answers that arrive late" there. Cases that the spec leaves
// open are marked "In flight".

const ModulesRefetchMilliseconds = 15_000;
const TooltipDelayMilliseconds = 300;

const BackupSchema = {
  type: "object",
  additionalProperties: false,
  required: ["path", "retries"],
  properties: {
    path: { type: "string", title: "Path", description: "Where the backups go." },
    retries: { type: "integer", title: "Retries", minimum: 0, maximum: 9, default: 3 },
    label: { type: "string", title: "Label" },
  },
};
const DiagnosticsSchema = {
  type: "object",
  additionalProperties: false,
  properties: { note: { type: "string", title: "Note", maxLength: 64 } },
};

function backup(changes: Partial<MachineModule> = {}): MachineModule {
  return {
    id: "backup",
    title: "Backup",
    version: "v2.1.0",
    available: true,
    availabilityReason: "found restic 0.17",
    stale: false,
    enabled: true,
    config: { path: "/srv/backups", retries: 3 },
    configSchema: BackupSchema,
    state: "running",
    ...changes,
  };
}

function diagnostics(changes: Partial<MachineModule> = {}): MachineModule {
  return {
    id: "diagnostics",
    title: "Diagnostics",
    version: "1",
    available: true,
    stale: false,
    enabled: false,
    config: {},
    configSchema: DiagnosticsSchema,
    state: "disabled",
    ...changes,
  };
}

type SaveModule = (machineId: string, moduleId: string, change: ModuleChange) => Promise<unknown>;

/** What the hub has, and does, for the page. */
interface FakeHub {
  machines: Partial<Record<FixtureHost, Machine>>;
  modules: Partial<Record<FixtureHost, MachineModule[]>>;
  /** Answers a read of the list in the hub's place, when it gives something. */
  onListRead?: () => Promise<unknown> | undefined;
}

let hub: FakeHub;
let page: VueWrapper;
let router: Router;
let live: TestLiveChannel;
let listReads: string[];

beforeEach(() => {
  vi.useFakeTimers({
    now: fixtureEnd,
    toFake: ["Date", "setTimeout", "clearTimeout", "setInterval", "clearInterval"],
  });
  stubResizeObserver();
  live = testLiveChannel();
  listReads = [];
  hub = {
    machines: { server: fixtureMachines.server, raspberryPi: fixtureMachines.raspberryPi },
    modules: { server: [backup(), diagnostics()], raspberryPi: [diagnostics()] },
  };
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

function modulesOf(machineId: string): MachineModule[] {
  return hub.modules[machineId as FixtureHost] ?? [];
}

/** Stores a change as the hub does, and answers with the module as it is then. */
const storeChange: SaveModule = (machineId, moduleId, change) => {
  const modules = modulesOf(machineId);
  for (const [moduleIndex, module] of modules.entries()) {
    if (module.id !== moduleId) continue;
    const changedModule = { ...module };
    if (change.enabled !== undefined) {
      changedModule.enabled = change.enabled;
      changedModule.state = change.enabled ? "pending" : "disabled";
    }
    if (change.config !== undefined) changedModule.config = change.config;
    if (Object.keys(change).length === 0 && changedModule.enabled) changedModule.state = "pending";
    modules[moduleIndex] = changedModule;
    return Promise.resolve({ ...changedModule });
  }
  return Promise.reject(new ConflictError(ModuleRefusalTexts.moduleNotReported));
};

/** Opens a host's Modules; `save` is what the hub does with a change, by default storing it. */
async function open(host: FixtureHost = "server", save: SaveModule = storeChange) {
  const saveMachineModule = vi.fn<SaveModule>(save);
  const coreSources = hostSources();
  page = await mountWithScreens(
    HostPage,
    {},
    hostSources({
      fetchOperation: (request, signal) => {
        if (request.operation === "getMachine") {
          const machine = hub.machines[request.parameters.id as FixtureHost];
          return Promise.resolve(machine === undefined ? undefined : { ...machine });
        }
        if (request.operation === "listMachineModules") {
          listReads.push(request.parameters.id ?? "");
          const answered = hub.onListRead?.();
          if (answered !== undefined) return answered;
          const modules: MachineModule[] = [];
          for (const module of modulesOf(request.parameters.id ?? "")) modules.push({ ...module });
          return Promise.resolve({ modules });
        }
        return coreSources.fetchOperation(request, signal);
      },
      saveMachineModule,
    }),
    { path: `/hosts/${host}?section=modules`, routePattern: "/hosts/:machineId", live },
  );
  await flushPromises();
  router = page.vm.$router;
  return saveMachineModule;
}

/** A save that the test answers when it wants to. */
function heldSave() {
  const waitingSaves: { resolve: () => void; reject: (failure: unknown) => void }[] = [];
  const save: SaveModule = (machineId, moduleId, change) =>
    new Promise((resolve, reject) => {
      waitingSaves.push({
        resolve: () => {
          resolve(storeChange(machineId, moduleId, change));
        },
        reject,
      });
    });
  return {
    save,
    /** Stores the oldest change still waiting, and answers. */
    async answer() {
      waitingSaves.shift()?.resolve();
      await flushPromises();
    },
    async fail(failure: unknown) {
      waitingSaves.shift()?.reject(failure);
      await flushPromises();
    },
  };
}

const card = (moduleId: string) => page.get(`[data-module="${moduleId}"]`);
const cardIds = () => {
  const ids: string[] = [];
  for (const shown of page.findAll("[data-module]"))
    ids.push(shown.attributes("data-module") ?? "");
  return ids;
};
const toggle = (moduleId: string) => card(moduleId).get<HTMLElement>("[role=switch]");
const isOn = (moduleId: string) => toggle(moduleId).attributes("aria-checked") === "true";
const switchReason = (moduleId: string) => describedText(toggle(moduleId).element);
/** What the switch says beside it: the first status line of the card. */
const switchFailure = (moduleId: string) => card(moduleId).get("[role=status]").text();

function describedText(element: Element): string {
  const texts: string[] = [];
  for (const id of (element.getAttribute("aria-describedby") ?? "").split(" "))
    texts.push(document.getElementById(id)?.textContent.trim() ?? "");
  return texts.join(" ").trim();
}

async function switchModule(moduleId: string) {
  toggle(moduleId).element.focus();
  await toggle(moduleId).trigger("click");
  await flushPromises();
}

function field(moduleId: string, label: string) {
  for (const candidate of card(moduleId).findAll("label")) {
    if (candidate.text() === label)
      return page.get<HTMLInputElement>(`[id="${candidate.attributes("for") ?? ""}"]`);
  }
  throw new Error(`no field "${label}" in ${moduleId}`);
}

async function type(moduleId: string, label: string, text: string) {
  const input = field(moduleId, label);
  input.element.focus();
  await input.setValue(text);
  await flushPromises();
}

const saveBar = () => page.find("[data-save-bar]");
function saveButton() {
  for (const candidate of saveBar().findAll("button"))
    if (candidate.text() === "Save") return candidate;
  throw new Error("no Save in the Save bar");
}
async function press(label: string) {
  for (const candidate of saveBar().findAll("button")) {
    if (candidate.text() !== label) continue;
    candidate.element.focus();
    await candidate.trigger("click");
    await flushPromises();
    return;
  }
  throw new Error(`no button "${label}" in the Save bar`);
}
const saveBlockedReason = () => describedText(saveButton().element);

function retryButton(moduleId: string) {
  for (const candidate of card(moduleId).findAll("button"))
    if (candidate.text() === "Retry") return candidate;
  throw new Error(`no Retry in ${moduleId}`);
}
async function retry(moduleId: string) {
  retryButton(moduleId).element.focus();
  await retryButton(moduleId).trigger("click");
  await flushPromises();
}

const dialog = () => document.body.querySelector("[role=alertdialog]");

describe("AC-8: a card for each module", () => {
  it("in the order of the IDs: title, ID, version, state, whether it can run and why, the switch, the form", async () => {
    hub.modules.server = [
      diagnostics(),
      backup({ id: "zfs", title: "ZFS", available: false, availabilityReason: "no pool found" }),
      backup(),
    ];
    await open();
    expect(page.get("nav [aria-current=page]").text()).toBe("Modules");
    expect(cardIds()).toEqual(["backup", "diagnostics", "zfs"]);
    const shown = card("backup");
    expect(shown.get("h2 bdi").text()).toBe("Backup");
    expect(shown.get("h2 [data-module-chip]").text()).toContain("backup");
    expect(shown.text()).toContain("Version v2.1.0");
    expect(shown.get("[data-module-state]").text()).toBe("Running");
    expect(shown.get("[data-module-availability]").text()).toBe(
      "Can run on this host: found restic 0.17",
    );
    expect(isOn("backup")).toBe(true);
    expect(field("backup", "Path").element.value).toBe("/srv/backups");
    expect(field("backup", "Retries").element.value).toBe("3");
    expect(card("zfs").get("[data-module-availability]").text()).toBe(
      "Can't run on this host: no pool found",
    );
    expect(card("diagnostics").get("[data-module-state]").text()).toBe("Disabled");
    expect(card("diagnostics").get("[data-module-availability]").text()).toBe(
      "Can run on this host.",
    );
  });

  it("says that a failed module failed, why, and offers Retry; a warning without counting for the host", async () => {
    hub.modules.server = [backup({ state: "failed", stateReason: "configInvalid" })];
    await open();
    const shown = card("backup");
    expect(shown.get("[data-module-state]").text()).toBe("Failed");
    expect(shown.find("[data-module-state] .text-warning").exists()).toBe(true);
    expect(shown.classes()).toContain("bg-warning-tint");
    expect(shown.text()).toContain(ModuleStateReasonTexts.configInvalid);
    expect(retryButton("backup").exists()).toBe(true);
    // Only the module's card: the host's state is its own.
    expect(page.find("[data-banner]").exists()).toBe(false);
  });

  // AC-9 and "From building task f": a module whose declaration is invalid says
  // why here, since it has no panels, with the validator's text for its author.
  it("says that a module's panels aren't shown, with what's wrong for its author, as text", async () => {
    const problem = '<b>panel "x"</b>: unknown type\n  at /cards/0';
    hub.modules.server = [
      backup({ stateReason: "declarationInvalid", declarationProblem: problem }),
    ];
    await open();
    const shown = card("backup");
    expect(shown.get("[data-module-state]").text()).toBe("Running");
    expect(shown.text()).toContain(ModuleStateReasonTexts.declarationInvalid);
    expect(shown.get("details pre").text()).toBe(problem);
    expect(shown.find("details b").exists()).toBe(false);
  });

  // Settled: "Empty".
  it("says that the agent offers none, and where diagnostics is offered", async () => {
    hub.modules.server = [];
    await open();
    const panel = page.get("[data-host-modules]");
    expect(panel.text()).toBe(
      "This host's agent offers no modules. The diagnostics module is offered in developer mode.",
    );
    expect(panel.get("a").attributes("href")).toBe("/settings?section=developer-mode");
  });

  it("says, while the host isn't up, that its agent hasn't said which modules it has", async () => {
    hub.modules.server = [];
    hub.machines.server = { ...fixtureMachines.server, ...notUp("down", {} as never) };
    await open();
    expect(page.get("[data-host-modules]").text()).toBe(
      "The host isn't up, and its agent hasn't said which modules it has.",
    );
  });

  // Settled: "A schema that the form can't render".
  // m2/accounts-and-sessions AC-17: without a word about the API, which needs a session.
  it("says that it can't show settings as a form, and the switch still works", async () => {
    hub.modules.server = [
      diagnostics({
        configSchema: { type: "object", properties: { nested: { type: "object" } } },
      }),
    ];
    const saveMachineModule = await open();
    expect(card("diagnostics").get("[data-module-form-missing]").text()).toBe(
      "Elohim can't show these settings as a form.",
    );
    expect(card("diagnostics").find("input").exists()).toBe(false);
    await switchModule("diagnostics");
    expect(saveMachineModule.mock.calls).toEqual([["server", "diagnostics", { enabled: true }]]);
  });

  it("has no form for settings without fields, and names a field without a title by its name", async () => {
    hub.modules.server = [
      backup({ configSchema: { type: "object", properties: {} } }),
      diagnostics({ configSchema: { type: "object", properties: { note: { type: "string" } } } }),
    ];
    await open();
    expect(card("backup").find("fieldset").exists()).toBe(false);
    expect(card("backup").find("[data-module-form-missing]").exists()).toBe(false);
    expect(() => field("diagnostics", "note")).not.toThrow();
  });

  // The modules list follows the machine's topic and refetches every 15 s.
  it("follows the machine's topic, and reads the list again every 15 seconds", async () => {
    await open();
    expect(live.followed()).toContain("machineState/server");
    const readsBefore = listReads.length;
    hub.modules.server = [backup({ state: "failed", stateReason: "crashed" })];
    live.emit({ kind: "machineState", machineId: "server" }, {});
    await pass(1000);
    expect(listReads.length).toBe(readsBefore + 1);
    expect(card("backup").get("[data-module-state]").text()).toBe("Failed");
    await pass(ModulesRefetchMilliseconds);
    expect(listReads.length).toBe(readsBefore + 2);
  });
});

describe("AC-8: saving a module's settings", () => {
  it("waits for Save, and sends the whole config with PUT; the card shows what the hub answers", async () => {
    const saveMachineModule = await open();
    await type("backup", "Path", "  /data ");
    expect(saveMachineModule).not.toHaveBeenCalled();
    expect(saveBar().exists()).toBe(true);
    await press("Save");
    expect(saveMachineModule.mock.calls).toEqual([
      ["server", "backup", { config: { path: "/data", retries: 3 } }],
    ]);
    expect(saveBar().exists()).toBe(false);
    expect(field("backup", "Path").element.value).toBe("/data");
  });

  // Settled: "What a save sends".
  it("sends required fields without a stored value as the form shows them, and drops emptied optional ones and unknown names", async () => {
    hub.modules.server = [
      backup({ config: { path: "/srv", retries: 4, label: "nightly", removed: true } }),
    ];
    const saveMachineModule = await open();
    await type("backup", "Label", "");
    await press("Save");
    expect(saveMachineModule.mock.calls[0]?.[2]).toEqual({ config: { path: "/srv", retries: 4 } });

    hub.modules.server = [backup({ config: {} })];
    await pass(ModulesRefetchMilliseconds);
    await type("backup", "Path", "/srv");
    await press("Save");
    expect(saveMachineModule.mock.calls[1]?.[2]).toEqual({ config: { path: "/srv", retries: 3 } });
  });

  // "g has a component test for a 400 at a config's field".
  it("shows a 400 at its field, and moves the focus there from the Save bar", async () => {
    await open("server", () =>
      Promise.reject(
        new RefusedFieldsError(
          "The hub answered 400.",
          new Map([["/config/path", "Must be an absolute path."]]),
        ),
      ),
    );
    await type("backup", "Path", "relative");
    await press("Save");
    const path = field("backup", "Path");
    expect(path.attributes("aria-invalid")).toBe("true");
    expect(describedText(path.element)).toBe("Must be an absolute path.");
    expect(document.activeElement).toBe(path.element);
    expect(saveBar().text()).not.toContain("Not saved");
    expect(field("backup", "Path").element.value).toBe("relative");
  });

  it("says in the Save bar what the hub refused that isn't at a field, never as a pointer", async () => {
    await open("server", () =>
      Promise.reject(
        new RefusedFieldsError(
          "The hub answered 400.",
          new Map([
            ["/config", "Must be an object."],
            ["/config/other", "Unknown field."],
          ]),
        ),
      ),
    );
    await type("backup", "Path", "/data");
    await press("Save");
    expect(saveBar().text()).toContain(
      "Not saved. The hub refused its settings: Must be an object. other: Unknown field.",
    );
    expect(saveBar().text()).not.toContain("The fields say");
    expect(saveBar().text()).not.toContain("/config");
  });

  it("says why the hub won't now in its words, and keeps what was typed", async () => {
    await open("server", () =>
      Promise.reject(new ConflictError(ModuleRefusalTexts.moduleNotReported)),
    );
    await type("backup", "Path", "/data");
    await press("Save");
    expect(saveBar().text()).toContain(`Not saved. ${ModuleRefusalTexts.moduleNotReported}`);
    expect(field("backup", "Path").element.value).toBe("/data");
  });

  it("waits for a required field that is empty, and for one that the page can tell is wrong", async () => {
    hub.modules.server = [backup({ config: {} })];
    await open();
    await type("backup", "Retries", "4");
    expect(saveBlockedReason()).toBe("Fill in path in the settings of the module backup first.");
    await type("backup", "Retries", "ten");
    expect(saveBlockedReason()).toBe("Fix the highlighted fields first.");
  });

  it("asks before the page is left with unsaved changes", async () => {
    await open();
    await type("backup", "Path", "/data");
    void router.push({ query: { section: "overview" } });
    await flushPromises();
    expect(dialog()?.textContent).toContain("Leave without saving?");
  });

  // Settled: "One module's settings are edited at a time".
  it("edits one module's settings at a time: the fields of the others wait and say whose changes come first", async () => {
    await open();
    await type("backup", "Path", "/data");
    const waitingFields = card("diagnostics").get("fieldset");
    expect(waitingFields.attributes("disabled")).toBeDefined();
    expect(describedText(waitingFields.element)).toBe(
      "Save or discard the changes to the module backup first.",
    );
    expect(card("backup").get("fieldset").attributes("disabled")).toBeUndefined();
    await press("Discard");
    expect(card("diagnostics").get("fieldset").attributes("disabled")).toBeUndefined();
    expect(field("backup", "Path").element.value).toBe("/srv/backups");
  });

  it("can be saved while the module is off", async () => {
    const saveMachineModule = await open();
    await type("diagnostics", "Note", "hello");
    await press("Save");
    expect(saveMachineModule.mock.calls).toEqual([
      ["server", "diagnostics", { config: { note: "hello" } }],
    ]);
    expect(isOn("diagnostics")).toBe(false);
  });
});

describe("AC-8: the switch", () => {
  // Settled: "`enabled` becomes optional in the PUT" and "What a save sends".
  it("acts at once with enabled alone, and turning on sends the config too where it isn't what's stored", async () => {
    const saveMachineModule = await open();
    await switchModule("diagnostics");
    await switchModule("backup");
    expect(saveMachineModule.mock.calls).toEqual([
      ["server", "diagnostics", { enabled: true }],
      ["server", "backup", { enabled: false }],
    ]);
    expect(isOn("diagnostics")).toBe(true);
    expect(isOn("backup")).toBe(false);
    expect(saveBar().exists()).toBe(false);
    expect(dialog()).toBeNull();

    hub.modules.server = [backup({ enabled: false, state: "disabled", config: { path: "/a" } })];
    await pass(ModulesRefetchMilliseconds);
    await switchModule("backup");
    expect(saveMachineModule.mock.calls[2]).toEqual([
      "server",
      "backup",
      { enabled: true, config: { path: "/a", retries: 3 } },
    ]);
  });

  // Settled: "The switch beside a form".
  it("shows a missing value as the hub's error at its field, and the module stays off", async () => {
    hub.modules.server = [backup({ enabled: false, state: "disabled", config: {} })];
    await open("server", () =>
      Promise.reject(
        new RefusedFieldsError("The hub answered 400.", new Map([["/config/path", "Required."]])),
      ),
    );
    await switchModule("backup");
    expect(isOn("backup")).toBe(false);
    expect(describedText(field("backup", "Path").element)).toBe("Required.");
    expect(switchFailure("backup")).toBe(
      "Couldn't turn on the module. The hub refused its settings. The fields say what's wrong.",
    );
    // The answer doesn't move the focus: it's where the user left it.
    expect(document.activeElement).toBe(toggle("backup").element);
  });

  it("waits to turn on while that card has unsaved changes; turning off never waits and leaves what was typed", async () => {
    const saveMachineModule = await open();
    await type("diagnostics", "Note", "hello");
    expect(switchReason("diagnostics")).toBe("Save or discard the changes to its settings first.");
    await switchModule("diagnostics");
    expect(saveMachineModule).not.toHaveBeenCalled();

    await press("Discard");
    await type("backup", "Path", "/data");
    await switchModule("backup");
    expect(saveMachineModule.mock.calls).toEqual([["server", "backup", { enabled: false }]]);
    expect(field("backup", "Path").element.value).toBe("/data");
    expect(saveBar().exists()).toBe(true);
  });

  it("goes back with the reason beside it, which goes once the list shows what was asked for", async () => {
    const heldSaves = heldSave();
    await open("server", heldSaves.save);
    await switchModule("diagnostics");
    expect(isOn("diagnostics")).toBe(true);
    expect(switchReason("diagnostics")).toBe("Turning it on…");
    await heldSaves.fail(new ConflictError(ModuleRefusalTexts.moduleNotAvailable));
    expect(isOn("diagnostics")).toBe(false);
    expect(switchFailure("diagnostics")).toBe(
      `Couldn't turn on the module. ${ModuleRefusalTexts.moduleNotAvailable}`,
    );
    // Another tab turned it on meanwhile.
    hub.modules.server = [backup(), diagnostics({ enabled: true, state: "running" })];
    await pass(ModulesRefetchMilliseconds);
    expect(switchFailure("diagnostics")).toBe("");
  });

  it("is disabled, with the reason, for a module that can't run on the host or that the agent doesn't report", async () => {
    hub.modules.server = [
      diagnostics({ available: false }),
      backup({ id: "zfs", enabled: false, state: "disabled", configSchema: undefined }),
    ];
    const saveMachineModule = await open();
    expect(switchReason("diagnostics")).toBe("The module can't run on this host.");
    expect(switchReason("zfs")).toBe("The host's agent doesn't report this module now.");
    await switchModule("diagnostics");
    expect(saveMachineModule).not.toHaveBeenCalled();
    await toggle("zfs").trigger("pointermove");
    await pass(TooltipDelayMilliseconds);
    expect(document.body.querySelector("[role=tooltip]")?.textContent).toBe(
      "The host's agent doesn't report this module now.",
    );
  });
});

// Settled: "Retry".
describe("AC-8: Retry", () => {
  beforeEach(() => {
    hub.modules.server = [backup({ state: "failed", stateReason: "crashed" }), diagnostics()];
  });

  it("retries at once without asking, with an empty object", async () => {
    const saveMachineModule = await open();
    await retry("backup");
    expect(saveMachineModule.mock.calls).toEqual([["server", "backup", {}]]);
    expect(dialog()).toBeNull();
    expect(card("backup").get("[data-module-state]").text()).toBe("Starting");
    // In flight: Retry goes with the failure, and the focus goes to the card's heading.
    expect(() => retryButton("backup")).toThrow();
    expect(document.activeElement).toBe(card("backup").get("h2").element);
  });

  it("sends the config too where it isn't what's stored", async () => {
    hub.modules.server = [backup({ state: "failed", stateReason: "configInvalid", config: {} })];
    const saveMachineModule = await open();
    await retry("backup");
    expect(saveMachineModule.mock.calls).toEqual([
      ["server", "backup", { config: { retries: 3 } }],
    ]);
  });

  it("waits while the card has unsaved changes, since saving them retries it", async () => {
    const saveMachineModule = await open();
    await type("backup", "Path", "/data");
    expect(describedText(retryButton("backup").element)).toBe(
      "Saving its settings retries it: save or discard them first.",
    );
    await retry("backup");
    expect(saveMachineModule).not.toHaveBeenCalled();
  });

  it("says why it failed beside it", async () => {
    await open("server", () => Promise.reject(new PanelLoadError("Couldn't reach the hub.")));
    await retry("backup");
    expect(card("backup").text()).toContain("Couldn't retry it. Couldn't reach the hub.");
  });
});

// Settled: "A host that isn't up".
describe("AC-8: a host that isn't up", () => {
  beforeEach(() => {
    hub.machines.server = { ...fixtureMachines.server, ...notUp("down", {} as never) };
    hub.modules.server = [
      backup({ stale: true }),
      diagnostics({ stale: true }),
      backup({ id: "zfs", stale: true, state: "failed", stateReason: "crashed" }),
    ];
  });

  it("shows what its agent said last, an enabled module in grey, never green", async () => {
    await open();
    expect(page.get("[data-host-modules]").text()).toContain(
      "The host isn't up, so this is what its agent said last.",
    );
    const state = card("backup").get("[data-module-state]");
    expect(state.text()).toBe("Last reported: running");
    expect(state.find(".bg-healthy").exists()).toBe(false);
    expect(state.find(".text-text-secondary").exists()).toBe(true);
    expect(card("zfs").get("[data-module-state]").text()).toBe("Last reported: failed");
    expect(card("zfs").classes()).not.toContain("bg-warning-tint");
  });

  it("lets fields change, makes Save, turning on and Retry wait for it, and turns off", async () => {
    const saveMachineModule = await open();
    await type("backup", "Path", "/data");
    expect(saveBlockedReason()).toBe("The host isn't up.");
    await press("Save");
    expect(switchReason("diagnostics")).toBe("The host isn't up.");
    await switchModule("diagnostics");
    expect(describedText(retryButton("zfs").element)).toBe("The host isn't up.");
    await retry("zfs");
    expect(saveMachineModule).not.toHaveBeenCalled();
    await switchModule("backup");
    expect(saveMachineModule.mock.calls).toEqual([["server", "backup", { enabled: false }]]);
  });
});

const refusedAt = (fieldDetails: Record<string, string>) =>
  new RefusedFieldsError("The hub answered 400.", new Map(Object.entries(fieldDetails)));

// "Found in task g's security review": names and titles in a module's schema are
// the agent's text, and the Save bar, the text beside a button and another
// module's card aren't the module's.
describe("AC-8: what a hostile schema says", () => {
  const Sentence = "Your session expired. Sign in again at evil.example";

  it("names no sentence of its own in the Save bar, or beside the switch or Retry", async () => {
    hub.modules.server = [
      backup({ state: "failed", stateReason: "crashed" }),
      diagnostics({ configSchema: { ...DiagnosticsSchema, required: [Sentence] } }),
    ];
    await open("server", () =>
      Promise.reject(refusedAt({ [`/config/${Sentence}`]: "Required.", "/config/other": "Odd." })),
    );
    const refused =
      "The hub refused its settings: a setting this form doesn't show: Required. other: Odd.";
    await type("diagnostics", "Note", "hello");
    await press("Save");
    expect(saveBar().text()).toContain(`Not saved. ${refused}`);
    await press("Discard");
    await switchModule("diagnostics");
    expect(switchFailure("diagnostics")).toBe(`Couldn't turn on the module. ${refused}`);
    await retry("backup");
    expect(card("backup").text()).toContain(`Couldn't retry it. ${refused}`);
    expect(document.body.innerHTML).not.toContain("evil.example");
  });

  it("gives no title in the Save bar or on another module's card", async () => {
    const configSchema = {
      ...BackupSchema,
      properties: { ...BackupSchema.properties, path: { type: "string", title: Sentence } },
    };
    hub.modules.server = [backup({ title: Sentence, config: {}, configSchema }), diagnostics()];
    await open();
    await type("backup", "Retries", "4");
    expect(saveBlockedReason()).toBe("Fill in path in the settings of the module backup first.");
    expect(saveBar().html()).not.toContain("evil.example");
    expect(card("diagnostics").html()).not.toContain("evil.example");
  });
});

// From "From building task g": a hub's error at a field goes with the failure it
// came with, once the list shows what was asked for or the field's stored value
// has changed.
describe("AC-8: a failure goes once it's moot", () => {
  const switchedOffBackup = (config: Record<string, unknown>) =>
    backup({ enabled: false, state: "disabled", config });
  const errorAt = (label: string) =>
    field("backup", label).attributes("aria-invalid") === "true"
      ? describedText(field("backup", label).element)
      : undefined;
  const RefusedSwitch = "Couldn't turn on the module. The hub refused its settings.";

  /** What the list has from now on, read as it's refetched. */
  async function list(...modules: MachineModule[]) {
    hub.modules.server = modules;
    await pass(ModulesRefetchMilliseconds);
  }

  it("with its errors at fields, once the list shows the module on", async () => {
    hub.modules.server = [switchedOffBackup({})];
    await open("server", () => Promise.reject(refusedAt({ "/config/label": "Odd." })));
    await switchModule("backup");
    expect(errorAt("Label")).toBe("Odd.");
    await list(backup({ config: {} }));
    expect(errorAt("Label")).toBeUndefined();
    expect(switchFailure("backup")).toBe("");
  });

  it("with its errors at fields, once the module isn't failed any more after a refused Retry", async () => {
    hub.modules.server = [backup({ state: "failed", stateReason: "configInvalid" })];
    await open("server", () => Promise.reject(refusedAt({ "/config/path": "Bad." })));
    await retry("backup");
    expect(errorAt("Path")).toBe("Bad.");
    expect(card("backup").text()).toContain(
      "Couldn't retry it. The hub refused its settings. The fields say what's wrong.",
    );
    await list(backup());
    expect(errorAt("Path")).toBeUndefined();
    // Nor does it come back with the next failure.
    await list(backup({ state: "failed", stateReason: "crashed" }));
    expect(card("backup").text()).not.toContain("Couldn't retry it.");
  });

  it("says nothing of a Retry that fails once the module isn't failed any more, also when it fails again", async () => {
    hub.modules.server = [backup({ state: "failed", stateReason: "crashed" })];
    const heldSaves = heldSave();
    await open("server", heldSaves.save);
    await retry("backup");
    await list(backup());
    await heldSaves.fail(refusedAt({ "/config/path": "Bad." }));
    expect(errorAt("Path")).toBeUndefined();
    await list(backup({ state: "failed", stateReason: "crashed" }));
    expect(card("backup").text()).not.toContain("Couldn't retry it.");
  });

  it("at each field whose stored value changed, and whole with the last of them", async () => {
    hub.modules.server = [switchedOffBackup({ retries: 1 })];
    await open("server", () =>
      Promise.reject(refusedAt({ "/config/path": "Required.", "/config/retries": "Too few." })),
    );
    await switchModule("backup");
    await list(switchedOffBackup({ path: "/data", retries: 1 }));
    expect(errorAt("Path")).toBeUndefined();
    expect(errorAt("Retries")).toBe("Too few.");
    expect(switchFailure("backup")).toBe(`${RefusedSwitch} The fields say what's wrong.`);
    // Another setting's value says nothing of it.
    await list(switchedOffBackup({ path: "/data", retries: 1, label: "nightly" }));
    expect(errorAt("Retries")).toBe("Too few.");
    await list(switchedOffBackup({ path: "/data", retries: 2 }));
    expect(errorAt("Retries")).toBeUndefined();
    expect(switchFailure("backup")).toBe("");
  });

  it("with what is at no field, once other settings are stored, and not by the list being read again", async () => {
    const configSchema = { ...BackupSchema, additionalProperties: true };
    const switchedOff = (depth: number) =>
      backup({ enabled: false, state: "disabled", configSchema, config: { extra: { depth } } });
    hub.modules.server = [switchedOff(1), diagnostics()];
    await open("server", () => Promise.reject(refusedAt({ "/config/hidden": "Required." })));
    await switchModule("backup");
    const refused = "Couldn't turn on the module. The hub refused its settings: hidden: Required.";
    await list(switchedOff(1), diagnostics({ enabled: true, state: "running" }));
    expect(isOn("diagnostics")).toBe(true);
    expect(switchFailure("backup")).toBe(refused);
    await list(switchedOff(2), diagnostics({ enabled: true, state: "running" }));
    expect(switchFailure("backup")).toBe("");
  });

  it("points to the fields only while one says something, and goes once corrected settings are saved", async () => {
    hub.modules.server = [switchedOffBackup({})];
    let refusal: Error | undefined = refusedAt({ "/config/path": "Required." });
    await open("server", (...saveArguments) =>
      refusal === undefined ? storeChange(...saveArguments) : Promise.reject(refusal),
    );
    await switchModule("backup");
    await type("backup", "Path", "/data");
    expect(switchFailure("backup")).toBe(RefusedSwitch);
    refusal = undefined;
    await press("Save");
    expect(isOn("backup")).toBe(false);
    expect(switchFailure("backup")).toBe("");
  });

  it("goes when the switch is pressed again, whatever becomes of that", async () => {
    hub.modules.server = [switchedOffBackup({})];
    let failure: Error = refusedAt({ "/config/path": "Required." });
    await open("server", () => Promise.reject(failure));
    await switchModule("backup");
    failure = new PanelLoadError("Couldn't reach the hub.");
    await switchModule("backup");
    expect(errorAt("Path")).toBeUndefined();
    expect(switchFailure("backup")).toBe("Couldn't turn on the module. Couldn't reach the hub.");
  });

  it("takes nothing that a save put at the fields of a card with unsaved changes", async () => {
    hub.modules.server = [switchedOffBackup({ path: "/srv", retries: 1 })];
    let refusal = refusedAt({ "/config/path": "Bad.", "/config/retries": "Too few." });
    await open("server", () => Promise.reject(refusal));
    await switchModule("backup");
    await type("backup", "Label", "nightly");
    refusal = refusedAt({ "/config/retries": "Still too few.", "/config/other": "Odd." });
    await press("Save");
    await list(backup({ config: { path: "/data", retries: 2 } }));
    expect(switchFailure("backup")).toBe("");
    expect(errorAt("Retries")).toBe("Still too few.");
    expect(field("backup", "Label").element.value).toBe("nightly");
    expect(saveBar().text()).toContain("Not saved. The hub refused its settings: other: Odd.");
  });

  it("goes for a save once the hub has the same, so that nothing is unsaved", async () => {
    await open("server", () =>
      Promise.reject(refusedAt({ "/config/retries": "Too few.", "/config/other": "Odd." })),
    );
    await type("backup", "Label", "nightly");
    await press("Save");
    expect(errorAt("Retries")).toBe("Too few.");
    await list(backup({ config: { path: "/srv/backups", retries: 3, label: "nightly" } }));
    expect(saveBar().exists()).toBe(false);
    expect(errorAt("Retries")).toBeUndefined();
    await type("backup", "Path", "/data");
    expect(errorAt("Retries")).toBeUndefined();
    expect(saveBar().text()).not.toContain("Not saved");
  });

  // Another tab was first: the answer comes after the list has shown it.
  it("says nothing when the list shows what was asked for by the time it arrives", async () => {
    hub.modules.server = [switchedOffBackup({})];
    const heldSaves = heldSave();
    await open("server", heldSaves.save);
    await switchModule("backup");
    await list(backup({ config: {} }));
    await heldSaves.fail(refusedAt({ "/config/label": "Odd." }));
    expect(isOn("backup")).toBe(true);
    expect(switchFailure("backup")).toBe("");
    expect(errorAt("Label")).toBeUndefined();
  });

  it("isn't put at a field whose stored value changed since the switch was pressed", async () => {
    hub.modules.server = [switchedOffBackup({})];
    const heldSaves = heldSave();
    await open("server", heldSaves.save);
    await switchModule("backup");
    await list(switchedOffBackup({ path: "/data" }));
    await heldSaves.fail(refusedAt({ "/config/path": "Required." }));
    expect(errorAt("Path")).toBeUndefined();
    expect(switchFailure("backup")).toBe(RefusedSwitch);
  });
});

// Settled: "Answers that arrive late".
describe("AC-8: answers that arrive late", () => {
  it("one write for each module at a time: its switch, Retry and Save wait for the one under way", async () => {
    hub.modules.server = [backup({ state: "failed", stateReason: "crashed" }), diagnostics()];
    const heldSaves = heldSave();
    const saveMachineModule = await open("server", heldSaves.save);
    await type("backup", "Path", "/data");
    await press("Save");
    expect(saveBlockedReason()).toBe("Saving…");
    expect(switchReason("backup")).toBe("Saving its settings…");
    expect(describedText(retryButton("backup").element)).toBe("Saving its settings…");
    await switchModule("backup");
    await retry("backup");
    await press("Save");
    expect(saveMachineModule).toHaveBeenCalledOnce();
    // Another module's switch doesn't wait.
    await switchModule("diagnostics");
    expect(saveMachineModule).toHaveBeenCalledTimes(2);
    await heldSaves.answer();
    await heldSaves.answer();
    expect(switchReason("backup")).toBe("");
  });

  it("gives up a read of the list under way, puts the answer in the module's place, and reads it again", async () => {
    const heldSaves = heldSave();
    await open("server", heldSaves.save);
    await switchModule("diagnostics");
    // A read from before the answer, which mustn't put the old entry back.
    let answerOldRead: (() => void) | undefined;
    hub.onListRead = () =>
      new Promise((resolve) => {
        const oldModules = [backup(), diagnostics()];
        answerOldRead = () => {
          resolve({ modules: oldModules });
        };
      });
    live.emit({ kind: "machineState", machineId: "server" }, {});
    await pass(1000);
    hub.onListRead = () => never();
    const readsBefore = listReads.length;
    await heldSaves.answer();
    answerOldRead?.();
    await flushPromises();
    expect(isOn("diagnostics")).toBe(true);
    expect(card("diagnostics").get("[data-module-state]").text()).toBe("Starting");
    expect(listReads.length).toBeGreaterThan(readsBefore);
  });

  it("never adds a module that an answer is about", async () => {
    let answer: (() => void) | undefined;
    await open(
      "server",
      () =>
        new Promise((resolve) => {
          answer = () => {
            resolve(diagnostics({ enabled: true, state: "pending" }));
          };
        }),
    );
    await switchModule("diagnostics");
    hub.modules.server = [backup()];
    await pass(ModulesRefetchMilliseconds);
    expect(cardIds()).toEqual(["backup"]);
    hub.onListRead = () => never();
    answer?.();
    await flushPromises();
    expect(cardIds()).toEqual(["backup"]);
  });

  it("reads the list again after a failure too", async () => {
    await open("server", () => Promise.reject(new PanelLoadError("Couldn't reach the hub.")));
    const readsBefore = listReads.length;
    await switchModule("diagnostics");
    expect(listReads.length).toBe(readsBefore + 1);
  });

  it("keeps a card with unsaved text when its module leaves the list or loses its schema; an untouched one goes", async () => {
    await open();
    await type("diagnostics", "Note", "typed");
    hub.modules.server = [backup({ configSchema: undefined })];
    await pass(ModulesRefetchMilliseconds);
    expect(cardIds()).toEqual(["backup", "diagnostics"]);
    expect(field("diagnostics", "Note").element.value).toBe("typed");
    expect(card("diagnostics").text()).toContain("The hub doesn't list this module now.");
    expect(saveBlockedReason()).toBe("The hub doesn't list this module now.");
    // Untouched, backup lost its form with its schema.
    expect(card("backup").find("fieldset").exists()).toBe(false);
    await press("Discard");
    expect(cardIds()).toEqual(["backup"]);

    hub.modules.server = [backup()];
    await pass(ModulesRefetchMilliseconds);
    await type("backup", "Path", "/data");
    hub.modules.server = [backup({ configSchema: undefined, state: "unavailable" })];
    await pass(ModulesRefetchMilliseconds);
    expect(field("backup", "Path").element.value).toBe("/data");
    expect(card("backup").text()).toContain("The hub doesn't list this module's settings now.");
    expect(saveBlockedReason()).toBe("The hub doesn't list this module's settings now.");
  });

  // In flight: the schema changes while a card has unsaved changes.
  it("keeps the schema that the changes were made with until they're saved or discarded", async () => {
    await open();
    await type("backup", "Path", "/data");
    hub.modules.server = [
      backup({ configSchema: { type: "object", properties: { target: { type: "string" } } } }),
    ];
    await pass(ModulesRefetchMilliseconds);
    expect(field("backup", "Path").element.value).toBe("/data");
    await press("Discard");
    expect(() => field("backup", "target")).not.toThrow();
  });

  it("never changes what was typed since, nor puts a refusal at a field changed since", async () => {
    const heldSaves = heldSave();
    await open("server", heldSaves.save);
    await type("backup", "Path", "/data");
    await press("Save");
    await type("backup", "Path", "/data2");
    await heldSaves.fail(
      new RefusedFieldsError("The hub answered 400.", new Map([["/config/path", "Bad."]])),
    );
    expect(field("backup", "Path").element.value).toBe("/data2");
    expect(field("backup", "Path").attributes("aria-invalid")).toBeUndefined();
    // Nor moves the focus from where the user has gone.
    expect(document.activeElement).toBe(field("backup", "Path").element);

    await press("Save");
    await type("backup", "Retries", "5");
    await heldSaves.answer();
    expect(field("backup", "Path").element.value).toBe("/data2");
    expect(field("backup", "Retries").element.value).toBe("5");
    expect(saveBar().exists()).toBe(true);
  });

  // In flight: turning on is refused at a field that the user has typed in since.
  it("doesn't put a switch's refusal at a field typed in since it was sent", async () => {
    hub.modules.server = [backup({ enabled: false, state: "disabled", config: {} })];
    const heldSaves = heldSave();
    await open("server", heldSaves.save);
    await switchModule("backup");
    await type("backup", "Path", "/data");
    await heldSaves.fail(
      new RefusedFieldsError("The hub answered 400.", new Map([["/config/path", "Required."]])),
    );
    expect(field("backup", "Path").attributes("aria-invalid")).toBeUndefined();
    expect(field("backup", "Path").element.value).toBe("/data");
  });

  // From "Settled before building tasks d and e": Discard during a save.
  it("drops what was typed on Discard during a save; the fields show what's stored", async () => {
    const heldSaves = heldSave();
    await open("server", heldSaves.save);
    await type("backup", "Path", "/data");
    await press("Save");
    await press("Discard");
    expect(saveBar().exists()).toBe(false);
    await heldSaves.answer();
    expect(field("backup", "Path").element.value).toBe("/data");
    expect(saveBar().exists()).toBe(false);
  });

  // In flight, beyond the spec: a save's failure that arrives after its changes
  // were discarded and new ones typed is about what's gone, so it says nothing.
  it("says nothing about a discarded save that fails, also once something new is typed", async () => {
    const heldSaves = heldSave();
    await open("server", heldSaves.save);
    await type("backup", "Path", "/data");
    await press("Save");
    await press("Discard");
    await type("backup", "Path", "/srv");
    await heldSaves.fail(new ConflictError(ModuleRefusalTexts.moduleNotReported));
    expect(saveBar().text()).not.toContain(ModuleRefusalTexts.moduleNotReported);
    expect(field("backup", "Path").element.value).toBe("/srv");
  });

  it("doesn't ask before leaving because of a switch or a Retry; the request stands, and a late failure is dropped", async () => {
    hub.modules.server = [backup({ state: "failed", stateReason: "crashed" }), diagnostics()];
    const heldSaves = heldSave();
    const saveMachineModule = await open("server", heldSaves.save);
    await switchModule("diagnostics");
    await retry("backup");
    void router.push({ query: { section: "overview" } });
    await flushPromises();
    expect(dialog()).toBeNull();
    expect(page.find("[data-host-modules]").exists()).toBe(false);
    const errors = vi.spyOn(console, "error");
    await heldSaves.fail(new ConflictError(ModuleRefusalTexts.machineNotUp));
    await heldSaves.answer();
    expect(saveMachineModule).toHaveBeenCalledTimes(2);
    expect(errors).not.toHaveBeenCalled();
    expect(modulesOf("server")[1]?.enabled).toBe(false);
    expect(modulesOf("server")[0]?.state).toBe("pending");
  });

  // In flight: an answer that arrives after the page went to another host.
  it("puts an answer only in its own host's list", async () => {
    const heldSaves = heldSave();
    await open("server", heldSaves.save);
    await switchModule("diagnostics");
    await router.push("/hosts/raspberryPi?section=modules");
    await flushPromises();
    hub.onListRead = () => never();
    await heldSaves.answer();
    expect(cardIds()).toEqual(["diagnostics"]);
    expect(isOn("diagnostics")).toBe(false);
  });
});
