import { focusManager, type QueryClient } from "@tanstack/vue-query";
import { flushPromises, type VueWrapper } from "@vue/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Router } from "vue-router";

import type { components } from "../api/openapi.gen";
import { exampleFleet, exampleMachine, NeverConnected, notUp } from "../fixtures/exampleMachines";
import { fixtureMachines } from "../fixtures/hosts";
import { fixtureEnd } from "../fixtures/metricSeries";
import { NotFoundError, PanelLoadError, type ScreenDataSources } from "../screens/dataSources";
import { createAppQueryClient } from "../screens/queryClient";
import { FixtureThresholds, HostScreen, hostSources, VerifiedRelease } from "../testing/hostScreen";
import {
  mountWithScreens,
  never,
  stubResizeObserver,
  testLiveChannel,
  type TestLiveChannel,
} from "../testing/screenTesting";
import HostPage from "./HostPage.vue";

// Tests for spec m1/host-screens, AC-7 and AC-8: the host page's header, its
// banners and Update agent, from the declaration that the hub serves.

type Machine = components["schemas"]["Machine"];
type Condition = components["schemas"]["MachineCondition"];

const RefetchMilliseconds = 15_000;
const TooltipDelayMilliseconds = 300;

const Down: Condition = {
  code: "down",
  severity: "down",
  reason: "The agent doesn't answer the hub.",
};
const Updating: Condition = {
  code: "updating",
  severity: "informational",
  reason: "The agent is being updated.",
  since: fixtureEnd - 60_000,
};
const FailedUpdate: Condition = {
  code: "updateFailed",
  severity: "warning",
  reason: "The last update of the agent failed.",
  since: fixtureEnd - 3_600_000,
};

const OldAgent = { version: "v0.2.1", os: "linux", osVersion: "13", osId: "debian" } as const;
const updatableHost = exampleMachine({
  agent: OldAgent as Machine["agent"],
  update: { state: "available", targetVersion: "v0.3.0" },
});
const updatingHost: Machine = {
  ...updatableHost,
  ...notUp("informational", Updating),
  update: { state: "updating", targetVersion: "v0.3.0", startedAt: fixtureEnd - 60_000 },
};
const FailedHost: Machine = {
  ...updatableHost,
  health: "warning",
  healthCause: FailedUpdate,
  conditions: [FailedUpdate],
  update: {
    state: "failed",
    targetVersion: "v0.3.0",
    startedAt: fixtureEnd - 3_700_000,
    failureReason: "downloadFailed",
  },
};
const updatedHost = exampleMachine();

let page: VueWrapper;
let live: TestLiveChannel;
/** What the hub answers for the machine: a machine, or a failure to reject with. */
let answer: unknown;
let release: unknown;

beforeEach(() => {
  vi.useFakeTimers({
    now: fixtureEnd,
    toFake: ["Date", "setTimeout", "clearTimeout", "setInterval", "clearInterval"],
  });
  stubResizeObserver();
  live = testLiveChannel();
  release = VerifiedRelease;
});

