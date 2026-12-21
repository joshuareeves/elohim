import type { QueryClient } from "@tanstack/vue-query";
import { flushPromises, type VueWrapper } from "@vue/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Router } from "vue-router";

import { ExposedZone, PlainZone } from "../fixtures/exampleMachines";
import { fixtureEnd } from "../fixtures/metricSeries";
import { keptBundleOf } from "../hosts/enrollment";
import { ConflictError, PanelLoadError, RefusedFieldsError } from "../screens/dataSources";
import {
  createEnrollmentHub,
  type EnrollmentHub,
  enrollmentSources,
  fakeBundle,
  holdAnswers,
  FakePin,
  FakeToken,
  mountHostPages,
  NewMachineId,
} from "../testing/enrollmentHub";
import { stubResizeObserver } from "../testing/screenTesting";

// Tests for spec m1/host-screens, AC-12 (task h): Add host, the create
// pattern, and the bundle of the first token.

let hub: EnrollmentHub;
let page: VueWrapper;
let router: Router;
let queryClient: QueryClient;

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

/** Opens Add host from Hosts, as its button does. */
async function open() {
  ({ wrapper: page, router, queryClient } = await mountHostPages("/hosts", enrollmentSources(hub)));
  await router.push("/hosts/new");
  await flushPromises();
}

const form = () => page.get('[data-panel="add-host"]');
const saveBar = () => page.find("[data-save-bar]");
const banner = () => page.get('[data-panel="enrollment"] section');
const dialog = () => document.body.querySelector("[role=alertdialog]");

function textField(label: string) {
  for (const candidate of form().findAll("label")) {
    if (candidate.text() === label)
      return form().get<HTMLInputElement>(`[id="${candidate.attributes("for") ?? ""}"]`);
  }
  throw new Error(`no field "${label}"`);
}
function radio(label: string) {
  for (const candidate of form().findAll("[role=radiogroup] label")) {
    if (candidate.text().replace(/^■\s*/, "") === label)
      return candidate.get<HTMLInputElement>("input");
  }
  throw new Error(`no choice "${label}"`);
}
function describedBy(label: string): string {
  return form()
    .get(`[id="${textField(label).attributes("aria-describedby") ?? ""}"]`)
    .text();
}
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
function reasonOf(label: string): string | undefined {
  const id = barButton(label).attributes("aria-describedby");
  return id === undefined ? undefined : (document.getElementById(id)?.textContent ?? undefined);
}

async function answer(label: string) {
  for (const button of dialog()?.querySelectorAll("button") ?? [])
    if (button.textContent.trim() === label) button.click();
  await flushPromises();
}

/** Goes to `path` as a link does, without waiting: the page may ask first. */
async function leaveTo(path: string) {
  void router.push(path);
  await flushPromises();
}

async function fillIn(displayName = "birch", address = "birch.example.com") {
  await textField("Display name").setValue(displayName);
  await textField("Address").setValue(address);
}

async function addHost() {
  await open();
  await fillIn();
  await press("Save");
  await flushPromises();
}

/** All that `storage` holds, keys and values. */
function storedText(storage: Storage): string {
  const entries: string[] = [];
  for (let index = 0; index < storage.length; index++) {
    const key = storage.key(index) ?? "";
    entries.push(`${key}=${storage.getItem(key) ?? ""}`);
  }
  return entries.join("\n");
}

