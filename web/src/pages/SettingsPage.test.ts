import { flushPromises, type VueWrapper } from "@vue/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Router } from "vue-router";

import type { components } from "../api/openapi.gen";
import { fixtureEnd } from "../fixtures/metricSeries";
import {
  type OperationRequest,
  PanelLoadError,
  RefusedFieldsError,
  type ScreenDataSources,
} from "../screens/dataSources";
import { formatMoment } from "../screens/values";
import {
  mountWithScreens,
  never,
  stubResizeObserver,
  testLiveChannel,
  type TestLiveChannel,
  testSources,
} from "../testing/screenTesting";
import { SettingsScreen } from "../testing/settingsScreen";
import SettingsPage from "./SettingsPage.vue";

// Tests for spec m1/settings-screens, AC-3, AC-4 and AC-7, and their Decisions
// ("Settled before building tasks d and e"), from the declaration that the hub
// serves.

type Schemas = components["schemas"];
type Save = ScreenDataSources["saveOperation"];

const ReleaseRefetchMilliseconds = 5000;
const SettingsRefetchMilliseconds = 15_000;

/** What the hub has. A test changes it as another tab, or time, would. */
interface FakeHub {
  settings: Partial<Schemas["Settings"]>;
  release: Partial<Schemas["ReleaseStatus"]>;
  enabledMachineCount: unknown;
  /** What it does with a read instead of answering it. */
  onRead?: (request: OperationRequest, signal: AbortSignal) => Promise<unknown> | undefined;
}

let hub: FakeHub;
let live: TestLiveChannel;
let page: VueWrapper;
let router: Router;
/** The operations read, in order. */
let readOperations: string[];

