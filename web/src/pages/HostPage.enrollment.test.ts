import { flushPromises, type VueWrapper } from "@vue/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Router } from "vue-router";

import { exampleMachine } from "../fixtures/exampleMachines";
import { fixtureEnd } from "../fixtures/metricSeries";
import { keptBundleOf } from "../hosts/enrollment";
import { PanelLoadError } from "../screens/dataSources";
import {
  createEnrollmentHub,
  type EnrollmentHub,
  enrollmentSources,
  fakeBundle,
  holdAnswers,
  FakeToken,
  mountHostPages,
  NewMachineId,
  waitingMachine,
} from "../testing/enrollmentHub";
import { stubResizeObserver } from "../testing/screenTesting";

// Tests for spec m1/host-screens, AC-11 and AC-12 (task h): Issue new token in
// a host's Settings, and the enrollment banner of a host that was opened, not
// just added.

const RefetchMilliseconds = 15_000;

let hub: EnrollmentHub;
let page: VueWrapper;
let router: Router;

beforeEach(() => {
  vi.useFakeTimers({
    now: fixtureEnd,
    toFake: ["Date", "setTimeout", "clearTimeout", "setInterval", "clearInterval"],
  });
  stubResizeObserver();
  hub = createEnrollmentHub();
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

async function open(section = "settings") {
  ({ wrapper: page, router } = await mountHostPages(
    `/hosts/${NewMachineId}?section=${section}`,
    enrollmentSources(hub),
  ));
}

const token = () => page.get('[data-panel="token"]');
const banner = () => page.get('[data-panel="enrollment"] section');
const dialog = () => document.body.querySelector("[role=alertdialog]");

function button(label: string, within: ParentNode = document.body): HTMLButtonElement {
  for (const candidate of within.querySelectorAll("button"))
    if (candidate.textContent.trim() === label) return candidate;
  throw new Error(`no button "${label}"`);
}
const issueButton = () => button("Issue new token", token().element);
function reasonOf(disabledButton: HTMLButtonElement): string | undefined {
  const id = disabledButton.getAttribute("aria-describedby");
  return id === null ? undefined : (document.getElementById(id)?.textContent ?? undefined);
}
async function press(pressed: HTMLElement) {
  pressed.focus();
  pressed.click();
  await flushPromises();
}
function platformChoice(label: string): HTMLInputElement {
  for (const candidate of token().findAll("label"))
    if (candidate.text() === label) return candidate.get<HTMLInputElement>("input").element;
  throw new Error(`no platform "${label}"`);
}
function settingsField(label: string) {
  const settings = page.get('[data-panel="settings"]');
  for (const candidate of settings.findAll("label")) {
    if (candidate.text() === label)
      return settings.get<HTMLInputElement>(`[id="${candidate.attributes("for") ?? ""}"]`);
  }
  throw new Error(`no field "${label}"`);
}

/** An enrolled host that's up, on Linux. */
function upHost() {
  return exampleMachine({ id: NewMachineId, platform: "linux", tokenState: "used" });
}

describe("Issue new token in Settings", () => {
  it("offers the platforms, the hub's picked, and always asks first", async () => {
    hub.machine = upHost();
    await open();
    expect(token().text()).toContain("Its install bundle shows once, at the top of this page.");
    expect(platformChoice("Linux service (systemd)").checked).toBe(true);
    expect(reasonOf(issueButton())).toBeUndefined();

    await press(issueButton());
    expect(dialog()?.textContent).toContain("Issue a new token for aspen?");
    expect(dialog()?.textContent).toContain(
      "An agent that runs now keeps working until an agent enrolls with the new token. A token that wasn't used yet stops working, and so does its bundle.",
    );
    await press(button("Cancel", dialog() ?? undefined));
    expect(hub.tokenRequests).toEqual([]);
    expect(document.activeElement).toBe(issueButton());
  });

  it("issues it for the platform that's picked, and shows the bundle once at the top, with the focus", async () => {
    hub.machine = upHost();
    await open();
    platformChoice("Windows service").click();
    await flushPromises();
    await press(issueButton());
    await press(button("Issue new token", dialog() ?? undefined));
    await flushPromises();

    expect(hub.tokenRequests).toEqual([{ machineId: NewMachineId, platform: "windows" }]);
    expect(document.activeElement).toBe(banner().element);
    expect(banner().get("[role=status]").text()).toBe("Waiting for the agent");
    expect(banner().text()).toContain("Paste this into Windows PowerShell");
    expect(banner().get("pre").text()).toBe(fakeBundle("windows", 7475).trimEnd());
    expect(banner().text()).toContain(
      "This is a new token: the bundle shown before won't work any more.",
    );
    // The hub's platform follows.
    expect(platformChoice("Windows service").checked).toBe(true);
  });

  it("waits while the page has unsaved changes, which the bundle would miss", async () => {
    hub.machine = upHost();
    await open();
    await settingsField("Port").setValue("7500");
    expect(reasonOf(issueButton())).toBe(
      "Save or discard your changes first: the bundle has the host's port.",
    );
    await press(issueButton());
    expect(dialog()).toBeNull();
  });

  it("asks the platform of a host whose platform the hub doesn't know", async () => {
    hub.machine = { ...upHost(), platform: undefined };
    await open();
    expect(reasonOf(issueButton())).toBe("Pick the platform first.");
    platformChoice("Docker or TrueNAS app").click();
    await flushPromises();
    expect(reasonOf(issueButton())).toBeUndefined();
  });

  it("says why it failed beside the button, in a region that was there before", async () => {
    hub.machine = upHost();
    await open();
    const region = token().get("[role=status]");
    expect(region.text()).toBe("");
    hub.failure = new PanelLoadError("Couldn't reach the hub.");
    await press(issueButton());
    await press(button("Issue new token", dialog() ?? undefined));
    expect(token().get("[role=status]").element).toBe(region.element);
    expect(region.text()).toBe("Couldn't issue a new token. Couldn't reach the hub.");
    expect(document.activeElement).toBe(issueButton());
    expect(keptBundleOf(NewMachineId)).toBeUndefined();
  });
});

/** Issues a new token in Settings, confirming it. */
async function issueInSettings() {
  await press(issueButton());
  await press(button("Issue new token", dialog() ?? undefined));
}

const Down = {
  code: "down",
  severity: "down",
  reason: "The agent doesn't answer the hub.",
} as const;

// Review of task h: the token of a bundle that shows runs out or is refused.
describe("a new token on an enrolled host", () => {
  it.each([
    ["expired", "Token expired"],
    ["rejected", "Token rejected"],
  ] as const)(
    "says it %s on a host that's up, with Issue new token, and not that the agent is up",
    async (tokenState, statusLine) => {
      hub.machine = upHost();
      await open();
      await issueInSettings();
      expect(banner().text()).toContain(FakeToken);
      hub.machine = { ...hub.machine, tokenState };
      await pass(RefetchMilliseconds);

      expect(banner().get("[role=status]").text()).toBe(statusLine);
      expect(banner().classes()).toContain("bg-warning-tint");
      expect(banner().text()).not.toContain(FakeToken);
      expect(button("Issue new token", banner().element)).toBeDefined();
      expect(keptBundleOf(NewMachineId)?.kind).toBe("ended");
    },
  );

  it("says the token expired on a host that's down, and that the agent is up once one used a token", async () => {
    hub.machine = {
      ...upHost(),
      state: "down",
      health: "down",
      healthCause: Down,
      conditions: [Down],
    };
    await open();
    await issueInSettings();
    hub.machine = { ...hub.machine, tokenState: "expired" };
    await pass(RefetchMilliseconds);
    expect(banner().get("[role=status]").text()).toBe("Token expired");
    expect(banner().classes()).toContain("bg-down-tint");

    await press(button("Issue new token", banner().element));
    expect(banner().text()).toContain(FakeToken);
    hub.machine = { ...upHost(), tokenExpiresAt: hub.machine.tokenExpiresAt, tokenState: "used" };
    await pass(RefetchMilliseconds);
    expect(banner().get("[role=status]").text()).toBe("Agent is up");
  });

  it("doesn't say that the agent is up when a newer token from elsewhere ran out", async () => {
    hub.machine = upHost();
    await open();
    await issueInSettings();
    const newer = hub.machine.tokenExpiresAt + 60_000;
    hub.machine = { ...hub.machine, tokenExpiresAt: newer };
    await pass(RefetchMilliseconds);
    expect(banner().get("[role=status]").text()).toBe("This bundle won't work");

    hub.machine = { ...hub.machine, tokenState: "expired" };
    await pass(RefetchMilliseconds);
    expect(page.get('[data-panel="enrollment"]').text()).toBe("");
  });
});

// Review of task h: an answer after the page was left keeps nothing and moves nobody.
describe("a token answered after the page was left", () => {
  it("keeps no bundle, and the page shows none when it's opened again", async () => {
    const release = holdAnswers(hub);
    hub.machine = upHost();
    await open();
    await issueInSettings();
    await router.push("/hosts");
    await flushPromises();
    expect(router.currentRoute.value.path).toBe("/hosts");

    release();
    await flushPromises();
    expect(keptBundleOf(NewMachineId)).toBeUndefined();
    await router.push(`/hosts/${NewMachineId}`);
    await flushPromises();
    expect(banner().text()).not.toContain(FakeToken);
    expect(document.activeElement).not.toBe(banner().element);
  });
});

describe("Save while a token is issued", () => {
  it("waits for it, with the reason, so the bundle has the port that the hub used", async () => {
    const release = holdAnswers(hub);
    hub.machine = upHost();
    await open();
    await issueInSettings();
    await settingsField("Port").setValue("7500");
    expect(reasonOf(button("Save"))).toBe(
      "Wait until the new token is issued: its bundle has the host's port.",
    );

    release();
    await flushPromises();
    expect(reasonOf(button("Save"))).toBeUndefined();
  });
});

describe("leaving with unsaved changes while a bundle shows", () => {
  it("names the bundle too when it arrives while the question is open", async () => {
    const release = holdAnswers(hub);
    hub.machine = upHost();
    await open();
    await issueInSettings();
    await settingsField("Display name").setValue("cedar");
    void router.push("/hosts");
    await flushPromises();
    expect(dialog()?.textContent).toContain("Leave without saving?");

    release();
    await flushPromises();
    expect(dialog()?.textContent).toContain("Leave without saving, and without the bundle?");
    await press(button("Stay", dialog() ?? undefined));
    expect(router.currentRoute.value.path).toBe(`/hosts/${NewMachineId}`);
    expect(banner().text()).toContain(FakeToken);
  });

  it("leaves as asked once nothing would be lost any more", async () => {
    hub.machine = upHost();
    await open();
    await issueInSettings();
    void router.push("/hosts");
    await flushPromises();
    expect(dialog()?.textContent).toContain("Leave without the bundle?");

    hub.machine = { ...hub.machine, tokenState: "used" };
    await pass(RefetchMilliseconds);
    expect(dialog()).toBeNull();
    expect(router.currentRoute.value.path).toBe("/hosts");
  });

  it("asks one question that names both, but only about the changes for another section", async () => {
    hub.machine = upHost();
    await open();
    await issueInSettings();
    await settingsField("Display name").setValue("cedar");

    void router.push(`/hosts/${NewMachineId}?section=overview`);
    await flushPromises();
    expect(dialog()?.textContent).toContain("Leave without saving?");
    await press(button("Keep editing", dialog() ?? undefined));

    void router.push("/hosts");
    await flushPromises();
    expect(dialog()?.textContent).toContain("Leave without saving, and without the bundle?");
    expect(dialog()?.textContent).toContain(
      "You have unsaved changes, and the install bundle is shown only once.",
    );
    await press(button("Discard changes and leave", dialog() ?? undefined));
    expect(router.currentRoute.value.path).toBe("/hosts");
  });
});

describe("the enrollment banner", () => {
  it("says after a reload that the bundle was shown once, with the time left and Issue new token", async () => {
    hub.machine = waitingMachine({ platform: "linux" });
    await open("overview");
    expect(banner().get("[role=status]").text()).toBe("Waiting for the agent");
    expect(banner().text()).toContain("The bundle was shown once, when the token was issued.");
    expect(banner().text()).toContain("About 15 minutes left before the token expires.");
    expect(banner().find("pre").exists()).toBe(false);

    // Without asking first: the token before is of no use to anyone now.
    await press(button("Issue new token", banner().element));
    expect(dialog()).toBeNull();
    expect(hub.tokenRequests).toEqual([{ machineId: NewMachineId, platform: "linux" }]);
    expect(banner().get("pre").text()).toBe(fakeBundle("linux", 7475).trimEnd());
  });

  it("waits for Settings to be saved first", async () => {
    hub.machine = waitingMachine({ platform: "linux" });
    await open();
    await settingsField("Port").setValue("7500");
    expect(reasonOf(button("Issue new token", banner().element))).toBe(
      "Save or discard the changes in Settings first: the bundle has the host's port.",
    );
  });

  it("marks the bundle as not working once the port changes, and shows it again when it's back", async () => {
    hub.machine = upHost();
    await open();
    await press(issueButton());
    await press(button("Issue new token", dialog() ?? undefined));
    expect(banner().text()).toContain(FakeToken);

    await settingsField("Port").setValue("7500");
    await press(button("Save"));
    await flushPromises();
    expect(banner().get("[role=status]").text()).toBe("This bundle won't work");
    expect(banner().text()).toContain(
      "The bundle has port 7475, but the hub now connects to port 7500.",
    );
    expect(banner().text()).not.toContain(FakeToken);

    await settingsField("Port").setValue("7475");
    await press(button("Save"));
    await flushPromises();
    expect(banner().text()).toContain(FakeToken);
  });

  it("has a status line that says the change, and the agent once it's up", async () => {
    hub.machine = waitingMachine();
    await open("overview");
    const line = banner().get("[role=status]");
    expect(line.text()).toBe("Waiting for the agent");
    expect(banner().attributes("aria-labelledby")).toBe(line.attributes("id"));

    hub.machine = { ...upHost(), platform: undefined };
    await pass(RefetchMilliseconds);
    expect(banner().get("[role=status]").element).toBe(line.element);
    expect(line.text()).toBe("Agent is up");
  });

  it("is nothing, with nothing said, for a host that's up from the start", async () => {
    hub.machine = upHost();
    await open("overview");
    expect(page.get('[data-panel="enrollment"]').text()).toBe("");
    expect(banner().classes()).toContain("sr-only");
  });

  it("names a missing setting, and links to where it's set", async () => {
    hub.machine = upHost();
    hub.bundleProblem = { code: "settingMissing", missingSettings: ["hubAddress"] };
    await open();
    await press(issueButton());
    await press(button("Issue new token", dialog() ?? undefined));
    expect(banner().get("[role=status]").text()).toBe("No install bundle");
    expect(banner().text()).toContain("The bundle needs Hub address, which has no value.");
    expect(banner().get("a").attributes("href")).toBe("/settings?section=agent-distribution");
  });

  it("is dropped with the page, so another host's page doesn't show it", async () => {
    hub.machine = upHost();
    await open();
    await press(issueButton());
    await press(button("Issue new token", dialog() ?? undefined));
    void router.push("/hosts");
    await flushPromises();
    await press(button("Leave", dialog() ?? undefined));
    expect(keptBundleOf(NewMachineId)).toBeUndefined();
  });
});
