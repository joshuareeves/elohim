import { flushPromises } from "@vue/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { components } from "./api/openapi.gen";
import {
  exampleRestoreNotice,
  hostWithNewToken,
  refusedHost,
  returnedHost,
  silentHost,
  unenrolledHost,
} from "./testing/exampleRestoredFleet";
import { stubResizeObserver } from "./testing/screenTesting";
import {
  type AppTab,
  createSessionHub,
  heldAnswer,
  jsonAnswer,
  openApp,
  problemAnswer,
  type SessionHub,
  stubWebSocket,
  unreachable,
} from "./testing/sessionHub";
import { Alder, Birch, Maple } from "./testing/users";
// The screen as the hub serves it: what it binds to and follows is part of what's tested.
import hostsDeclaration from "../../internal/hub/screens/core/hosts.json";

// m2/backup AC-14: the notice after a restore in the whole app, with a session, against a fake hub.

const ReadNoticeOperation = "GET /api/v1/restore-notice";
const ListOperation = "GET /api/v1/machines";
const DismissOperation = "DELETE /api/v1/restore-notice/firstrestore";
const RefetchMilliseconds = 15_000;

let hub: SessionHub;
let tab: AppTab;
let notice: components["schemas"]["CurrentRestoreNotice"];
let machines: components["schemas"]["Machine"][];

beforeEach(() => {
  vi.useFakeTimers({
    now: new Date("2026-12-28T09:30:00Z"),
    toFake: ["Date", "setTimeout", "clearTimeout", "setInterval", "clearInterval"],
  });
  localStorage.clear();
  stubResizeObserver();
  stubWebSocket();
  hub = createSessionHub(Maple);
  notice = exampleRestoreNotice();
  machines = [refusedHost("aspen"), silentHost("birch"), returnedHost("cedar")];
  hub.answers.set("GET /api/v1/screens/hosts", () => jsonAnswer(200, hostsDeclaration));
  hub.answers.set(ReadNoticeOperation, () => jsonAnswer(200, notice));
  hub.answers.set(ListOperation, () => jsonAnswer(200, { machines, nextChipColor: "aqua" }));
  hub.answers.set(DismissOperation, () => {
    notice = {};
    return new Response(null, { status: 204 });
  });
});