describe("the empty page", () => {
  it("is a host's page with the Save bar from the start, which says why Save waits", async () => {
    await open();
    expect(page.get("h1").text()).toBe("Add host");
    expect(document.title).toContain("Add host");
    expect(saveBar().text()).toContain("Save to add it.");
    expect(reasonOf("Save")).toBe("Fill in Display name and Address first.");
    await textField("Display name").setValue("birch");
    expect(reasonOf("Save")).toBe("Fill in Address first.");
    await textField("Address").setValue("birch.example.com");
    expect(reasonOf("Save")).toBeUndefined();
  });

  it("starts with the port, Docker and the color that the hub would pick", async () => {
    await open();
    expect(textField("Port").element.value).toBe("7475");
    expect(radio("Docker or TrueNAS app").element.checked).toBe(true);
    expect(radio("Violet").element.checked).toBe(true);
    expect(describedBy("Address")).toBe("A hostname or an IP address.");
  });

  it("says first what a field needs over what's still to be filled in", async () => {
    await open();
    await textField("Port").setValue("0");
    expect(reasonOf("Save")).toBe("Fix the highlighted fields first.");
  });

  it("says why Save waits when the hosts couldn't be read for the form", async () => {
    const sources = enrollmentSources(hub);
    ({ wrapper: page, router } = await mountHostPages("/hosts", {
      ...sources,
      fetchOperation: (request, signal) =>
        request.operation === "listMachines"
          ? Promise.reject(new PanelLoadError("Couldn't reach the hub."))
          : sources.fetchOperation(request, signal),
    }));
    await router.push("/hosts/new");
    await flushPromises();
    expect(reasonOf("Save")).toBe("The form couldn't load. Couldn't reach the hub.");
  });

  it("goes back to Hosts with Discard, without asking", async () => {
    await open();
    await fillIn();
    await press("Discard");
    expect(router.currentRoute.value.path).toBe("/hosts");
    expect(dialog()).toBeNull();
    expect(hub.registrations).toEqual([]);
  });

  it("asks before it's left with what was typed", async () => {
    await open();
    await fillIn();
    await leaveTo("/hosts");
    expect(dialog()?.textContent).toContain("Leave without saving?");
  });
});

describe("Save", () => {
  it("registers the host with what was typed, and the color only if it was picked", async () => {
    await addHost();
    expect(hub.registrations).toEqual([
      { displayName: "birch", address: "birch.example.com", port: 7475, platform: "docker" },
    ]);
  });

  // m1/settings-screens AC-6.
  it("sends the zone that was picked, after Port, from the hub's zones", async () => {
    hub.zones = [ExposedZone, PlainZone];
    await open();
    await fillIn();
    const zone = form().get<HTMLSelectElement>("[data-fetched-choices] select");
    expect(zone.findAll("option").map((option) => option.text())).toEqual([
      "No zone",
      "DMZ (exposed)",
      "Lab",
    ]);
    const labels = form()
      .findAll("label")
      .map((label) => label.text());
    expect(labels.indexOf("Zone")).toBe(labels.indexOf("Port") + 1);
    await zone.setValue(ExposedZone.id);
    await press("Save");
    expect(hub.registrations).toEqual([
      {
        displayName: "birch",
        address: "birch.example.com",
        port: 7475,
        platform: "docker",
        zoneId: ExposedZone.id,
      },
    ]);
  });

  // m1/settings-screens AC-6, "The zone field": a zone deleted elsewhere.
  it("says at the zone that the hub has no such zone, and reads the zones again", async () => {
    hub.zones = [ExposedZone, PlainZone];
    await open();
    await fillIn();
    const zone = form().get<HTMLSelectElement>("[data-fetched-choices] select");
    await zone.setValue(ExposedZone.id);
    hub.zones = [PlainZone];
    hub.failure = new RefusedFieldsError(
      "The hub answered 400 Bad Request.",
      new Map([["/zoneId", "No zone has this ID."]]),
    );
    await press("Save");
    expect(zone.attributes("aria-invalid")).toBe("true");
    expect(form().text()).toContain("No zone has this ID.");
    // Read again, with the one picked kept by its last name.
    expect(zone.findAll("option").map((option) => option.text())).toEqual([
      "No zone",
      "Lab",
      "DMZ (exposed)",
    ]);
  });

  it("sends a color that was picked, and the platform", async () => {
    await open();
    await fillIn();
    await radio("Mint").setValue(true);
    await radio("Linux service (systemd)").setValue(true);
    await textField("Port").setValue("7500");
    await press("Save");
    expect(hub.registrations[0]).toEqual({
      displayName: "birch",
      address: "birch.example.com",
      port: 7500,
      platform: "linux",
      chipColor: "mint",
    });
  });

  it("puts the hub's word on the address at the field", async () => {
    hub.failure = new RefusedFieldsError(
      "The hub answered 400.",
      new Map([["/address", "Enter a hostname or an IP address."]]),
    );
    await open();
    await fillIn("birch", "not an address!");
    await press("Save");
    expect(describedBy("Address")).toBe("Enter a hostname or an IP address.");
    expect(textField("Address").attributes("aria-invalid")).toBe("true");
    expect(document.activeElement).toBe(textField("Address").element);
    expect(router.currentRoute.value.path).toBe("/hosts/new");
  });

  it("says at the address that a host has it and the port, and where to go instead", async () => {
    hub.failure = new ConflictError("The hub answered 409 Conflict.");
    await open();
    await fillIn();
    await press("Save");
    expect(describedBy("Address")).toBe(
      "A host with this address and port is already registered. Open it from Hosts and issue a new token there.",
    );
  });

  // Review of task h: an answer after the page was left keeps nothing and moves nobody.
  it("keeps nothing and stays where the user went, when the hub answers after Add host was left", async () => {
    const release = holdAnswers(hub);
    await open();
    await fillIn();
    await press("Save");
    await leaveTo("/hosts");
    await answer("Discard changes and leave");
    expect(router.currentRoute.value.path).toBe("/hosts");

    release();
    await flushPromises();
    expect(hub.registrations).toHaveLength(1);
    expect(keptBundleOf(NewMachineId)).toBeUndefined();
    expect(router.currentRoute.value.path).toBe("/hosts");
  });

  // Review of task h: Hosts was clicked while Save waited, and the hub answers behind the question.
  it("goes to the new host's page when the hub answers while the question about leaving is open", async () => {
    const release = holdAnswers(hub);
    await open();
    await fillIn();
    await press("Save");
    await leaveTo("/hosts");
    expect(dialog()?.textContent).toContain("Leave without saving?");

    release();
    await flushPromises();
    expect(router.currentRoute.value.path).toBe(`/hosts/${NewMachineId}`);
    expect(dialog()).toBeNull();
    expect(banner().get("pre").text()).toBe(fakeBundle("docker", 7475).trimEnd());
    expect(document.activeElement).toBe(banner().element);

    // Add host was replaced: Back goes to Hosts.
    router.back();
    await flushPromises();
    await answer("Leave");
    expect(router.currentRoute.value.path).toBe("/hosts");
  });

  it("says in the Save bar what isn't about a field", async () => {
    hub.failure = new PanelLoadError("Couldn't reach the hub.");
    await open();
    await fillIn();
    await press("Save");
    expect(saveBar().get("[role=alert]").text()).toBe("Not saved. Couldn't reach the hub.");
  });

  it("puts the host's page in place of Add host, with the bundle in the banner, which has the focus", async () => {
    await addHost();
    expect(router.currentRoute.value.path).toBe(`/hosts/${NewMachineId}`);
    expect(page.get("h1").text()).toBe("birch");
    expect(saveBar().exists()).toBe(false);
    expect(document.activeElement).toBe(banner().element);
    expect(banner().get("[role=status]").text()).toBe("Waiting for the agent");
    expect(banner().text()).toContain("Save this as compose.yaml on the host");
    expect(banner().get("pre").text()).toBe(fakeBundle("docker", 7475).trimEnd());
    expect(banner().text()).toContain("About 15 minutes left before the token expires.");

    // Back goes to Hosts, not to the form.
    router.back();
    await flushPromises();
    expect(dialog()?.textContent).toContain("Leave without the bundle?");
    await answer("Leave");
    expect(router.currentRoute.value.path).toBe("/hosts");
  });
});

