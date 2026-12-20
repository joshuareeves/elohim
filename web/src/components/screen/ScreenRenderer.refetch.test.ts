import { focusManager } from "@tanstack/vue-query";
import { flushPromises, type VueWrapper } from "@vue/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { Topic } from "../../api/live.gen";
import type { Panel } from "../../api/screen.gen";
import { PanelLoadError, type ScreenDataSources } from "../../screens/dataSources";
import { GatheringMilliseconds } from "../../screens/refetchSoon";
import {
  mountWithScreens,
  screenOf,
  stubResizeObserver,
  testLiveChannel,
  type TestLiveChannel,
  testSources,
} from "../../testing/screenTesting";
import ScreenRenderer from "./ScreenRenderer.vue";

// Tests for spec m1/host-screens, "Live updates (d)" and "Both screens" (f):
// when the panels of a screen fetch again, and which of them share a request.

let wrapper: VueWrapper | undefined;
let live: TestLiveChannel;

beforeEach(() => {
  vi.useFakeTimers({
    toFake: ["Date", "setTimeout", "clearTimeout", "setInterval", "clearInterval"],
  });
  stubResizeObserver();
  live = testLiveChannel();
});

afterEach(() => {
  focusManager.setFocused(undefined);
  wrapper?.unmount();
  wrapper = undefined;
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

async function pass(milliseconds: number) {
  await vi.advanceTimersByTimeAsync(milliseconds);
  await flushPromises();
}

async function render(fetchOperation: ScreenDataSources["fetchOperation"], ...panels: Panel[]) {
  wrapper = await mountWithScreens(
    ScreenRenderer,
    { screenId: "test", fallbackTitle: "Screen" },
    testSources({ fetchScreen: () => Promise.resolve(screenOf(...panels)), fetchOperation }),
    { live },
  );
  await pass(GatheringMilliseconds);
}

function shown(): string[] {
  const texts: string[] = [];
  for (const panel of wrapper?.findAll("[data-panel]") ?? []) texts.push(panel.text());
  return texts;
}

type OperationPanel = Panel & { binding: { kind: "api" } };

function stat(
  id: string,
  binding: Partial<OperationPanel["binding"]> = {},
  following?: Panel["live"],
): Panel {
  return {
    id,
    type: "stat",
    title: id,
    layout: { span: 4 },
    binding: { kind: "api", operation: "getOverview", pointer: `/${id}`, ...binding },
    live: following,
  };
}

/** A fetchOperation whose answers count the requests, in every field. */
function countingOperation() {
  let requestCount = 0;
  return vi.fn<ScreenDataSources["fetchOperation"]>(() => {
    requestCount += 1;
    return Promise.resolve({ hosts: `h${String(requestCount)}`, cpu: `c${String(requestCount)}` });
  });
}

const Fleet: Topic = { kind: "fleet" };
const NasState: Topic = { kind: "machineState", machineId: "nas" };
const FollowingNas: Panel["live"] = { topic: "machineState", machine: { value: "nas" } };

describe("panels that ask for the same operation with the same parameters", () => {
  it("share one request, each showing its own part of the answer", async () => {
    const fetchOperation = countingOperation();
    const machine = { parameters: { id: { value: "nas" }, range: { value: "1h" } } };
    const sameMachine = { parameters: { range: { value: "1h" }, id: { value: "nas" } } };
    await render(fetchOperation, stat("hosts", machine), stat("cpu", sameMachine));
    expect(fetchOperation).toHaveBeenCalledOnce();
    expect(shown()).toEqual(["hostsh1", "cpuc1"]);
  });

  it("show the same moment after a refetch that only one of them asked for", async () => {
    const fetchOperation = countingOperation();
    await render(fetchOperation, stat("hosts", {}, { topic: "fleet" }), stat("cpu"));
    live.emit(Fleet, {});
    await pass(GatheringMilliseconds);
    expect(fetchOperation).toHaveBeenCalledTimes(2);
    expect(shown()).toEqual(["hostsh2", "cpuc2"]);
  });

  it("share no request with a panel whose operation or parameters differ", async () => {
    const fetchOperation = countingOperation();
    await render(
      fetchOperation,
      stat("hosts"),
      stat("cpu", { parameters: { id: { value: "nas" } } }),
      stat("other", { operation: "getVersion", pointer: "/cpu" }),
    );
    expect(fetchOperation).toHaveBeenCalledTimes(3);
    expect(shown()).toEqual(["hostsh1", "cpuc2", "otherc3"]);
  });
});

describe("many events in a moment", () => {
  it("are one refetch, whichever topics and panels they're for", async () => {
    const fetchOperation = countingOperation();
    await render(
      fetchOperation,
      stat("hosts", {}, { topic: "fleet" }),
      stat("cpu", {}, FollowingNas),
    );
    expect(live.followed()).toEqual(["fleet", "machineState/nas"]);

    live.emit(Fleet, {});
    live.emit(NasState, {});
    await pass(GatheringMilliseconds / 2);
    live.emit(Fleet, {});
    await pass(1000);
    expect(fetchOperation).toHaveBeenCalledTimes(2);

    live.acknowledge(Fleet);
    live.acknowledge(NasState);
    await pass(1000);
    expect(fetchOperation).toHaveBeenCalledTimes(3);

    live.setState("reconnecting");
    live.setState("live");
    live.acknowledge(Fleet);
    await pass(1000);
    expect(fetchOperation).toHaveBeenCalledTimes(4);
  });
});

const Every15Seconds = { refetchIntervalSeconds: 15 };

describe("an event while the page fetches for another reason", () => {
  it("lets that fetch finish, and has one more follow it", async () => {
    const fetchOperation = countingOperation();
    await render(fetchOperation, stat("hosts", Every15Seconds, { topic: "fleet" }));
    let answer: (response: unknown) => void = () => undefined;
    fetchOperation.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          answer = resolve;
        }),
    );
    await pass(15_000);
    live.emit(Fleet, {});
    await pass(1000);
    expect(fetchOperation).toHaveBeenCalledTimes(2);
    expect(fetchOperation.mock.calls[1]?.[1].aborted).toBe(false);
    answer({ hosts: "from before the event" });
    await pass(0);
    expect(shown()).toEqual(["hostsfrom before the event"]);
    await pass(GatheringMilliseconds);
    expect(fetchOperation).toHaveBeenCalledTimes(3);
    expect(shown()).toEqual(["hostsh2"]);
  });
});