beforeEach(() => {
  vi.useFakeTimers({
    now: fixtureEnd,
    toFake: ["Date", "setTimeout", "clearTimeout", "setInterval", "clearInterval"],
  });
  stubResizeObserver();
  live = testLiveChannel();
  readOperations = [];
  hub = {
    settings: {
      releaseFilesUrl: "https://releases.example.com/elohim",
      releaseRedirectServers: ["files.example.com:8443"],
      agentImageRepository: "registry.example.com/elohim-agent",
      hubAddress: "192.0.2.10",
      developerMode: false,
    },
    release: { status: "verified", version: "v0.3.0", fetchedAt: fixtureEnd - 60_000 },
    enabledMachineCount: 3,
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

function readHub(request: OperationRequest, signal: AbortSignal): Promise<unknown> {
  readOperations.push(request.operation);
  const answerInstead = hub.onRead?.(request, signal);
  if (answerInstead !== undefined) return answerInstead;
  if (request.operation === "getSettings") return Promise.resolve({ ...hub.settings });
  if (request.operation === "getRelease") return Promise.resolve({ ...hub.release });
  if (request.operation === "getModule" && request.parameters.module === "diagnostics")
    return Promise.resolve({ enabledMachineCount: hub.enabledMachineCount });
  return Promise.reject(new Error(`Settings asked for ${request.operation}.`));
}

/** Stores as the hub does: a changed URL or list also starts the fetch of the release anew. */
const storeChanges: Save = (_, changes) => {
  hub.settings = { ...hub.settings, ...changes };
  if ("releaseFilesUrl" in changes || "releaseRedirectServers" in changes)
    hub.release = { status: "none", version: "v0.3.0" };
  return Promise.resolve({ ...hub.settings });
};

/** Opens a section; `save` is what the hub does with a change, by default storing it. */
async function open(section: string, save: Save = storeChanges) {
  const saveOperation = vi.fn<Save>(save);
  page = await mountWithScreens(
    SettingsPage,
    {},
    testSources({
      fetchScreen: (id) =>
        id === "settings"
          ? Promise.resolve(SettingsScreen)
          : Promise.reject(new Error(`Settings asked for screen ${id}.`)),
      fetchOperation: readHub,
      saveOperation,
    }),
    { path: `/settings?section=${section}`, routePattern: "/settings", live },
  );
  await flushPromises();
  router = (page.vm as unknown as { $router: Router }).$router;
  return saveOperation;
}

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
    /** Stores `changes`, as the hub had all along, and answers. */
    answer: async (changes: Partial<Schemas["Settings"]>) => {
      hub.settings = { ...hub.settings, ...changes };
      fulfill?.({ ...hub.settings });
      await flushPromises();
    },
    fail: async (failure: Error) => {
      reject?.(failure);
      await flushPromises();
    },
  };
}

const NewUrl = "https://releases.example.com/new";

function textField(label: string) {
  for (const candidate of page.findAll("label")) {
    if (candidate.text() === label)
      return page.get<HTMLInputElement>(`[id="${candidate.attributes("for") ?? ""}"]`);
  }
  throw new Error(`no field "${label}"`);
}
const valueOf = (label: string) => textField(label).element.value;
function describedBy(label: string): string {
  return page.get(`[id="${textField(label).attributes("aria-describedby") ?? ""}"]`).text();
}

const saveBar = () => page.find("[data-save-bar]");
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

const dialog = () => document.body.querySelector("[role=alertdialog]");
async function answerDialog(label: string) {
  for (const button of dialog()?.querySelectorAll("button") ?? [])
    if (button.textContent.trim() === label) button.click();
  await flushPromises();
}

async function goTo(path: string) {
  void router.push(path);
  await flushPromises();
}

describe("the sections (AC-3, AC-5)", () => {
  it("are Zones, first, and Agent distribution under Fleet, Backups under Hub (m2/backup AC-12) and Developer mode under Advanced", async () => {
    hub.onRead = ({ operation }) =>
      operation === "listZones" ? Promise.resolve({ zones: [] }) : undefined;
    await open("");
    const texts: string[] = [];
    for (const element of page.get("nav[aria-label=Sections]").findAll("h2, a"))
      texts.push(element.text());
    expect(texts).toEqual([
      ...["Fleet", "Zones", "Agent distribution"],
      ...["Hub", "Backups"],
      ...["Advanced", "Developer mode"],
    ]);
    expect(page.get("nav [aria-current=page]").text()).toBe("Zones");
    expect(page.get("h1").text()).toBe("Settings");
  });

  it("open by the addresses that other pages link to", async () => {
    await open("agent-distribution");
    expect(page.find('[data-panel="distribution"]').exists()).toBe(true);
    await goTo("/settings?section=developer-mode");
    expect(page.find("[role=switch]").exists()).toBe(true);
  });

  // Only a host's page keeps a module's section that isn't there (AC-9's
  // "The section being looked at goes away").
  it("open the first for a module's section, which Settings never has", async () => {
    hub.onRead = ({ operation }) =>
      operation === "listZones" ? Promise.resolve({ zones: [] }) : undefined;
    await open("diagnostics--section");
    expect(page.get("nav [aria-current=page]").text()).toBe("Zones");
    expect(page.find('[data-panel="zones"]').exists()).toBe(true);
  });
});

describe("the form of Agent distribution (AC-3)", () => {
  it("shows what's stored, with nothing to save, and says what each field is", async () => {
    await open("agent-distribution");
    expect(valueOf("Release files URL")).toBe("https://releases.example.com/elohim");
    expect(valueOf("Agent image repository")).toBe("registry.example.com/elohim-agent");
    expect(valueOf("Hub address")).toBe("192.0.2.10");
    expect(saveBar().exists()).toBe(false);
    expect(describedBy("Release files URL")).toContain("https://");
    expect(describedBy("Hub address")).toContain(
      "keep their firewall rule for the old address until a new install bundle is pasted there",
    );
  });

  it("sends what was changed with Save, and an emptied field as null", async () => {
    const saveOperation = await open("agent-distribution");
    await textField("Agent image repository").setValue(" registry.example.com/other ");
    await textField("Hub address").setValue("");
    await press("Save");
    expect(saveOperation.mock.calls).toEqual([
      [
        { operation: "updateSettings", parameters: {} },
        { agentImageRepository: "registry.example.com/other", hubAddress: null },
      ],
    ]);
    expect(saveBar().exists()).toBe(false);
  });

  // m2/release-workflow AC-11: a release build can have a default for these two,
  // which the page doesn't know.
  it("says what an empty field means, and shows the default that the hub then answers with", async () => {
    const defaults = {
      releaseFilesUrl: "https://default.example.com/releases",
      agentImageRepository: "default.example.com/elohim-agent",
    };
    const saveOperation = await open("agent-distribution", () => {
      hub.settings = { ...hub.settings, ...defaults };
      return Promise.resolve({ ...hub.settings });
    });
    for (const label of ["Release files URL", "Agent image repository"]) {
      expect(describedBy(label)).toContain(
        "An empty field means the address that this version comes with, if it has one.",
      );
      await textField(label).setValue("");
    }
    await press("Save");
    expect(saveOperation.mock.calls[0]?.[1]).toEqual({
      releaseFilesUrl: null,
      agentImageRepository: null,
    });
    expect(valueOf("Release files URL")).toBe(defaults.releaseFilesUrl);
    expect(valueOf("Agent image repository")).toBe(defaults.agentImageRepository);
    expect(saveBar().exists()).toBe(false);
  });

  it("shows the hub's error at its field, where the focus goes", async () => {
    const details = new Map([["/hubAddress", "Must be an IP address."]]);
    await open("agent-distribution", () =>
      Promise.reject(new RefusedFieldsError("The hub answered 400.", details)),
    );
    await textField("Hub address").setValue("hub.example.com");
    await press("Save");
    expect(describedBy("Hub address")).toBe("Must be an IP address.");
    expect(textField("Hub address").attributes("aria-invalid")).toBe("true");
    expect(document.activeElement).toBe(textField("Hub address").element);
    expect(valueOf("Hub address")).toBe("hub.example.com");
  });

  it("leaves the focus alone on a refusal once the user has gone on", async () => {
    const { save, fail } = heldSave();
    await open("agent-distribution", save);
    await textField("Hub address").setValue("hub.example.com");
    await press("Save");
    textField("Release files URL").element.focus();
    await fail(
      new RefusedFieldsError("Refused.", new Map([["/hubAddress", "Must be an IP address."]])),
    );
    expect(describedBy("Hub address")).toBe("Must be an IP address.");
    expect(document.activeElement).toBe(textField("Release files URL").element);
  });

  it("asks before leaving with unsaved changes, for the other section too", async () => {
    await open("agent-distribution");
    await textField("Hub address").setValue("192.0.2.11");
    await goTo("/settings?section=developer-mode");
    expect(dialog()?.textContent).toContain("Leave without saving?");
    await answerDialog("Keep editing");
    expect(valueOf("Hub address")).toBe("192.0.2.11");
    await goTo("/hosts");
    expect(dialog()?.textContent).toContain("Leave without saving?");
    await answerDialog("Discard changes and leave");
    expect(page.text()).toBe("elsewhere");
  });

  it("follows another tab where nothing was typed", async () => {
    await open("agent-distribution");
    await textField("Hub address").setValue("192.0.2.11");
    hub.settings = { ...hub.settings, hubAddress: "192.0.2.99", releaseFilesUrl: NewUrl };
    await pass(SettingsRefetchMilliseconds);
    expect(valueOf("Hub address")).toBe("192.0.2.11");
    expect(valueOf("Release files URL")).toBe(NewUrl);
  });

  it("is read again with the release once the live channel is back", async () => {
    await open("agent-distribution");
    live.setState("reconnecting");
    hub.settings = { ...hub.settings, hubAddress: "192.0.2.99" };
    hub.release = { status: "none", version: "v0.4.0" };
    live.setState("live");
    await pass(100);
    expect(valueOf("Hub address")).toBe("192.0.2.99");
    expect(page.get('[data-panel="release"]').text()).toContain("v0.4.0");
  });

  it("doesn't go with the page when it was saved and left", async () => {
    const { save, answer } = heldSave();
    const saveOperation = await open("agent-distribution", save);
    await textField("Hub address").setValue("192.0.2.11");
    await press("Save");
    await goTo("/hosts");
    await answerDialog("Discard changes and leave");
    await answer({ hubAddress: "192.0.2.11" });
    expect(saveOperation).toHaveBeenCalledTimes(1);
    expect(page.text()).toBe("elsewhere");
  });
});

// m2/accounts-and-sessions AC-18.
describe("Redirect servers", () => {
  const DefaultServer = "release-assets.githubusercontent.com";
  const defaultButton = () => {
    for (const button of page.findAll("button"))
      if (button.text() === "Use the default") return button;
    throw new Error('no button "Use the default"');
  };

  it("has the stored servers, one per line, right after the release files URL", async () => {
    hub.settings.releaseRedirectServers = ["files.example.com:8443", "other.example.com"];
    await open("agent-distribution");
    const labels: string[] = [];
    for (const label of page.findAll('[data-panel="distribution"] label'))
      labels.push(label.text());
    expect(labels).toEqual([
      "Release files URL",
      "Redirect servers",
      "Agent image repository",
      "Hub address",
    ]);
    expect(textField("Redirect servers").element.tagName).toBe("TEXTAREA");
    expect(valueOf("Redirect servers")).toBe("files.example.com:8443\nother.example.com");
  });

  it("says what the list is for, and what to mind", async () => {
    await open("agent-distribution");
    for (const text of [
      "that the release files URL may redirect a download to, one per line",
      "At most 10.",
      "Empty allows no other.",
      "Install commands made earlier keep the old list.",
      "Add only servers that you know: the hub and your hosts connect to them.",
    ])
      expect(describedBy("Redirect servers")).toContain(text);
  });

  it("sends the lines as a list with Save, without spaces and empty ones", async () => {
    const saveOperation = await open("agent-distribution");
    await textField("Redirect servers").setValue(" one.example.com \n\ntwo.example.com:8443\n");
    expect(saveOperation).not.toHaveBeenCalled();
    await press("Save");
    expect(saveOperation.mock.calls[0]?.[1]).toEqual({
      releaseRedirectServers: ["one.example.com", "two.example.com:8443"],
    });
    expect(valueOf("Redirect servers")).toBe("one.example.com\ntwo.example.com:8443");
    expect(saveBar().exists()).toBe(false);
    expect(page.get('[data-panel="release"]').text()).toContain("Fetching the hub's release…");
  });

  it("sends an empty list when it's emptied, not the default", async () => {
    const saveOperation = await open("agent-distribution");
    await textField("Redirect servers").setValue("");
    await press("Save");
    expect(saveOperation.mock.calls[0]?.[1]).toEqual({ releaseRedirectServers: [] });
    expect(valueOf("Redirect servers")).toBe("");
    expect(saveBar().exists()).toBe(false);
  });

  it("shows the lines that the hub's number counts when it refuses one", async () => {
    const details = new Map([["/releaseRedirectServers", "Entry 2 isn't a server."]]);
    await open("agent-distribution", () =>
      Promise.reject(new RefusedFieldsError("The hub answered 400.", details)),
    );
    await textField("Redirect servers").setValue("\none.example.com\n\n https://two.example.com");
    await press("Save");
    expect(valueOf("Redirect servers")).toBe("one.example.com\nhttps://two.example.com");
    expect(describedBy("Redirect servers")).toBe("Entry 2 isn't a server.");
    expect(textField("Redirect servers").attributes("aria-invalid")).toBe("true");
    expect(document.activeElement).toBe(textField("Redirect servers").element);
  });

  it("goes back to the default with the button, and Save stores it", async () => {
    const saveOperation = await open("agent-distribution");
    await defaultButton().trigger("click");
    expect(valueOf("Redirect servers")).toBe(DefaultServer);
    expect(defaultButton().attributes("aria-disabled")).toBe("true");
    expect(saveOperation).not.toHaveBeenCalled();
    await press("Save");
    expect(saveOperation.mock.calls[0]?.[1]).toEqual({ releaseRedirectServers: [DefaultServer] });
    expect(saveBar().exists()).toBe(false);
  });

  it("has nothing to save once the button brings back what's stored", async () => {
    hub.settings.releaseRedirectServers = [DefaultServer];
    await open("agent-distribution");
    expect(defaultButton().attributes("aria-disabled")).toBe("true");
    await textField("Redirect servers").setValue("");
    expect(saveBar().exists()).toBe(true);
    await defaultButton().trigger("click");
    expect(saveBar().exists()).toBe(false);
  });
});

describe("Discard during a save", () => {
  it("drops what was typed, and the fields show what's stored if it went through", async () => {
    const { save, answer } = heldSave();
    await open("agent-distribution", save);
    await textField("Hub address").setValue("192.0.2.11");
    await press("Save");
    await press("Discard");
    expect(valueOf("Hub address")).toBe("192.0.2.10");
    expect(saveBar().exists()).toBe(false);
    await answer({ hubAddress: "192.0.2.11" });
    expect(valueOf("Hub address")).toBe("192.0.2.11");
    expect(saveBar().exists()).toBe(false);
  });

  it("drops what the hub then says against it, also in the bar of a new change", async () => {
    const { save, fail } = heldSave();
    await open("agent-distribution", save);
    await textField("Hub address").setValue("hub.example.com");
    await press("Save");
    await press("Discard");
    await textField("Release files URL").setValue(NewUrl);
    await fail(
      new RefusedFieldsError(
        "Refused.",
        new Map([
          ["/hubAddress", "Must be an IP address."],
          ["/other", "Unknown field."],
        ]),
      ),
    );
    expect(valueOf("Hub address")).toBe("192.0.2.10");
    expect(textField("Hub address").attributes("aria-invalid")).toBeUndefined();
    expect(valueOf("Release files URL")).toBe(NewUrl);
    expect(saveBar().find("[role=alert]").exists()).toBe(false);
  });
});

describe("after a write", () => {
  const releaseText = () => page.get('[data-panel="release"]').text();

  it("the release is read again, so a changed URL shows that a fetch is under way", async () => {
    hub.release = { status: "failed", version: "v0.3.0", reason: "notFound" };
    await open("agent-distribution");
    expect(page.find("[data-banner]").exists()).toBe(true);
    await textField("Release files URL").setValue(NewUrl);
    await press("Save");
    // Without a refetch: no time has passed.
    expect(releaseText()).toContain("Fetching the hub's release…");
    expect(page.find("[data-banner]").exists()).toBe(false);
  });

  it("a read of the release that began before it is given up", async () => {
    await open("agent-distribution");
    let answerRead: ((answer: unknown) => void) | undefined;
    hub.onRead = ({ operation }) =>
      operation === "getRelease"
        ? new Promise((resolve) => {
            answerRead = resolve;
          })
        : undefined;
    await textField("Release files URL").setValue(NewUrl);
    await pass(ReleaseRefetchMilliseconds);
    expect(answerRead).toBeDefined();
    hub.onRead = undefined;
    await press("Save");
    answerRead?.({ status: "failed", version: "v0.3.0", reason: "notFound" });
    await flushPromises();
    expect(releaseText()).toContain("Fetching the hub's release…");
  });

  it("everything is read again also when its answer got lost", async () => {
    await open("agent-distribution", (request, changes) =>
      storeChanges(request, changes).then(() =>
        Promise.reject(new PanelLoadError("Couldn't reach the hub.")),
      ),
    );
    await textField("Release files URL").setValue(NewUrl);
    readOperations = [];
    await press("Save");
    expect(readOperations.toSorted()).toEqual(["getRelease", "getSettings"]);
    // What the hub has is what was typed, so nothing is left to save.
    expect(valueOf("Release files URL")).toBe(NewUrl);
    expect(saveBar().exists()).toBe(false);
  });
});

describe("the release status (AC-4)", () => {
  const panel = () => page.get('[data-panel="release"]');
  const banner = () => page.find("[data-banner]");

  it("says the version, that it's verified, when it was fetched, and that it isn't again", async () => {
    await open("agent-distribution");
    expect(panel().text()).toContain("v0.3.0");
    expect(panel().text()).toContain("Verified");
    expect(panel().text()).toContain(formatMoment(fixtureEnd - 60_000));
    expect(panel().text()).toContain("doesn't fetch its release again until it runs another");
    expect(panel().text()).toContain(
      "a release files URL or a list of redirect servers that was changed since isn't checked",
    );
    expect(banner().exists()).toBe(false);
  });

  // By the API's codes, so a new one fails the type check here too.
  const Causes: Record<
    Exclude<Schemas["ReleaseReason"], "developmentBuild" | "notConfigured">,
    string
  > = {
    notFound: "the release files URL has no such file",
    unreachable: "the release files couldn't be reached",
    redirectRefused: "the release files redirected to a server that isn't allowed",
    tooLarge: "a release file is larger than the hub accepts",
    signature: "its signature doesn't match the keys built into the hub",
    versionMismatch: "the release files are of another version than the hub",
    parse: "its manifest isn't valid",
  };

  it.each(Object.entries(Causes))(
    "has a warning above the form with the reason %s, and no button",
    async (reason, cause) => {
      hub.release = {
        status: "failed",
        version: "v0.3.0",
        reason: reason as Schemas["ReleaseReason"],
      };
      await open("agent-distribution");
      expect(banner().text()).toContain(`The hub couldn't get its release: ${cause}.`);
      expect(banner().text()).toContain("keeps trying, about every hour");
      // m2/accounts-and-sessions AC-18: a refused redirect names the field.
      expect(banner().text()).toContain(
        reason === "redirectRefused"
          ? "The hub's log names the server. If it's the right one and uses HTTPS, add it to Redirect servers."
          : "Saving a changed release files URL tries at once.",
      );
      expect(banner().text().includes("Saving a changed list tries at once")).toBe(
        reason === "redirectRefused",
      );
      expect(banner().text()).not.toContain("API");
      expect(panel().find("button").exists()).toBe(false);
      expect(panel().text()).toContain("v0.3.0");
      expect(panel().text()).toContain("Not verified");
      const form = page.get('[data-panel="distribution"]').element;
      const formPosition = banner().element.compareDocumentPosition(form);
      expect(formPosition & Node.DOCUMENT_POSITION_FOLLOWING).not.toBe(0);
    },
  );

  it("has the banner without a cause that it doesn't know, and shows no code", async () => {
    hub.release = { status: "failed", version: "v0.3.0", reason: "constructor" as "parse" };
    await open("agent-distribution");
    expect(banner().text()).toContain("The hub couldn't get its release.");
    expect(banner().text()).not.toContain("constructor");
  });

  it.each([
    ["without a URL", "notConfigured", "The hub needs a release files URL"],
    ["on a development build", "developmentBuild", "This hub is a development build"],
  ] as const)("is plain text %s, and no banner", async (_, reason, text) => {
    hub.release = { status: "none", version: "dev", reason };
    await open("agent-distribution");
    expect(panel().text()).toContain(text);
    expect(panel().text()).toContain("dev");
    expect(banner().exists()).toBe(false);
  });

  it("follows a fetch every 5 seconds", async () => {
    hub.release = { status: "none", version: "v0.3.0" };
    await open("agent-distribution");
    expect(panel().text()).toContain("Fetching the hub's release…");
    hub.release = { status: "verified", version: "v0.3.0", fetchedAt: fixtureEnd };
    await pass(ReleaseRefetchMilliseconds);
    expect(panel().text()).toContain("Verified");
    expect(panel().text()).not.toContain("Fetching");
  });
});

describe("Developer mode (AC-7)", () => {
  const toggle = () => page.get<HTMLElement>("[role=switch]");
  const isOn = () => toggle().attributes("aria-checked") === "true";
  const failureText = () => page.get('[data-panel="developer-mode"] [role=status]').text();
  async function click() {
    toggle().element.focus();
    await toggle().trigger("click");
    await flushPromises();
  }

  it("says what it does", async () => {
    await open("developer-mode");
    const hintId = toggle().attributes("aria-describedby") ?? "";
    expect(page.get(`[id="${hintId}"]`).text()).toContain(
      "Offers the diagnostics module on every host",
    );
    expect(isOn()).toBe(false);
  });

  it("turns on at once, without Save or a question", async () => {
    const saveOperation = await open("developer-mode");
    await click();
    expect(saveOperation.mock.calls).toEqual([
      [{ operation: "updateSettings", parameters: {} }, { developerMode: true }],
    ]);
    expect(isOn()).toBe(true);
    expect(dialog()).toBeNull();
    expect(saveBar().exists()).toBe(false);
  });

  it("shows the position asked for and is disabled while the hub is asked", async () => {
    const { save, answer } = heldSave();
    const saveOperation = await open("developer-mode", save);
    await click();
    expect(isOn()).toBe(true);
    expect(toggle().attributes("aria-disabled")).toBe("true");
    // Also when the page reads the settings meanwhile, which the hub hasn't changed yet.
    await pass(SettingsRefetchMilliseconds);
    expect(isOn()).toBe(true);
    await click();
    expect(saveOperation).toHaveBeenCalledTimes(1);
    await answer({ developerMode: true });
    expect(isOn()).toBe(true);
    expect(toggle().attributes("aria-disabled")).toBeUndefined();
  });

  it("goes back with the reason beside it when it's refused, and reads the settings again", async () => {
    await open("developer-mode", () =>
      Promise.reject(new PanelLoadError("The hub answered 500 Internal Server Error.")),
    );
    readOperations = [];
    await click();
    expect(isOn()).toBe(false);
    expect(failureText()).toBe(
      "Couldn't turn on developer mode. The hub answered 500 Internal Server Error.",
    );
    expect(readOperations).toEqual(["getSettings"]);
  });

  it("follows the hub when only the answer got lost, without a failure any more", async () => {
    await open("developer-mode", (request, changes) =>
      storeChanges(request, changes).then(() =>
        Promise.reject(new PanelLoadError("Couldn't reach the hub.")),
      ),
    );
    await click();
    expect(isOn()).toBe(true);
    expect(failureText()).toBe("");
  });

  it("lets a failure go with the next try", async () => {
    const { save, fail } = heldSave();
    await open("developer-mode", save);
    await click();
    await fail(new PanelLoadError("Couldn't reach the hub."));
    expect(failureText()).toContain("Couldn't reach the hub.");
    await click();
    expect(failureText()).toBe("");
  });

  it("follows another tab", async () => {
    await open("developer-mode");
    hub.settings = { ...hub.settings, developerMode: true };
    await pass(SettingsRefetchMilliseconds);
    expect(isOn()).toBe(true);
  });

  describe("turning it off", () => {
    beforeEach(() => {
      hub.settings = { ...hub.settings, developerMode: true };
    });

    it.each([
      [0, "No host has the diagnostics module enabled."],
      [1, "1 host has the diagnostics module enabled."],
      [3, "3 hosts have the diagnostics module enabled."],
      [undefined, "The hub couldn't say how many hosts"],
      ["<b>2</b>", "The hub couldn't say how many hosts"],
      [-1, "The hub couldn't say how many hosts"],
      [1.5, "The hub couldn't say how many hosts"],
    ])("asks first and names how many hosts have the module (%s)", async (count, text) => {
      hub.enabledMachineCount = count;
      const saveOperation = await open("developer-mode");
      await click();
      expect(dialog()?.textContent).toContain("Turn off developer mode?");
      expect(dialog()?.textContent).toContain(text);
      expect(dialog()?.textContent).toContain("Turning developer mode on again doesn't enable it.");
      expect(saveOperation).not.toHaveBeenCalled();
      expect(isOn()).toBe(true);
      await answerDialog("Turn off developer mode");
      expect(saveOperation.mock.calls[0]?.[1]).toEqual({ developerMode: false });
      expect(isOn()).toBe(false);
      expect(dialog()).toBeNull();
    });

    it("asks for the count each time", async () => {
      await open("developer-mode");
      await click();
      await answerDialog("Cancel");
      hub.enabledMachineCount = 4;
      await click();
      expect(dialog()?.textContent).toContain("4 hosts have");
    });

    it("changes nothing with Cancel", async () => {
      const saveOperation = await open("developer-mode");
      await click();
      await answerDialog("Cancel");
      expect(dialog()).toBeNull();
      expect(isOn()).toBe(true);
      expect(toggle().attributes("aria-disabled")).toBeUndefined();
      expect(saveOperation).not.toHaveBeenCalled();
    });

    it("still asks when the count can't be read", async () => {
      await open("developer-mode");
      hub.onRead = ({ operation }) =>
        operation === "getModule"
          ? Promise.reject(new PanelLoadError("The hub answered 500."))
          : undefined;
      await click();
      expect(dialog()?.textContent).toContain("The hub couldn't say how many hosts");
    });

    it("still asks when the count doesn't come", async () => {
      // The browser's own timer isn't faked.
      const timeLimitController = new AbortController();
      const timeoutSpy = vi
        .spyOn(AbortSignal, "timeout")
        .mockReturnValue(timeLimitController.signal);
      await open("developer-mode");
      hub.onRead = ({ operation }, signal) =>
        operation === "getModule"
          ? new Promise((_, reject) => {
              signal.addEventListener("abort", () => {
                reject(new DOMException("Given up.", "AbortError"));
              });
            })
          : undefined;
      await click();
      expect(timeoutSpy).toHaveBeenCalledWith(5000);
      expect(dialog()).toBeNull();
      expect(toggle().attributes("aria-disabled")).toBe("true");
      timeLimitController.abort();
      await flushPromises();
      expect(dialog()?.textContent).toContain("The hub couldn't say how many hosts");
    });

    it.each(["/settings?section=agent-distribution", "/hosts"])(
      "opens no dialog and changes nothing once the page is left for %s while the count is read",
      async (path) => {
        const saveOperation = await open("developer-mode");
        let answerCount: ((answer: unknown) => void) | undefined;
        let countSignal: AbortSignal | undefined;
        hub.onRead = ({ operation }, signal) => {
          if (operation !== "getModule") return undefined;
          countSignal = signal;
          return new Promise((resolve) => {
            answerCount = resolve;
          });
        };
        await click();
        await goTo(path);
        expect(countSignal?.aborted).toBe(true);
        answerCount?.({ enabledMachineCount: 1 });
        await flushPromises();
        expect(dialog()).toBeNull();
        expect(saveOperation).not.toHaveBeenCalled();
      },
    );

    it("goes through once it was confirmed, also if the page is left", async () => {
      const { save, answer } = heldSave();
      const saveOperation = await open("developer-mode", save);
      await click();
      await answerDialog("Turn off developer mode");
      await goTo("/settings?section=agent-distribution");
      expect(dialog()).toBeNull();
      expect(saveOperation).toHaveBeenCalledTimes(1);
      await answer({ developerMode: false });
      await goTo("/settings?section=developer-mode");
      expect(isOn()).toBe(false);
    });

    it("closes the dialog when another tab was first", async () => {
      const saveOperation = await open("developer-mode");
      await click();
      expect(dialog()).not.toBeNull();
      hub.settings = { ...hub.settings, developerMode: false };
      await pass(SettingsRefetchMilliseconds);
      expect(dialog()).toBeNull();
      expect(isOn()).toBe(false);
      expect(saveOperation).not.toHaveBeenCalled();
    });

    it("opens no dialog when another tab was first while the count was read", async () => {
      await open("developer-mode");
      hub.onRead = ({ operation }) => (operation === "getModule" ? never() : undefined);
      await click();
      hub.settings = { ...hub.settings, developerMode: false };
      await pass(SettingsRefetchMilliseconds);
      expect(dialog()).toBeNull();
      expect(isOn()).toBe(false);
      expect(toggle().attributes("aria-disabled")).toBeUndefined();
    });
  });
});