describe("the bundle", () => {
  it("is kept in the page's memory only: not in the cache, the address, the history or storage", async () => {
    const logged = [
      vi.spyOn(console, "log"),
      vi.spyOn(console, "info"),
      vi.spyOn(console, "warn"),
      vi.spyOn(console, "error"),
      vi.spyOn(console, "debug"),
    ];
    await addHost();
    expect(banner().text()).toContain(FakeToken);

    const states: unknown[] = [];
    for (const query of queryClient.getQueryCache().getAll()) states.push(query.state);
    for (const mutation of queryClient.getMutationCache().getAll()) states.push(mutation.state);
    const cached = JSON.stringify(states);
    for (const secret of [FakeToken, FakePin]) {
      expect(cached).not.toContain(secret);
      expect(router.currentRoute.value.fullPath).not.toContain(secret);
      expect(JSON.stringify(window.history.state)).not.toContain(secret);
      expect(JSON.stringify(router.options.history.state)).not.toContain(secret);
      expect(storedText(localStorage)).not.toContain(secret);
      expect(storedText(sessionStorage)).not.toContain(secret);
      expect(document.title).not.toContain(secret);
    }
    for (const spy of logged) expect(JSON.stringify(spy.mock.calls)).not.toContain(FakeToken);
  });

  it("is gone once the page is left", async () => {
    await addHost();
    await leaveTo("/hosts");
    await answer("Leave");
    expect(router.currentRoute.value.path).toBe("/hosts");
    expect(keptBundleOf(NewMachineId)).toBeUndefined();

    await router.push(`/hosts/${NewMachineId}`);
    await flushPromises();
    expect(banner().text()).not.toContain(FakeToken);
    expect(banner().text()).toContain("The bundle was shown once, when the token was issued.");
  });

  it("goes once the agent has used its token, and the line says the agent is up", async () => {
    await addHost();
    if (hub.machine === undefined) throw new Error("not registered");
    hub.machine = {
      ...hub.machine,
      state: "up",
      health: "healthy",
      healthCause: undefined,
      conditions: [],
      tokenState: "used",
    };
    await pass(15_000);
    expect(keptBundleOf(NewMachineId)).toBeUndefined();
    expect(page.get('[data-panel="enrollment"]').text()).toBe("Agent is up");
    expect(page.get('[data-panel="enrollment"] section').classes()).toContain("sr-only");
  });

  it("says when the token expires, with Issue new token that doesn't ask, and the new bundle says so", async () => {
    await addHost();
    if (hub.machine === undefined) throw new Error("not registered");
    await pass(10 * 60_000);
    expect(banner().text()).toContain("About 5 minutes left before the token expires.");
    await pass(5 * 60_000 - 15_000);
    expect(banner().text()).toContain("Less than a minute left before the token expires.");
    await pass(15_000);
    expect(banner().text()).toContain("The token is about to expire.");

    const expired = {
      code: "tokenExpired",
      severity: "down",
      reason: "The token expired before an agent used it.",
    } as const;
    hub.machine = {
      ...hub.machine,
      state: "down",
      health: "down",
      healthCause: expired,
      conditions: [expired],
      tokenState: "expired",
    };
    await pass(15_000);
    expect(banner().get("[role=status]").text()).toBe("Token expired");
    expect(banner().text()).not.toContain(FakeToken);
    // The focus was in the banner, so it goes to its button.
    const issueButton = banner().get("button");
    expect(document.activeElement).toBe(issueButton.element);

    await issueButton.trigger("click");
    await flushPromises();
    expect(dialog()).toBeNull();
    expect(hub.tokenRequests).toEqual([{ machineId: NewMachineId, platform: "docker" }]);
    expect(banner().get("[role=status]").text()).toBe("Waiting for the agent");
    expect(banner().text()).toContain(
      "This is a new token: the bundle shown before won't work any more.",
    );
    expect(document.activeElement).toBe(banner().element);
  });

  it("isn't asked about when switching to Settings, but is before reloading", async () => {
    await addHost();
    await router.push(`/hosts/${NewMachineId}?section=settings`);
    await flushPromises();
    expect(dialog()).toBeNull();
    expect(banner().text()).toContain(FakeToken);

    const unload = new Event("beforeunload", { cancelable: true });
    window.dispatchEvent(unload);
    expect(unload.defaultPrevented).toBe(true);
  });

  it("is still asked about after Copy", async () => {
    const writeText = vi.fn(() => Promise.resolve());
    vi.stubGlobal("navigator", { clipboard: { writeText } });
    await addHost();
    for (const button of banner().findAll("button"))
      if (button.text().startsWith("Copy")) await button.trigger("click");
    await flushPromises();
    expect(writeText).toHaveBeenCalledWith(fakeBundle("docker", 7475));

    await leaveTo("/hosts");
    expect(dialog()?.textContent).toContain(
      "The install bundle is shown only once. Once you leave, the agent needs a new token, with a new bundle.",
    );
    await answer("Stay");
    expect(router.currentRoute.value.path).toBe(`/hosts/${NewMachineId}`);
    expect(banner().text()).toContain(FakeToken);
  });

  it.each([
    [
      "a setting",
      { code: "settingMissing", missingSettings: ["releaseFilesUrl"] },
      "The bundle needs Release files URL, which has no value.",
    ],
    [
      "a development build",
      { code: "noVerifiedRelease", missingSettings: [], releaseReason: "developmentBuild" },
      "This hub is a development build, so it has no release to install the agent from.",
    ],
  ])("says why there's none, for %s, without asking before leaving", async (_, problem, text) => {
    hub.bundleProblem = problem;
    await addHost();
    expect(banner().get("[role=status]").text()).toBe("No install bundle");
    expect(banner().text()).toContain(text);
    expect(banner().find("pre").exists()).toBe(false);
    await leaveTo("/hosts");
    expect(dialog()).toBeNull();
  });
});
