import { afterEach, beforeEach, describe, expect, it, type Mock, vi } from "vitest";

import type { ClientMessage, Topic } from "../api/live.gen";
import { type ClosableLiveChannel, createLiveChannel, liveChannelUrl } from "./liveChannel";

/** A WebSocket the test drives: it records what's sent, and opens, answers and closes on cue. */
class FakeWebSocket extends EventTarget {
  static readonly CONNECTING = 0;
  static readonly OPEN = 1;
  static readonly CLOSED = 3;
  static opened: FakeWebSocket[] = [];

  readyState = FakeWebSocket.CONNECTING;
  sent: ClientMessage[] = [];

  constructor(readonly url: string) {
    super();
    FakeWebSocket.opened.push(this);
  }

  send(text: string) {
    this.sent.push(JSON.parse(text) as ClientMessage);
  }

  close() {
    this.readyState = FakeWebSocket.CLOSED;
  }

  open() {
    this.readyState = FakeWebSocket.OPEN;
    this.dispatchEvent(new Event("open"));
  }

  receive(message: unknown) {
    this.dispatchEvent(new MessageEvent("message", { data: JSON.stringify(message) }));
  }

  /** The connection ends, or a handshake fails, from the hub's side. */
  drop() {
    this.readyState = FakeWebSocket.CLOSED;
    this.dispatchEvent(new Event("close"));
  }

  /** Acknowledges every subscribe sent so far, in order. */
  acknowledgeSubscribes() {
    for (const message of this.sent)
      if (message.type === "subscribe") this.receive({ type: "subscribed", topic: message.topic });
  }
}

function latestSocket(): FakeWebSocket {
  const socket = FakeWebSocket.opened[FakeWebSocket.opened.length - 1];
  if (socket === undefined) throw new Error("no socket was opened");
  return socket;
}

const CpuTopic: Topic = { kind: "metricSamples", machineId: "nas", series: "core.cpu_usage_ratio" };
const NasState: Topic = { kind: "machineState", machineId: "nas" };

let channel: ClosableLiveChannel;
/** Asks who is signed in. */
let checkSession: Mock<() => Promise<void>>;

beforeEach(() => {
  vi.useFakeTimers();
  vi.stubGlobal("WebSocket", FakeWebSocket);
  // The longest of each backoff range, so delays are exact.
  vi.spyOn(Math, "random").mockReturnValue(1);
  FakeWebSocket.opened = [];
  checkSession = vi.fn(() => Promise.resolve());
  channel = createLiveChannel("ws://hub.test/api/v1/live", checkSession);
});