describe("a refetch interval", () => {
  it("is one request each time, the shortest of the panels that share it", async () => {
    const fetchOperation = countingOperation();
    await render(
      fetchOperation,
      stat("hosts", Every15Seconds),
      stat("cpu", { refetchIntervalSeconds: 60 }),
    );
    await pass(14_900);
    expect(fetchOperation).toHaveBeenCalledOnce();
    await pass(100);
    expect(fetchOperation).toHaveBeenCalledTimes(2);
    expect(shown()).toEqual(["hostsh2", "cpuc2"]);
    await pass(60_000);
    expect(fetchOperation).toHaveBeenCalledTimes(6);
  });

  it("counts from the last fetch, so an event puts the next one off", async () => {
    const fetchOperation = countingOperation();
    await render(fetchOperation, stat("hosts", Every15Seconds, { topic: "fleet" }));
    await pass(10_000);
    live.emit(Fleet, {});
    await pass(GatheringMilliseconds);
    expect(fetchOperation).toHaveBeenCalledTimes(2);
    await pass(14_900);
    expect(fetchOperation).toHaveBeenCalledTimes(2);
    await pass(100);
    expect(fetchOperation).toHaveBeenCalledTimes(3);
  });

  it("is none unless the declaration says so", async () => {
    const fetchOperation = countingOperation();
    await render(fetchOperation, stat("hosts"));
    await pass(3_600_000);
    expect(fetchOperation).toHaveBeenCalledOnce();
  });

  it("rests while the page is hidden, and the page catches up when it's shown again", async () => {
    const fetchOperation = countingOperation();
    await render(fetchOperation, stat("hosts", Every15Seconds), stat("cpu", Every15Seconds));
    focusManager.setFocused(false);
    await pass(60_000);
    expect(fetchOperation).toHaveBeenCalledOnce();
    focusManager.setFocused(true);
    await pass(0);
    expect(fetchOperation).toHaveBeenCalledTimes(2);
    expect(shown()).toEqual(["hostsh2", "cpuc2"]);
  });

  it("goes on while the hub can't be reached, and the panel keeps what it shows", async () => {
    const fetchOperation = countingOperation();
    await render(fetchOperation, stat("hosts", Every15Seconds));
    fetchOperation.mockRejectedValueOnce(new PanelLoadError("The hub can't be reached."));
    await pass(15_000);
    expect(shown()[0]).toContain("h1");
    expect(shown()[0]).toContain("Couldn't refresh, so this may be out of date.");
    await pass(15_000);
    expect(shown()).toEqual(["hostsh2"]);
  });

  it("ends with the panel", async () => {
    const fetchOperation = countingOperation();
    await render(fetchOperation, stat("hosts", Every15Seconds));
    wrapper?.unmount();
    wrapper = undefined;
    await pass(60_000);
    expect(fetchOperation).toHaveBeenCalledOnce();
  });
});
