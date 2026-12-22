import { inject, type InjectionKey, readonly, ref, type Ref } from "vue";

import type { ClientMessage, Topic } from "../api/live.gen";
import { readServerMessage, topicKey } from "./liveMessages";

/**
 * Where the live channel is: connecting for the first time, live (connected,
 * with every subscription acknowledged), or reconnecting after a drop or a
 * failed attempt, until it's live again.
 */
export type LiveState = "connecting" | "live" | "reconnecting";

/** Receives the data of each event on a followed topic. */
export type LiveListener = (data: Record<string, unknown>) => void;

/**
 * Called once the hub acknowledges the subscribe a follow sent: from then
 * on every change arrives as an event, so a panel refetches now to have
 * whatever changed between its first fetch and the acknowledgment.
 */
export type SubscribedListener = () => void;

/**
 * A session's live channel (docs/specs/m1/ui-shell.md): one WebSocket to the
 * hub's /api/v1/live, carrying a subscription for each topic some panel on
 * screen follows. Get it with `useLiveChannel`.
 */
export interface LiveChannel {
  /**
   * Follows a topic: `listener` gets the data of every event on it until the
   * returned function is called, which a component does when it unmounts.
   * The first follower of a topic subscribes to it (opening the socket if
   * it isn't yet) and the last to leave unsubscribes. When the hub
   * acknowledges that subscribe, `onSubscribed` is called for each follower
   * then (on the first connection, or on a socket already open); after a
   * reconnect `onResubscribed` is called instead. An event that arrives for
   * a topic nobody follows any more (it can, after the unsubscribe's
   * acknowledgment) is dropped.
   */
  follow(topic: Topic, listener: LiveListener, onSubscribed?: SubscribedListener): () => void;
  /**
   * Calls `listener` each time the channel is live again after a drop or a
   * failed attempt: every topic followed is subscribed again, so a panel
   * refetches now to catch up with what it missed. Returns the function that
   * stops it.
   */
  onResubscribed(listener: () => void): () => void;
  readonly state: Readonly<Ref<LiveState>>;
  /** How many topics are followed now: a drop matters only while some are. */
  readonly followedCount: Readonly<Ref<number>>;
}

/** A live channel its owner can close for good, as the end of a session does. */
export interface ClosableLiveChannel extends LiveChannel {
  /** Closes the socket and stops reconnecting; following after it does nothing. */
  close(): void;
}

// After each drop or failed attempt the channel asks who is signed in, and
// reconnects only once that is settled: the hub closes the socket with code 4401
// when the session has ended (api/live.schema.json), and refuses the handshake
// without one, which the browser doesn't tell apart from any other failure. If the
// session has ended, its owner closes the channel meanwhile.
//
// Then it waits 1 s, and twice as long after each failure, up to 30 s,
// each wait cut by up to half at random so tabs don't all retry at once.
// Every failure counts alike: a 503 can mean the hub is full or shutting down.
// A connection
// counts as a success, and starts the waits over, only once it has stayed
// live longer than the next wait would be: a hub that accepts and then drops
// every connection is retried ever more slowly too.
const FirstDelayMilliseconds = 1_000;
const LongestDelayMilliseconds = 30_000;

// How long a subscribe may go unanswered before the socket counts as dead
// (open, but the hub isn't answering) and is replaced.
const AnswerTimeoutMilliseconds = 10_000;

/** The wait before reconnecting after `failedAttempts` failures in a row, before the random cut. */
function reconnectDelay(failedAttempts: number): number {
  return Math.min(LongestDelayMilliseconds, FirstDelayMilliseconds * 2 ** failedAttempts);
}

/** The live channel's address for a page at `location`: the same host, ws or wss to match http or https. */
export function liveChannelUrl(location: Pick<Location, "protocol" | "host">): string {
  return `${location.protocol === "https:" ? "wss:" : "ws:"}//${location.host}/api/v1/live`;
}

interface Followed {
  topic: Topic;
  followers: Set<{ listener: LiveListener; onSubscribed?: SubscribedListener }>;
}

/**
 * Creates a live channel to `url`. The socket opens when the first topic is
 * followed and stays open; when it drops (or can't open) it calls
 * `checkSession`, which resolves once the hub has said who is signed in or can't
 * be asked, and closes the channel if the session has ended. If it rejects, that
 * is logged and the channel reconnects all the same. It reconnects with backoff,
 * subscribes again to every topic followed, and then tells the
 * `onResubscribed` listeners. A socket that leaves a subscribe unanswered
 * for 10 s is dropped and replaced the same way. The app makes one for each
 * session in a tab (`useLiveChannel`).
 */