afterEach(() => {
  tab.close();
  document.body.innerHTML = "";
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

async function pass(milliseconds: number) {
  await vi.advanceTimersByTimeAsync(milliseconds);
  await flushPromises();
}

async function open(user = Maple) {
  hub.signedInUser = user;
  tab = await openApp(hub, "/hosts");
  for (let round = 0; round < 4; round += 1) await flushPromises();
}

const panel = () => tab.wrapper.get('[data-panel="restore-notice"]');
const banner = () => panel().find("[data-banner]");
/** The notice's paragraphs, after its heading. */
function paragraphs(): string[] {
  const texts: string[] = [];
  for (const paragraph of banner().findAll("p")) texts.push(paragraph.text().replace(/\s+/g, " "));
  return texts;
}
const dismissButton = () => banner().get("button");
const AddedHosts =
  "Hosts that were added after that time aren't in the list any more. Add them again.";

describe("the notice after a restore", () => {
  it("is above the hosts, says to which time, and links those that need something", async () => {
    await open();
    expect(banner().get("h2").text()).toBe("This hub was restored to 20 Dec 2026, 18:40");
    expect(paragraphs()).toEqual([
      "1 host needs a new token: aspen. Its agent got a new certificate after that time, so the hub refuses it. Issue a new token in its Settings and run the new command on the host. Do it soon: until then, the hub would still accept the agent's old key.",
      "1 host hasn't answered since the restore: birch. If it needs a new token, it shows above as soon as it answers.",
      AddedHosts,
    ]);
    expect(banner().classes()).toContain("bg-warning-tint");
    const links: (string | undefined)[] = [];
    for (const link of banner().findAll("a")) links.push(link.attributes("href"));
    expect(links).toEqual(["/hosts/example-aspen", "/hosts/example-birch"]);
    // What the row of the refused host says.
    expect(tab.wrapper.get('[data-panel="hosts"]').text()).toContain(
      "The agent's certificate is newer than the one the restored hub knows.",
    );
    // Both are read by the hosts' panel and this one, and the hub is asked once.
    expect(hub.count(ListOperation)).toBe(1);
  });

  it("is grey, with what to do about newer hosts, once every host is back", async () => {
    machines = [returnedHost("aspen")];
    await open();
    expect(paragraphs()).toEqual([AddedHosts]);
    expect(banner().classes()).toContain("bg-card");
    expect(banner().classes()).not.toContain("bg-warning-tint");
  });

  it("is grey while the last hosts in it have a new token, and yellow again if one runs out", async () => {
    machines = [unenrolledHost("aspen"), unenrolledHost("birch")];
    await open();
    expect(paragraphs()[0]).toMatch(/^2 hosts need a new token: aspen, birch\. /);

    machines = [hostWithNewToken("aspen"), unenrolledHost("birch")];
    await pass(RefetchMilliseconds);
    expect(paragraphs()[0]).toMatch(/^1 host needs a new token: birch\. /);
    expect(banner().classes()).toContain("bg-warning-tint");

    machines = [hostWithNewToken("aspen"), hostWithNewToken("birch")];
    await pass(RefetchMilliseconds);
    expect(paragraphs()).toEqual([AddedHosts]);
    expect(banner().classes()).toContain("bg-card");

    machines = [unenrolledHost("aspen"), returnedHost("birch")];
    await pass(RefetchMilliseconds);
    expect(paragraphs()[0]).toMatch(/^1 host needs a new token: aspen\. /);
    expect(banner().classes()).toContain("bg-warning-tint");
  });

  it("names every host of many, also with long names", async () => {
    machines = [];
    for (let number = 1; number <= 20; number += 1)
      machines.push(refusedHost(`${String(number)}-${"x".repeat(60)}`));
    await open();
    expect(paragraphs()[0]).toMatch(/^20 hosts need a new token: /);
    expect(banner().findAll("a")).toHaveLength(20);
  });

  it("isn't there without a restore", async () => {
    notice = {};
    await open();
    expect(banner().exists()).toBe(false);
    expect(panel().text()).toBe("");
  });

  it("waits for the hosts, so that it never says that all are back before it knows", async () => {
    const held = heldAnswer();
    hub.answers.set(ListOperation, held.answer);
    await open();
    expect(banner().exists()).toBe(false);
    held.give(jsonAnswer(200, { machines, nextChipColor: "aqua" }));
    await flushPromises();
    await flushPromises();
    expect(paragraphs()).toHaveLength(3);
  });

  it("says that it can't be read, rather than nothing", async () => {
    hub.answers.set(ReadNoticeOperation, () => jsonAnswer(200, { current: { id: "x" } }));
    await open();
    expect(panel().text()).toContain(
      "Couldn't load. The hub sent the notice about its last restore in a shape the UI can't read.",
    );
  });

  it("follows the hosts without a reload, and keeps the focus when the one that has it leaves", async () => {
    await open();
    banner().get<HTMLElement>("a").element.focus();
    machines = [returnedHost("aspen"), silentHost("birch"), returnedHost("cedar")];
    await pass(RefetchMilliseconds);
    expect(paragraphs()[0]).toMatch(/^1 host hasn't answered since the restore: birch\./);
    expect(document.activeElement).toBe(dismissButton().element);

    machines = [refusedHost("birch")];
    await pass(RefetchMilliseconds);
    expect(paragraphs()[0]).toMatch(/^1 host needs a new token: birch\./);
  });
});

describe("dismissing it", () => {
  it("ends it at once, without asking first, and the focus goes to the page's heading", async () => {
    await open();
    const button = dismissButton().element as HTMLElement;
    button.focus();
    button.click();
    await flushPromises();
    await flushPromises();
    expect(hub.count(DismissOperation)).toBe(1);
    expect(banner().exists()).toBe(false);
    expect(document.activeElement?.tagName).toBe("H1");
  });

  it("shows here too, soon after somebody else did it", async () => {
    await open();
    notice = {};
    await pass(RefetchMilliseconds);
    expect(banner().exists()).toBe(false);
    expect(hub.count(DismissOperation)).toBe(0);
  });

  it.each([
    [Birch, "Your role, Viewer, doesn't allow this."],
    [Alder, "Your role, Operator, doesn't allow this."],
  ])("isn't for %o, who read it all the same", async (user, reason) => {
    await open(user);
    expect(paragraphs()).toHaveLength(3);
    expect(dismissButton().attributes("aria-disabled")).toBe("true");
    expect(banner().text()).toContain(reason);
    await dismissButton().trigger("click");
    expect(hub.count(DismissOperation)).toBe(0);
  });

  it("is asked for once, also with a second click before the hub has answered", async () => {
    const held = heldAnswer();
    hub.answers.set(DismissOperation, held.answer);
    await open();
    await dismissButton().trigger("click");
    expect(dismissButton().attributes("aria-disabled")).toBe("true");
    expect(banner().text()).toContain("Dismissing it…");
    await dismissButton().trigger("click");
    expect(hub.count(DismissOperation)).toBe(1);

    notice = {};
    held.give(new Response(null, { status: 204 }));
    await flushPromises();
    await flushPromises();
    expect(banner().exists()).toBe(false);
  });

  it("says why it failed, and can be tried again", async () => {
    const working = hub.answers.get(DismissOperation);
    hub.answers.set(DismissOperation, unreachable);
    await open();
    await dismissButton().trigger("click");
    await flushPromises();
    await flushPromises();
    expect(paragraphs().at(-1)).toMatch(/^Couldn't dismiss it\. /);
    if (working !== undefined) hub.answers.set(DismissOperation, working);
    await dismissButton().trigger("click");
    await flushPromises();
    await flushPromises();
    expect(banner().exists()).toBe(false);
  });

  it("leaves the notice about a restore that came in between, and shows that", async () => {
    await open();
    hub.answers.set(DismissOperation, () => problemAnswer(404, "Not Found"));
    notice = exampleRestoreNotice({ id: "secondrestore", isReplacedData: true });
    await dismissButton().trigger("click");
    await flushPromises();
    await flushPromises();
    expect(banner().get("h2").text()).toBe(
      "This hub was restored to the data that it had until 20 Dec 2026, 18:40",
    );
    expect(paragraphs()).toHaveLength(3);
    expect(banner().text()).not.toContain("Couldn't dismiss it");
  });
});
