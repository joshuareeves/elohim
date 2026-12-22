/** Generated from api/live.schema.json by json-schema-to-typescript (task generate). Do not edit. */

/**
 * A message on the live channel, the WebSocket at /api/v1/live (docs/specs/m1/ui-shell.md). Each is one JSON text message, with no name twice in one object. The client subscribes to topics; the hub acknowledges and then sends an event each time something on a subscribed topic changes. The channel says only what changed since the page loaded: the hub keeps no replay buffer, so after a reconnect the client subscribes again and refetches over the REST API. A connection needs a session, as the REST API does (401 without one). When the session ends, the hub closes the connection with code 4401: at once if the user signed out or their password was changed elsewhere, and otherwise within 30 seconds. The connection doesn't count as use of the session. The hub takes at most 256 live connections at once (503 beyond), a connection may hold at most 256 subscriptions, and its messages may be at most 4 KiB. The hub pings each connection and closes one that doesn't answer. A client too slow to take its events is disconnected; it gets close code 1008 if the close message can still reach it. The UI's types are generated from this schema (task generate).
 */
export type LiveMessage = ClientMessage | ServerMessage;
/**
 * A message from the client to the hub. A message that isn't a ClientMessageEnvelope closes the connection (code 1008, or 1003 for a binary message); one that is, but whose topic isn't a Topic, is refused.
 */
export type ClientMessage = SubscribeMessage | UnsubscribeMessage;
/**
 * What a subscription follows. All the M1 topics but the fleet's are per machine.
 */
export type Topic = FleetTopic | MachineStateTopic | MetricSamplesTopic | ModuleEventsTopic;
export type MachineID = string;
/**
 * A message from the hub to the client.
 */
export type ServerMessage = SubscribedMessage | UnsubscribedMessage | RefusedMessage | EventMessage;
/**
 * Something changed on a subscribed topic. What its data holds depends on the topic's kind (EventDataRules).
 */
export type EventMessage = EventDataRules & {
  type: "event";
  topic: Topic;
  /**
   * What changed, in the shape of the topic's kind (EventDataRules).
   */
  data: MetricSamplesData | ChangeData | ModuleEventData;
};
/**
 * Which data each topic kind's events carry (json2ts doesn't follow these if/then rules; tsType is its hint, which validators ignore). A module event is published as the hub receives it from the machine's agent (internal/hub/agents); the demo machine's come from its fake source (internal/hub/demo).
 */
export type EventDataRules = unknown;

/**
 * Start receiving a topic's events. Subscribing to a topic already held is acknowledged again and counts once.
 */
export interface SubscribeMessage {
  type: "subscribe";
  topic: Topic;
}
/**
 * Every registered machine: which there are, and whatever MachineStateTopic has an event for, besides the changes of a machine's modules. One event stands for all the machines that changed at that moment, so a list of them follows this topic rather than each machine's.
 */
export interface FleetTopic {
  kind: "fleet";
}
/**
 * How a machine is shown: its name, address, port, color and icon, the health that its connection gives it and the conditions behind that, its update, and its modules: which are enabled, with their configs, how its agent describes them, panels included, and the state of each. Not the values of its meters, a health or conditions that come from them, or the wording of a reason.
 */
export interface MachineStateTopic {
  kind: "machineState";
  machineId: MachineID;
}
/**
 * New samples of one of a machine's metric series, as they're stored. A sample taken more than a minute ago, or before the newest one published for the machine, has no event: an agent sends what it collected while it wasn't connected, oldest first, and the page gets that when it refetches.
 */
export interface MetricSamplesTopic {
  kind: "metricSamples";
  machineId: MachineID;
  /**
   * The series as namespace.name, such as core.cpu_usage_ratio (docs/specs/m1/metrics-collection.md).
   */
  series: string;
}
/**
 * Events from the modules on a machine.
 */
export interface ModuleEventsTopic {
  kind: "moduleEvents";
  machineId: MachineID;
}
/**
 * Stop receiving a topic's events. Unsubscribing from a topic not held is acknowledged too. An event published while the hub handles this message may still arrive after the acknowledgment.
 */
export interface UnsubscribeMessage {
  type: "unsubscribe";
  topic: Topic;
}
/**
 * The subscription is active: every later change on the topic arrives as an event. Refetch over REST after this, not before, so no change falls between the two.
 */
export interface SubscribedMessage {
  type: "subscribed";
  topic: Topic;
}
export interface UnsubscribedMessage {
  type: "unsubscribed";
  topic: Topic;
}
/**
 * A subscribe or unsubscribe the hub didn't carry out, with the reason: the topic isn't one the hub serves, or the connection holds as many subscriptions as it may. The connection stays open.
 */
export interface RefusedMessage {
  type: "refused";
  /**
   * The topic as the client sent it, which may not be a valid Topic.
   */
  topic: {
    [k: string]: unknown;
  };
  reason: string;
}
/**
 * The samples of the topic's series just stored, one per label set: a series such as core.temperature_celsius has one per sensor. A panel showing the series appends each to the line with the same labels.
 */
export interface MetricSamplesData {
  /**
   * @maxItems 256
   */
  samples: MetricSample[];
}
/**
 * One stored sample of a series.
 */
export interface MetricSample {
  /**
   * The label set the sample belongs to; empty for a series without labels.
   */
  labels: {
    [k: string]: string;
  };
  /**
   * When it was taken, as Unix milliseconds.
   */
  time: number;
  value: number;
}
/**
 * The data of machineState and fleet events: nothing. They say that something changed, and a panel following the topic refetches its binding to read what.
 */
export interface ChangeData {}
/**
 * One event a module emitted: which module and event, when, and a one-line summary. A panel following the topic refetches its binding on each event; one narrowed to a module and event (screen.schema.json ModuleEventsUpdates) only on those.
 */
export interface ModuleEventData {
  /**
   * The module's ID (docs/specs/m1/module-sdk.md).
   */
  module: string;
  /**
   * The event's name, as the module declares it.
   */
  event: string;
  /**
   * When it happened, as Unix milliseconds.
   */
  time: number;
  summary: string;
}
