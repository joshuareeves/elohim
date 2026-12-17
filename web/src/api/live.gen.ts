/** Generated from api/live.schema.json by json-schema-to-typescript (task generate). Do not edit. */

/**
 * A message on the live channel, the WebSocket at /api/v1/live (docs/specs/m1/ui-shell.md). Each is one JSON text message, with no name twice in one object. The client subscribes to topics; the hub acknowledges and then sends an event each time something on a subscribed topic changes. The channel says only what changed since the page loaded: the hub keeps no replay buffer, so after a reconnect the client subscribes again and refetches over the REST API. The hub takes at most 256 live connections at once (503 beyond), a connection may hold at most 256 subscriptions, and its messages may be at most 4 KiB. The hub pings each connection and closes one that doesn't answer. A client too slow to take its events is disconnected; it gets close code 1008 if the close message can still reach it. The UI's types are generated from this schema (task generate).
 */
export type LiveMessage = ClientMessage | ServerMessage;
/**
 * A message from the client to the hub. A message that isn't a ClientMessageEnvelope closes the connection (code 1008, or 1003 for a binary message); one that is, but whose topic isn't a Topic, is refused.
 */
export type ClientMessage = SubscribeMessage | UnsubscribeMessage;
/**
 * What a subscription follows. The M1 topics are per machine.
 */
export type Topic = MachineStateTopic | MetricSamplesTopic | ModuleEventsTopic;
export type MachineID = string;
/**
 * A message from the hub to the client.
 */
export type ServerMessage = SubscribedMessage | UnsubscribedMessage | RefusedMessage | EventMessage;

/**
 * Start receiving a topic's events. Subscribing to a topic already held is acknowledged again and counts once.
 */
export interface SubscribeMessage {
  type: "subscribe";
  topic: Topic;
}
/**
 * A machine's state: up or down, enrollment progress, update state.
 */
export interface MachineStateTopic {
  kind: "machineState";
  machineId: MachineID;
}
/**
 * New samples of one of a machine's metric series, as they're stored.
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
 * Something changed on a subscribed topic.
 */
export interface EventMessage {
  type: "event";
  topic: Topic;
  /**
   * What changed. Its fields depend on the topic kind and are defined by the spec that publishes to it.
   */
  data: {
    [k: string]: unknown;
  };
}