afterEach(() => {
  focusManager.setFocused(undefined);
  page.unmount();
  document.body.innerHTML = "";
  localStorage.clear();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

async function pass(milliseconds: number) {
  await vi.advanceTimersByTimeAsync(milliseconds);
  await flushPromises();
}

async function open(
  machine: unknown,
  sources: Partial<ScreenDataSources> = {},
  queryClient?: QueryClient,
) {
  answer = machine;
  page = await mountWithScreens(
    HostPage,
    {},
    hostSources({
      fetchOperation: ({ operation }) => {
        if (operation === "getMeterThresholds") return Promise.resolve(FixtureThresholds);
        const answered = operation === "getRelease" ? release : answer;
        return answered instanceof Error ? Promise.reject(answered) : Promise.resolve(answered);
      },
      fetchMetrics: never,
      ...sources,
    }),
    { path: "/hosts/example-01", routePattern: "/hosts/:machineId", live, queryClient },
  );
  await flushPromises();
}

/** Goes to another page without loading the app again, as a link does. */
async function goTo(path: string) {
  const { $router } = page.vm as unknown as { $router: Router };
  await $router.push(path);
  await flushPromises();
}

/** What the hub answers from now on, and the refetch that gets it. */
async function change(machine: unknown) {
  answer = machine;
  await pass(RefetchMilliseconds);
}

const header = () => page.get('[data-panel="header"]');
const banners = () => page.findAll('[data-panel="problems"] [data-banner]');
/** The first line of each banner. */
function messages(): string[] {
  const texts: string[] = [];
  for (const banner of banners()) texts.push(banner.find("p").text());
  return texts;
}
const dialog = () => document.body.querySelector("[role=alertdialog]");

function button(label: string, within: ParentNode = document.body): HTMLButtonElement {
  for (const candidate of within.querySelectorAll("button"))
    if (candidate.textContent.trim() === label) return candidate;

  throw new Error(`no button "${label}"`);
}
const updateButton = () => button("Update agent", header().element);

/** Why a button is disabled: its accessible description. */
function reasonOf(disabledButton: HTMLButtonElement): string | undefined {
  const id = disabledButton.getAttribute("aria-describedby");
  return id === null ? undefined : (document.getElementById(id)?.textContent ?? undefined);
}

async function press(pressed: HTMLElement) {
  pressed.focus();
  pressed.click();
  await pass(0);
}

/** A requestMachineUpdate that records its calls and answers as told. */
function recordedRequests(respond: () => Promise<void> = () => Promise.resolve()) {
  const requestMachineUpdate = vi.fn<(machineId: string) => Promise<void>>(respond);
  return requestMachineUpdate;
}

/** Opens the page, presses the button and confirms. */
async function updateAgent(machine: Machine, requestMachineUpdate: (id: string) => Promise<void>) {
  await open(machine, { requestMachineUpdate });
  await press(updateButton());
  await press(button("Update agent", dialog() ?? undefined));
}

describe("the header", () => {
  it("has the name, state and every fact (AC-7)", async () => {
    await open(fixtureMachines.server);
    expect(header().get("h1").text()).toBe("server1");
    expect(header().text()).toContain("Linux server");
    expect(header().text()).toContain("Critical");
    expect(header().text().replaceAll("\u00a0", " ")).toContain(
      "Example Rack Server R2 · AMD EPYC 7302P 16-Core Processor · 32 cores · 126 GiB · Debian 13 · server1.example:7475 · Agent v0.3.0 · Up 47 days",
    );
  });

  it("leaves out what it doesn't know", async () => {
    await open(
      exampleMachine({
        ...notUp("informational", {
          code: "waitingForAgent",
          severity: "informational",
          reason: "Waiting.",
        }),
        ...NeverConnected,
        state: "awaitingEnrollment",
      }),
    );
    expect(header().get("p").text()).toBe("192.0.2.21:7475");
    expect(header().text()).toContain("Waiting for agent");
  });

  it("has an IPv6 address in brackets", async () => {
    await open(exampleMachine({ address: "2001:db8::25" }));
    expect(header().text()).toContain("[2001:db8::25]:7475");
  });

  it("says when a host that isn't up was last seen, with the full time by keyboard", async () => {
    await open(
      exampleMachine({
        ...notUp("down", Down),
        uptimeSeconds: 100,
        lastSeenAt: fixtureEnd - 7_500_000,
      }),
    );
    const time = header().get("time");
    expect(header().text()).toContain("Last\u00a0seen\u00a02");
    expect(time.text()).toBe("2\u00a0h\u00a0ago");
    expect(header().text()).not.toContain("Up\u00a0");
    expect(time.attributes("tabindex")).toBe("0");
    (time.element as HTMLElement).focus();
    expect(document.activeElement).toBe(time.element);
    await flushPromises();
    expect(document.body.querySelector("[role=tooltip]")?.textContent).toBe("1 Dec 2026, 09:55");
  });

  it("gives a meter's reason beside the state, and no banner", async () => {
    await open(fixtureMachines.server);
    expect(header().text()).toContain("/var 93% full");
    expect(banners()).toHaveLength(0);
  });

  it("leaves the reason of what has a banner to it", async () => {
    await open(exampleMachine(notUp("down", Down)));
    expect(header().text()).not.toContain(Down.reason);
    expect(banners()).toHaveLength(1);
  });

  // Color means status here: the identity color is for references from elsewhere.
  it("is free of the host's identity color, as are the breadcrumbs and banners", async () => {
    await open({ ...FailedHost, chipColor: "violet" });
    const breadcrumbs = page.get('nav[aria-label="Breadcrumb"]');
    for (const part of [header(), breadcrumbs, page.get('[data-panel="problems"]')]) {
      expect(part.text()).not.toContain("■");
      expect(part.html()).not.toMatch(/identity|violet/);
    }
  });

  // m1/settings-screens AC-6, and the ruling "The zone chip".
  it("has the zone's chip beside the state: purple with words for an exposed one, never a link", async () => {
    await open(
      exampleMachine({
        zoneId: "exampledmzzoneaaaaaaaaaaaa",
        zone: { name: "DMZ", exposed: true },
      }),
    );
    const exposed = header().get("[data-zone-chip]");
    expect(exposed.text()).toBe("DMZ(exposed)");
    expect(exposed.classes()).toContain("text-exposed");
    expect(exposed.find("svg").exists()).toBe(true);
    expect(exposed.find("a").exists()).toBe(false);
    page.unmount();

    await open(
      exampleMachine({
        zoneId: "examplelabzoneaaaaaaaaaaaa",
        zone: { name: "Lab", exposed: false },
      }),
    );
    expect(header().get("[data-zone-chip]").text()).toBe("Lab");
    expect(header().get("[data-zone-chip]").classes()).not.toContain("text-exposed");
    page.unmount();

    await open(exampleMachine());
    expect(header().find("[data-zone-chip]").exists()).toBe(false);
  });

  it("shows agent data as text", async () => {
    const markup = "<img src=x onerror=alert(1)>";
    await open(
      exampleMachine({
        displayName: markup,
        agent: {
          ...OldAgent,
          version: markup,
          hardwareModel: markup,
        } as unknown as Machine["agent"],
      }),
    );
    expect(header().get("h1").text()).toBe(markup);
    expect(header().text()).toContain(`Agent ${markup}`);
    expect(page.find("img").exists()).toBe(false);
  });
});

describe("the page", () => {
  it("has the sections in their groups (AC-7)", async () => {
    await open(updatedHost);
    const sections = page.get('nav[aria-label="Sections"]');
    const texts: string[] = [];
    for (const entry of sections.findAll("h2, a")) texts.push(entry.text());
    expect(texts).toEqual(["System", "Overview", "Host", "Settings", "Modules"]);
  });

  it("keeps header and banners in Settings", async () => {
    await open(FailedHost);
    await page.get('a[href="/hosts/example-01?section=settings"]').trigger("click");
    await flushPromises();
    expect(page.find('[data-panel="settings"]').exists()).toBe(true);
    expect(header().get("h1").text()).toBe("aspen");
    expect(banners()).toHaveLength(1);
    expect(page.find('[data-panel="cpu"]').exists()).toBe(false);
  });

  it("is named after the host, in the browser's tab and the breadcrumbs too", async () => {
    await open(updatedHost);
    expect(page.findAll("h1")).toHaveLength(1);
    expect(document.title).toBe("aspen · Elohim");
    expect(page.get('nav[aria-label="Breadcrumb"]').text()).toMatch(/^Hosts\s*\/\s*aspen$/);
    page.unmount();
    expect(document.title).toBe("Elohim");
  });

  it("says that a host doesn't exist, with a link to Hosts and no panels", async () => {
    await open(new NotFoundError("The hub answered 404 Not Found."), {}, createAppQueryClient());
    expect(page.text()).toContain("There is no host with this ID.");
    expect(page.get('a[href="/hosts"]').text()).toBe("Go to Hosts");
    expect(page.find("[data-panel]").exists()).toBe(false);
    expect(page.find("button").exists()).toBe(false);
    // It isn't asked about again and again.
    answer = updatedHost;
    await pass(4 * RefetchMilliseconds);
    expect(page.text()).toContain("There is no host with this ID.");
  });

  it("doesn't ask again for a host that doesn't exist when the window gets the focus", async () => {
    await open(new NotFoundError("The hub answered 404 Not Found."), {}, createAppQueryClient());
    answer = updatedHost;
    focusManager.setFocused(false);
    focusManager.setFocused(true);
    await pass(0);
    expect(page.text()).toContain("There is no host with this ID.");
  });

  it("has one warning with Retry when the first load failed, and no panels", async () => {
    await open(new PanelLoadError("Couldn't reach the hub."));
    expect(page.findAll("[role=alert]")).toHaveLength(1);
    expect(page.text()).toContain("Couldn't reach the hub.");
    expect(page.find("[data-panel]").exists()).toBe(false);

    answer = updatedHost;
    await press(button("Retry"));
    expect(header().get("h1").text()).toBe("aspen");
    // Retry is gone: the focus goes to the name, and not to nowhere.
    expect(document.activeElement).toBe(header().get("h1").element);
  });

  it("keeps the warning and its Retry while it tries again", async () => {
    await open(new PanelLoadError("Couldn't reach the hub."));
    const retry = button("Retry");
    answer = never();
    await press(retry);
    expect(document.activeElement).toBe(retry);
    expect(reasonOf(retry)).toBe("Trying again…");
    expect(page.text()).toContain("Couldn't reach the hub.");
  });

  it("keeps what's there when a later load fails, and says so once", async () => {
    await open(FailedHost);
    await change(new PanelLoadError("Couldn't reach the hub."));
    expect(header().get("h1").text()).toBe("aspen");
    expect(banners()).toHaveLength(1);
    // The strip, the header and the banners show the same answer.
    expect(page.findAll("[data-stale]")).toHaveLength(1);
    expect(page.get("[data-stale]").text()).toContain("It's from 1 Dec 2026, 12:00.");

    answer = updatedHost;
    await press(button("Retry", page.get("[data-stale]").element));
    expect(page.find("[data-stale]").exists()).toBe(false);
    expect(document.activeElement).toBe(header().get("h1").element);
  });

  it("reads the host once for all its panels, and again every 15 seconds", async () => {
    let reads = 0;
    const sources = hostSources();
    const fetchOperation: ScreenDataSources["fetchOperation"] = (request, signal) => {
      if (request.operation !== "getMachine") return sources.fetchOperation(request, signal);
      reads += 1;
      return Promise.resolve(answer);
    };
    await open(updatedHost, { fetchOperation });
    expect(reads).toBe(1);
    await pass(RefetchMilliseconds);
    expect(reads).toBe(2);
  });

  it("follows the host's topic", async () => {
    await open(updatedHost);
    answer = exampleMachine({ displayName: "renamed" });
    live.emit({ kind: "machineState", machineId: "example-01" }, {});
    await pass(100);
    expect(header().get("h1").text()).toBe("renamed");
  });
});

describe("the banners", () => {
  it("are one for each condition about the connection, at once", async () => {
    const disk: Condition = { code: "diskHigh", severity: "critical", reason: "/var 93% full" };
    await open({
      ...FailedHost,
      health: "critical",
      healthCause: disk,
      conditions: [
        disk,
        { code: "clockSkewed", severity: "warning", reason: "Clock." },
        { code: "metricsDropped", severity: "warning", reason: "Dropped." },
        FailedUpdate,
      ],
    });
    expect(messages()).toEqual([
      "Clock.",
      "Dropped.",
      "The last update of the agent failed. Since 1 Dec 2026, 11:00.",
    ]);
    expect(header().text()).toContain("/var 93% full");
  });

  it("are two for a host that's down after a failed update", async () => {
    await open({ ...FailedHost, ...notUp("down", Down), conditions: [Down, FailedUpdate] });
    expect(messages()).toEqual([
      "The agent doesn't answer the hub. Last seen 1 Dec 2026, 11:59.",
      "The last update of the agent failed. Since 1 Dec 2026, 11:00.",
    ]);
    // A reinstall isn't a button, since it isn't always the fix.
    expect(banners()[0]?.find("button").exists()).toBe(false);
    expect(banners()[0]?.text()).toContain("issue a new token in Settings");
  });

  it("stay the same elements through refetches, so each is announced once", async () => {
    await open(FailedHost);
    const shown = banners()[0]?.element;
    await change({ ...FailedHost, lastSeenAt: fixtureEnd });
    expect(banners()[0]?.element).toBe(shown);
  });

  it("stay the right ones when a newer hub repeats a code and their order changes", async () => {
    const warn = vi.spyOn(console, "warn");
    const kitchen = { code: "onFire", severity: "critical", reason: "Kitchen." };
    const attic = { code: "onFire", severity: "critical", reason: "Attic." };
    const cellar = { code: "underWater", severity: "critical", reason: "Cellar." };
    await open({ ...updatedHost, conditions: [kitchen, attic, cellar] });
    await change({ ...updatedHost, conditions: [cellar, kitchen, attic] });
    expect(messages()).toEqual(["Cellar.", "Kitchen.", "Attic."]);
    // What Vue says of two elements with the same key.
    expect(warn).not.toHaveBeenCalled();
  });

  // Task h: an agent that's waited for has the enrollment banner instead.
  it("are none for an agent that's waited for", async () => {
    await open(exampleFleet[4]);
    expect(banners()).toHaveLength(0);
    expect(page.get('[data-panel="enrollment"]').text()).toContain("Waiting for the agent");
  });

  // Task h ("Known gap"): a banner that comes later is put in a region that was
  // there before it, the same one each time, which a screen reader then says.
  it("come into live regions that are there before them", async () => {
    await open(updatedHost);
    const regions = page.findAll('[data-panel="problems"] [role]');
    expect(regions.map((region) => region.attributes("role"))).toEqual(["alert", "status"]);
    for (const region of regions) expect(region.text()).toBe("");

    await change({ ...FailedHost, ...notUp("down", Down), conditions: [Down, FailedUpdate] });
    const filled = page.findAll('[data-panel="problems"] [role]');
    expect(filled.map(({ element }) => element)).toEqual(regions.map(({ element }) => element));
    expect(filled[0]?.text()).toContain("The agent doesn't answer the hub.");
    expect(filled[1]?.text()).toContain("The last update of the agent failed.");
  });
});

describe("Update agent", () => {
  it("asks first, with both versions, without calling it an upgrade", async () => {
    const requestMachineUpdate = recordedRequests();
    // Elohim went back to an earlier release than the agent's.
    await open(
      { ...updatableHost, update: { state: "available", targetVersion: "v0.1.9" } },
      { requestMachineUpdate },
    );
    expect(reasonOf(updateButton())).toBeUndefined();
    await press(updateButton());
    const text = dialog()?.textContent ?? "";
    expect(text).toContain("Update the agent on aspen?");
    expect(text).toContain("from v0.2.1 to v0.1.9");
    expect(text).toContain("It restarts");
    expect(text).not.toMatch(/upgrade|newer|latest/i);
    expect(requestMachineUpdate).not.toHaveBeenCalled();

    await press(button("Cancel"));
    expect(dialog()).toBeNull();
    expect(document.activeElement).toBe(updateButton());
    expect(requestMachineUpdate).not.toHaveBeenCalled();
  });

  it("asks the hub once, however often it's pressed, and shows what the hub says", async () => {
    let accept: () => void = () => undefined;
    const requestMachineUpdate = recordedRequests(
      () =>
        new Promise((resolve) => {
          accept = resolve;
        }),
    );
    await open(updatableHost, { requestMachineUpdate });
    await press(updateButton());
    const confirmation = button("Update agent", dialog() ?? undefined);
    confirmation.click();
    confirmation.click();
    await pass(0);
    expect(requestMachineUpdate).toHaveBeenCalledExactlyOnceWith("example-01");
    expect(reasonOf(updateButton())).toBe("Asking the hub to update the agent…");
    await press(updateButton());
    expect(dialog()).toBeNull();
    // Nothing is assumed: the machine is as the hub last said.
    expect(header().text()).toContain("Update available");
    expect(header().text()).not.toContain("Updating to");

    answer = updatingHost;
    accept();
    await pass(0);
    expect(header().text()).toContain("Updating to v0.3.0");
    expect(header().text()).toContain("since 1 Dec 2026, 11:59");
    expect(reasonOf(updateButton())).toBe("An update of this agent is in progress.");
    // The button keeps the focus, though it's disabled now.
    expect(document.activeElement).toBe(updateButton());

    await change(updatedHost);
    expect(header().text()).not.toContain("Updating");
    expect(header().text()).toContain("Agent v0.3.0");
    expect(reasonOf(updateButton())).toBe("The agent already runs the hub's release.");
  });

  const Reasons: [string, Machine, unknown, string][] = [
    ["an update goes on", updatingHost, VerifiedRelease, "An update of this agent is in progress."],
    [
      "one goes on and the hub has no verified release yet",
      { ...updatingHost, update: undefined },
      { status: "none" },
      "An update of this agent is in progress.",
    ],
    [
      "the host isn't up",
      { ...updatableHost, ...notUp("down", Down) },
      VerifiedRelease,
      "The host isn't up.",
    ],
    [
      "the agent's version isn't known",
      exampleMachine({ agent: undefined }),
      VerifiedRelease,
      "The version of the agent isn't known yet.",
    ],
    [
      "the hub has no verified release",
      exampleMachine(),
      { status: "failed", version: "v0.3.0", reason: "unreachable", artifacts: [] },
      "The hub has no verified release to update to.",
    ],
    [
      "the agent runs the hub's release",
      exampleMachine(),
      VerifiedRelease,
      "The agent already runs the hub's release.",
    ],
    [
      "that can't be found out",
      exampleMachine(),
      new PanelLoadError("Couldn't reach the hub."),
      "Couldn't find out whether there's an update. Couldn't reach the hub.",
    ],
  ];
  it.each(Reasons)("is disabled with the reason while %s", async (_, machine, hub, reason) => {
    release = hub;
    await open(machine);
    expect(updateButton().getAttribute("aria-disabled")).toBe("true");
    expect(reasonOf(updateButton())).toBe(reason);
    await press(updateButton());
    expect(dialog()).toBeNull();
    await page.get('[data-panel="header"] button').trigger("pointermove");
    await pass(TooltipDelayMilliseconds);
    expect(document.body.querySelector("[role=tooltip]")?.textContent).toBe(reason);
  });

  it("says since when it goes on also while the hub has no verified release", async () => {
    await open({ ...updatingHost, update: undefined });
    expect(header().text()).toContain("Updating");
    expect(header().text()).toContain("since 1 Dec 2026, 11:59");
  });

  it("shows a refusal beside the button until it's old, and refetches", async () => {
    const refusal =
      "The hub answered 409 Conflict: An update of this machine is already in progress.";
    const requestMachineUpdate = recordedRequests(() => {
      // Another tab was first.
      answer = updatingHost;
      return Promise.reject(new PanelLoadError(refusal));
    });
    await updateAgent(updatableHost, requestMachineUpdate);
    expect(header().text()).toContain(refusal);
    expect(header().text()).toContain("Updating to v0.3.0");

    await change(updatingHost);
    expect(header().text()).toContain(refusal);
    await change(updatedHost);
    expect(header().text()).not.toContain(refusal);
  });

  // Task h ("Known gap"): the refusal comes into a live region that was there before it.
  it("says a refusal in a region that's there before it", async () => {
    await open(updatableHost, {
      requestMachineUpdate: () => Promise.reject(new PanelLoadError("Refused.")),
    });
    const region = header().get("p[role=status]");
    expect(region.text()).toBe("");
    await press(updateButton());
    await press(button("Update agent", dialog() ?? undefined));
    expect(header().get("p[role=status]").element).toBe(region.element);
    expect(region.text()).toBe("Refused.");
  });

  it("can be tried again after a refusal, which the next try takes away", async () => {
    let refusals = 1;
    const requestMachineUpdate = recordedRequests(() => {
      refusals -= 1;
      return refusals < 0 ? never() : Promise.reject(new PanelLoadError("Couldn't reach the hub."));
    });
    await updateAgent(updatableHost, requestMachineUpdate);
    expect(header().text()).toContain("Couldn't reach the hub.");
    await press(updateButton());
    await press(button("Update agent", dialog() ?? undefined));
    expect(header().text()).not.toContain("Couldn't reach the hub.");
  });

  it("keeps a refusal on the page of its host", async () => {
    await updateAgent(
      updatableHost,
      recordedRequests(() => Promise.reject(new PanelLoadError("Refused."))),
    );
    expect(header().text()).toContain("Refused.");
    await goTo("/hosts/example-02");
    expect(header().text()).not.toContain("Refused.");
  });

  it("keeps a request that isn't answered yet on the page of its host", async () => {
    let refuse: (reason: Error) => void = () => undefined;
    const requestMachineUpdate = recordedRequests(
      () =>
        new Promise((_, reject) => {
          refuse = reject;
        }),
    );
    await updateAgent(updatableHost, requestMachineUpdate);
    expect(reasonOf(updateButton())).toBe("Asking the hub to update the agent…");
    await goTo("/hosts/example-02");
    expect(reasonOf(updateButton())).toBeUndefined();
    refuse(new PanelLoadError("Refused."));
    await pass(0);
    expect(header().text()).not.toContain("Refused.");

    await press(updateButton());
    await press(button("Update agent", dialog() ?? undefined));
    expect(requestMachineUpdate.mock.calls).toEqual([["example-01"], ["example-02"]]);
  });

  it("closes the dialog when another tab was first", async () => {
    await open(updatableHost);
    await press(updateButton());
    expect(dialog()).not.toBeNull();
    await change(updatingHost);
    expect(dialog()).toBeNull();
    expect(document.activeElement).toBe(updateButton());
    // It doesn't come back by itself.
    await change(updatableHost);
    expect(dialog()).toBeNull();
  });

  it("says why it failed in one place, where Retry asks again", async () => {
    let accept: () => void = () => undefined;
    const requestMachineUpdate = recordedRequests(
      () =>
        new Promise((resolve) => {
          accept = resolve;
        }),
    );
    await open(FailedHost, { requestMachineUpdate });
    expect(banners()).toHaveLength(1);
    expect(banners()[0]?.text()).toContain("The host couldn't download the new version.");
    expect(header().text()).not.toContain("failed");
    expect(reasonOf(updateButton())).toBeUndefined();

    const retry = button("Retry");
    await press(retry);
    await press(button("Update agent", dialog() ?? undefined));
    expect(requestMachineUpdate).toHaveBeenCalledOnce();
    expect(document.activeElement).toBe(retry);
    answer = updatingHost;
    accept();
    await pass(0);
    expect(banners()).toHaveLength(0);
    // Retry is gone with its banner.
    expect(document.activeElement).toBe(updateButton());
  });

  it("has a disabled Retry with the reason on a host that's down", async () => {
    await open({ ...FailedHost, ...notUp("down", Down), conditions: [Down, FailedUpdate] });
    expect(reasonOf(button("Retry"))).toBe("The host isn't up.");
  });

  it("hands the focus on when the dialog closes and the Retry that opened it is gone", async () => {
    await open(FailedHost);
    await press(button("Retry"));
    await change(updatingHost);
    expect(dialog()).toBeNull();
    expect(document.activeElement).toBe(updateButton());
  });

  it("shares the hub's release with a panel of the screen that shows it", async () => {
    const declaration = structuredClone(HostScreen);
    declaration.sections[0].panels.push({
      id: "release",
      type: "code",
      options: { pointer: "/version" },
      binding: { kind: "api", operation: "getRelease" },
      layout: { span: 12 },
    });
    await open(updatedHost, { fetchScreen: () => Promise.resolve(declaration) });
    expect(page.get('[data-panel="release"]').text()).toContain("v0.3.0");
    expect(reasonOf(updateButton())).toBe("The agent already runs the hub's release.");
  });

  it("asks for the release only when the machine doesn't say enough, until it's verified", async () => {
    let asked = 0;
    release = { status: "none", version: "v0.3.0", artifacts: [] };
    const sources = hostSources();
    const fetchOperation: ScreenDataSources["fetchOperation"] = (request, signal) => {
      if (request.operation === "getMachine") return Promise.resolve(answer);
      if (request.operation !== "getRelease") return sources.fetchOperation(request, signal);
      asked += 1;
      return Promise.resolve(release);
    };
    await open(updatableHost, { fetchOperation });
    expect(asked).toBe(0);
    await change(updatedHost);
    expect(asked).toBe(1);
    release = VerifiedRelease;
    await pass(RefetchMilliseconds);
    expect(asked).toBe(2);
    expect(reasonOf(updateButton())).toBe("The agent already runs the hub's release.");
    await pass(4 * RefetchMilliseconds);
    expect(asked).toBe(2);
  });
});