afterEach(() => {
  channel.close();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

// AC-13: one socket per tab, carrying a subscription per topic followed.
describe("following topics", () => {
  it("opens the socket on the first follow, and subscribes once per topic", () => {
    expect(FakeWebSocket.opened).toHaveLength(0);
    channel.follow(CpuTopic, vi.fn());
    channel.follow(CpuTopic, vi.fn());
    channel.follow(NasState, vi.fn());
    const socket = latestSocket();
    expect(socket.url).toBe("ws://hub.test/api/v1/live");
    socket.open();
    expect(FakeWebSocket.opened).toHaveLength(1);
    expect(socket.sent).toEqual([
      { type: "subscribe", topic: CpuTopic },
      { type: "subscribe", topic: NasState },
    ]);
    channel.follow({ kind: "moduleEvents", machineId: "nas" }, vi.fn());
    expect(socket.sent).toHaveLength(3);
    expect(channel.followedCount.value).toBe(3);
  });

  it("delivers each event to the topic's followers", () => {
    const first = vi.fn();
    const second = vi.fn();
    const other = vi.fn();
    channel.follow(CpuTopic, first);
    channel.follow(CpuTopic, second);
    channel.follow(NasState, other);
    const socket = latestSocket();
    socket.open();
    socket.receive({ type: "event", topic: CpuTopic, data: { samples: [] } });
    expect(first).toHaveBeenCalledWith({ samples: [] });
    expect(second).toHaveBeenCalledWith({ samples: [] });
    expect(other).not.toHaveBeenCalled();
  });

  it("unsubscribes when the last follower leaves, and drops events that arrive after", () => {
    const listener = vi.fn();
    const stopFirst = channel.follow(CpuTopic, listener);
    const stopSecond = channel.follow(CpuTopic, vi.fn());
    const socket = latestSocket();
    socket.open();
    stopFirst();
    expect(socket.sent).toEqual([{ type: "subscribe", topic: CpuTopic }]);
    stopSecond();
    expect(socket.sent[1]).toEqual({ type: "unsubscribe", topic: CpuTopic });
    expect(channel.followedCount.value).toBe(0);
    // An event published while the hub handled the unsubscribe.
    socket.receive({ type: "unsubscribed", topic: CpuTopic });
    socket.receive({ type: "event", topic: CpuTopic, data: { samples: [] } });
    expect(listener).not.toHaveBeenCalled();
  });

  it("subscribes again to a topic followed again after it was dropped", () => {
    channel.follow(CpuTopic, vi.fn())();
    const listener = vi.fn();
    const socket = latestSocket();
    socket.open();
    channel.follow(CpuTopic, listener);
    expect(socket.sent).toEqual([{ type: "subscribe", topic: CpuTopic }]);
    socket.receive({ type: "event", topic: CpuTopic, data: { samples: [] } });
    expect(listener).toHaveBeenCalledOnce();
  });

  it("drops a message it can't read, saying so in the console", () => {
    const warn = vi.spyOn(console, "warn").mockImplementation(() => undefined);
    const listener = vi.fn();
    channel.follow(CpuTopic, listener);
    const socket = latestSocket();
    socket.open();
    socket.dispatchEvent(new MessageEvent("message", { data: "not json" }));
    socket.receive({ type: "event", topic: { kind: "metricSamples", machineId: "nas" }, data: {} });
    socket.receive({ type: "event", topic: CpuTopic, data: "not an object" });
    expect(listener).not.toHaveBeenCalled();
    expect(warn).toHaveBeenCalledTimes(3);
  });
});

// AC-13 (and fix round 1, W8): a panel refetches once its topic's
// subscription is active, so a change published between its first fetch and
// the subscription isn't missed.
describe("subscribe acknowledgments", () => {
  it("tells a topic's followers when the hub acknowledges its subscribe, on the first connection", () => {
    const cpuFirst = vi.fn();
    const cpuSecond = vi.fn();
    const stateFollower = vi.fn();
    channel.follow(CpuTopic, vi.fn(), cpuFirst);
    channel.follow(CpuTopic, vi.fn(), cpuSecond);
    channel.follow(NasState, vi.fn(), stateFollower);
    const socket = latestSocket();
    socket.open();
    expect(cpuFirst).not.toHaveBeenCalled();
    socket.receive({ type: "subscribed", topic: CpuTopic });
    expect(cpuFirst).toHaveBeenCalledOnce();
    expect(cpuSecond).toHaveBeenCalledOnce();
    expect(stateFollower).not.toHaveBeenCalled();
  });

  it("does for a topic first followed on an open socket", () => {
    channel.follow(CpuTopic, vi.fn());
    const socket = latestSocket();
    socket.open();
    socket.acknowledgeSubscribes();
    const subscribed = vi.fn();
    channel.follow(NasState, vi.fn(), subscribed);
    socket.receive({ type: "subscribed", topic: NasState });
    expect(subscribed).toHaveBeenCalledOnce();
  });

  it("leaves a reconnect's refetch to onResubscribed, so a panel refetches once", async () => {
    const subscribed = vi.fn();
    const resubscribed = vi.fn();
    channel.onResubscribed(resubscribed);
    channel.follow(CpuTopic, vi.fn(), subscribed);
    const first = latestSocket();
    first.open();
    first.acknowledgeSubscribes();
    first.drop();
    await vi.advanceTimersByTimeAsync(1_000);
    const second = latestSocket();
    second.open();
    second.acknowledgeSubscribes();
    expect(subscribed).toHaveBeenCalledOnce();
    expect(resubscribed).toHaveBeenCalledOnce();
  });
});

// AC-13: the channel reconnects with backoff, subscribes again and tells
// the panels to refetch.
describe("reconnecting", () => {
  it("is live once every subscription is answered, without a refetch on the first connection", () => {
    const resubscribed = vi.fn();
    channel.onResubscribed(resubscribed);
    channel.follow(CpuTopic, vi.fn());
    channel.follow(NasState, vi.fn());
    expect(channel.state.value).toBe("connecting");
    const socket = latestSocket();
    socket.open();
    socket.receive({ type: "subscribed", topic: CpuTopic });
    expect(channel.state.value).toBe("connecting");
    socket.receive({ type: "subscribed", topic: NasState });
    expect(channel.state.value).toBe("live");
    expect(resubscribed).not.toHaveBeenCalled();
  });

  it("after a drop, reconnects, subscribes again, and then has the panels refetch", async () => {
    const resubscribed = vi.fn();
    channel.onResubscribed(resubscribed);
    channel.follow(CpuTopic, vi.fn());
    channel.follow(NasState, vi.fn());
    const first = latestSocket();
    first.open();
    first.acknowledgeSubscribes();

    first.drop();
    expect(channel.state.value).toBe("reconnecting");
    await vi.advanceTimersByTimeAsync(999);
    expect(FakeWebSocket.opened).toHaveLength(1);
    await vi.advanceTimersByTimeAsync(1);
    const second = latestSocket();
    expect(second).not.toBe(first);
    second.open();
    expect(second.sent).toEqual([
      { type: "subscribe", topic: CpuTopic },
      { type: "subscribe", topic: NasState },
    ]);
    // Refetching before the hub has subscribed could miss a change in between.
    second.receive({ type: "subscribed", topic: CpuTopic });
    expect(resubscribed).not.toHaveBeenCalled();
    second.receive({ type: "subscribed", topic: NasState });
    expect(resubscribed).toHaveBeenCalledOnce();
    expect(channel.state.value).toBe("live");
  });

  it("counts a refusal as an answer, so one refused topic doesn't hold the rest back", () => {
    vi.spyOn(console, "warn").mockImplementation(() => undefined);
    channel.follow(CpuTopic, vi.fn());
    const socket = latestSocket();
    socket.open();
    socket.receive({ type: "refused", topic: CpuTopic, reason: "Too many subscriptions." });
    expect(channel.state.value).toBe("live");
  });

  it("backs off twice as long after each failed attempt, up to 30 s, and starts over once live", async () => {
    channel.follow(CpuTopic, vi.fn());
    latestSocket().drop();
    const delays: number[] = [];
    for (let attempt = 0; attempt < 7; attempt += 1) {
      const before = FakeWebSocket.opened.length;
      let waited = 0;
      while (FakeWebSocket.opened.length === before) {
        await vi.advanceTimersByTimeAsync(250);
        waited += 250;
      }
      delays.push(waited);
      // The hub refuses the handshake (a 503 when full or shutting down).
      latestSocket().drop();
    }
    expect(delays).toEqual([1_000, 2_000, 4_000, 8_000, 16_000, 30_000, 30_000]);

    // Live only briefly: still the longest wait.
    await vi.advanceTimersByTimeAsync(30_000);
    const brief = latestSocket();
    brief.open();
    brief.acknowledgeSubscribes();
    brief.drop();
    await vi.advanceTimersByTimeAsync(29_999);
    expect(latestSocket()).toBe(brief);
    await vi.advanceTimersByTimeAsync(1);

    // Live longer than that wait: the next starts over at 1 s.
    const lasting = latestSocket();
    expect(lasting).not.toBe(brief);
    lasting.open();
    lasting.acknowledgeSubscribes();
    await vi.advanceTimersByTimeAsync(30_001);
    lasting.drop();
    await vi.advanceTimersByTimeAsync(1_000);
    expect(latestSocket()).not.toBe(lasting);
  });

  // Fix round 1, W3: a hub that accepts and drops every connection at once
  // isn't retried every second.
  it("keeps backing off while each connection drops as soon as it's live", async () => {
    channel.follow(CpuTopic, vi.fn());
    const delays: number[] = [];
    for (let attempt = 0; attempt < 4; attempt += 1) {
      const socket = latestSocket();
      socket.open();
      socket.acknowledgeSubscribes();
      expect(channel.state.value).toBe("live");
      socket.drop();
      let waited = 0;
      while (latestSocket() === socket) {
        await vi.advanceTimersByTimeAsync(250);
        waited += 250;
      }
      delays.push(waited);
    }
    expect(delays).toEqual([1_000, 2_000, 4_000, 8_000]);
  });

  // Fix round 1, W7: an open socket the hub doesn't answer on is dead.
  it("drops and replaces a socket that leaves a subscribe unanswered for 10 s", async () => {
    const warn = vi.spyOn(console, "warn").mockImplementation(() => undefined);
    const resubscribed = vi.fn();
    channel.onResubscribed(resubscribed);
    channel.follow(CpuTopic, vi.fn());
    const silent = latestSocket();
    silent.open();
    await vi.advanceTimersByTimeAsync(9_999);
    expect(silent.readyState).toBe(FakeWebSocket.OPEN);
    await vi.advanceTimersByTimeAsync(1);
    expect(silent.readyState).toBe(FakeWebSocket.CLOSED);
    expect(channel.state.value).toBe("reconnecting");
    expect(warn).toHaveBeenCalledOnce();

    await vi.advanceTimersByTimeAsync(1_000);
    const next = latestSocket();
    expect(next).not.toBe(silent);
    next.open();
    next.acknowledgeSubscribes();
    expect(channel.state.value).toBe("live");
    expect(resubscribed).toHaveBeenCalledOnce();

    // A follow on the open socket is held to the same wait.
    channel.follow(NasState, vi.fn());
    await vi.advanceTimersByTimeAsync(10_000);
    expect(next.readyState).toBe(FakeWebSocket.CLOSED);
  });

  it("keeps a socket that answers in time", async () => {
    channel.follow(CpuTopic, vi.fn());
    channel.follow(NasState, vi.fn());
    const socket = latestSocket();
    socket.open();
    await vi.advanceTimersByTimeAsync(9_000);
    socket.receive({ type: "subscribed", topic: CpuTopic });
    await vi.advanceTimersByTimeAsync(9_000);
    socket.receive({ type: "subscribed", topic: NasState });
    await vi.advanceTimersByTimeAsync(60_000);
    expect(socket.readyState).toBe(FakeWebSocket.OPEN);
    expect(FakeWebSocket.opened).toHaveLength(1);
  });

  it("waits a random part of each delay, at least half, so tabs don't retry together", async () => {
    vi.spyOn(Math, "random").mockReturnValue(0);
    channel.follow(CpuTopic, vi.fn());
    latestSocket().drop();
    await vi.advanceTimersByTimeAsync(499);
    expect(FakeWebSocket.opened).toHaveLength(1);
    await vi.advanceTimersByTimeAsync(1);
    expect(FakeWebSocket.opened).toHaveLength(2);
  });

  it("refetches after the first attempt fails, since the panels loaded without the channel", async () => {
    const resubscribed = vi.fn();
    channel.onResubscribed(resubscribed);
    channel.follow(CpuTopic, vi.fn());
    latestSocket().drop();
    await vi.advanceTimersByTimeAsync(1_000);
    const socket = latestSocket();
    socket.open();
    socket.acknowledgeSubscribes();
    expect(resubscribed).toHaveBeenCalledOnce();
  });

  // Fix round 1, W10.
  it("ignores what a socket it has replaced still delivers", async () => {
    vi.spyOn(console, "warn").mockImplementation(() => undefined);
    const listener = vi.fn();
    channel.follow(CpuTopic, listener);
    const silent = latestSocket();
    silent.open();
    await vi.advanceTimersByTimeAsync(10_000);
    silent.receive({ type: "event", topic: CpuTopic, data: { samples: [] } });
    silent.receive({ type: "subscribed", topic: CpuTopic });
    expect(listener).not.toHaveBeenCalled();
    expect(channel.state.value).toBe("reconnecting");
  });

  // m2/accounts-and-sessions, Decisions: the end of the session looks like any other
  // drop, and like a refused handshake.
  it("asks who is signed in after each drop and failed attempt, and reconnects only after the answer", async () => {
    let answer = () => {};
    checkSession.mockImplementation(
      () =>
        new Promise((resolve) => {
          answer = resolve;
        }),
    );
    channel.follow(CpuTopic, vi.fn());
    latestSocket().open();
    expect(checkSession).not.toHaveBeenCalled();
    latestSocket().drop();
    expect(checkSession).toHaveBeenCalledOnce();
    await vi.advanceTimersByTimeAsync(60_000);
    channel.follow(NasState, vi.fn());
    expect(FakeWebSocket.opened).toHaveLength(1);
    answer();
    await vi.advanceTimersByTimeAsync(1_000);
    expect(FakeWebSocket.opened).toHaveLength(2);

    latestSocket().drop();
    expect(checkSession).toHaveBeenCalledTimes(2);
    // The session has ended, so the app closes the channel before the answer is passed on.
    channel.close();
    answer();
    await vi.advanceTimersByTimeAsync(60_000);
    expect(FakeWebSocket.opened).toHaveLength(2);
  });

  it("reconnects also when asking who is signed in fails", async () => {
    const warn = vi.spyOn(console, "warn").mockImplementation(() => undefined);
    checkSession.mockRejectedValueOnce(new Error("no answer"));
    channel.follow(CpuTopic, vi.fn());
    latestSocket().drop();
    await vi.advanceTimersByTimeAsync(1_000);
    expect(FakeWebSocket.opened).toHaveLength(2);
    expect(warn).toHaveBeenCalledOnce();
  });

  it("follows nothing once closed", () => {
    channel.close();
    const stop = channel.follow(CpuTopic, vi.fn());
    expect(channel.followedCount.value).toBe(0);
    expect(FakeWebSocket.opened).toHaveLength(0);
    stop();
  });

  it("stops reconnecting once closed", async () => {
    channel.follow(CpuTopic, vi.fn());
    const socket = latestSocket();
    channel.close();
    socket.drop();
    await vi.advanceTimersByTimeAsync(60_000);
    expect(FakeWebSocket.opened).toHaveLength(1);
  });
});

describe("liveChannelUrl", () => {
  it("is the page's host, over wss unless it's a page of the dev server", () => {
    expect(liveChannelUrl({ protocol: "http:", host: "localhost:5173" })).toBe(
      "ws://localhost:5173/api/v1/live",
    );
    expect(liveChannelUrl({ protocol: "https:", host: "hub.example.test" })).toBe(
      "wss://hub.example.test/api/v1/live",
    );
  });
});