export function createLiveChannel(
  url: string,
  checkSession: () => Promise<void>,
): ClosableLiveChannel {
  const followed = new Map<string, Followed>();
  const resubscribedListeners = new Set<() => void>();
  const state = ref<LiveState>("connecting");
  const followedCount = ref(0);
  let socket: WebSocket | undefined;
  let reconnectTimer: ReturnType<typeof setTimeout> | undefined;
  let failedAttempts = 0;
  // When the socket last became live (Date.now()); undefined while it isn't.
  let liveSince: number | undefined;
  // Set by a drop or a failed attempt: the next time the channel is live,
  // what's on screen may have missed changes.
  let hasMissedChanges = false;
  // The answers still due to the subscribes sent on this socket, and the
  // timer that drops it if the next doesn't come in time.
  let answersDue = 0;
  let answerTimer: ReturnType<typeof setTimeout> | undefined;
  let closed = false;

  function send(message: ClientMessage) {
    if (socket?.readyState === WebSocket.OPEN) socket.send(JSON.stringify(message));
  }

  // Waits up to AnswerTimeoutMilliseconds for the next answer due, if any.
  function awaitAnswers() {
    clearTimeout(answerTimer);
    answerTimer =
      answersDue > 0 ? setTimeout(answersOverdue, AnswerTimeoutMilliseconds) : undefined;
  }

  function subscribe(topic: Topic) {
    if (socket?.readyState !== WebSocket.OPEN) return;
    send({ type: "subscribe", topic });
    answersDue += 1;
    awaitAnswers();
  }

  function becomeLive() {
    if (state.value !== "live") liveSince = Date.now();
    state.value = "live";
    if (!hasMissedChanges) return;
    hasMissedChanges = false;
    for (const listener of [...resubscribedListeners]) listener();
  }

  function scheduleReconnect() {
    hasMissedChanges = true;
    state.value = "reconnecting";
    const delay = reconnectDelay(failedAttempts) * (0.5 + Math.random() / 2);
    failedAttempts += 1;
    void checkSession()
      .catch((checkError: unknown) => {
        // Nothing says that the session has ended, so it reconnects all the same.
        console.warn("Asking who is signed in failed; the live channel reconnects.", checkError);
      })
      .then(() => {
        if (!closed) reconnectTimer = setTimeout(connect, delay);
      });
  }

  // Forgets the socket (closed, or about to be) and reconnects.
  function dropSocket() {
    const hasStayedLive =
      liveSince !== undefined && Date.now() - liveSince > reconnectDelay(failedAttempts);
    if (hasStayedLive) failedAttempts = 0;
    liveSince = undefined;
    socket = undefined;
    answersDue = 0;
    awaitAnswers();
    if (!closed) scheduleReconnect();
  }

  function answersOverdue() {
    console.warn("The live channel left a subscribe unanswered; reconnecting.");
    const unanswering = socket;
    dropSocket();
    unanswering?.close();
  }

  // A subscribe's answer, either acknowledgment or refusal.
  function answerReceived() {
    if (answersDue === 0) return;
    answersDue -= 1;
    awaitAnswers();
    if (answersDue === 0) becomeLive();
  }

  function receive(text: string) {
    const message = readServerMessage(text);
    if (message === undefined) {
      console.warn("The live channel sent a message the UI can't read; it was dropped.");
      return;
    }
    switch (message.type) {
      case "refused":
        // The panel still has its binding's data; it just won't update live.
        console.warn(`The hub refused a live subscription: ${message.reason}`);
        answerReceived();
        return;
      case "subscribed": {
        // After a reconnect, onResubscribed tells every panel at once instead.
        const isResubscription = hasMissedChanges;
        answerReceived();
        const entry = followed.get(topicKey(message.topic));
        if (isResubscription || entry === undefined) return;
        for (const { onSubscribed } of [...entry.followers]) onSubscribed?.();
        return;
      }
      case "unsubscribed":
        return;
      case "event": {
        const entry = followed.get(topicKey(message.topic));
        // Nobody follows the topic any more: the event crossed the unsubscribe.
        if (entry === undefined) return;
        for (const { listener } of [...entry.followers]) listener(message.data);
        return;
      }
    }
  }

  function connect() {
    const opening = new WebSocket(url);
    socket = opening;
    // Each listener ignores a socket already replaced (or closed for good).
    opening.addEventListener("open", () => {
      if (socket !== opening) return;
      for (const { topic } of followed.values()) subscribe(topic);
      if (answersDue === 0) becomeLive();
    });
    opening.addEventListener("message", (event: MessageEvent<unknown>) => {
      if (socket !== opening) return;
      if (typeof event.data === "string") receive(event.data);
    });
    // A failed handshake fires error, then close; close alone reconnects.
    opening.addEventListener("close", () => {
      if (socket !== opening) return;
      dropSocket();
    });
  }

  return {
    follow(topic, listener, onSubscribed) {
      if (closed) return () => undefined;
      const key = topicKey(topic);
      let entry = followed.get(key);
      if (entry === undefined) {
        entry = { topic, followers: new Set() };
        followed.set(key, entry);
        followedCount.value = followed.size;
        subscribe(topic);
        // After a drop it reconnects in its own time.
        if (socket === undefined && state.value === "connecting") connect();
      }
      const follower = { listener, onSubscribed };
      entry.followers.add(follower);
      const followedEntry = entry;
      return () => {
        followedEntry.followers.delete(follower);
        if (followedEntry.followers.size > 0 || followed.get(key) !== followedEntry) return;
        followed.delete(key);
        followedCount.value = followed.size;
        send({ type: "unsubscribe", topic });
      };
    },
    onResubscribed(listener) {
      const registered = () => {
        listener();
      };
      resubscribedListeners.add(registered);
      return () => resubscribedListeners.delete(registered);
    },
    state: readonly(state),
    followedCount: readonly(followedCount),
    close() {
      closed = true;
      clearTimeout(reconnectTimer);
      clearTimeout(answerTimer);
      answerTimer = undefined;
      const closingSocket = socket;
      socket = undefined;
      closingSocket?.close();
    },
  };
}

/** Gives the live channel to every component below the one that provides it. */
export const liveChannelKey: InjectionKey<LiveChannel> = Symbol("liveChannel");

/** The session's live channel, which `SignedInApp` provides. Call it in a component's setup. */
export function useLiveChannel(): LiveChannel {
  const channel = inject(liveChannelKey);
  if (channel === undefined) throw new Error("nothing here provides a live channel");
  return channel;
}
