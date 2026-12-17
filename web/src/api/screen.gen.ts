/** Generated from api/screen.schema.json by json-schema-to-typescript (task generate). Do not edit. */

/**
 * A screen, section or panel ID: lower-case words joined by hyphens or underscores (so a module ID fits). Section and panel IDs are unique within their screen.
 */
export type Identifier = string;
/**
 * Text shown to the user.
 */
export type Label = string;
/**
 * A type from the panel catalog: the M1 types. Public types are part of the module contract; hostTiles, needsAttention, hotSpots and groupedTemperatures are internal, for core screens only.
 */
export type PanelType =
  | "summaryStrip"
  | "table"
  | "stat"
  | "chart"
  | "form"
  | "banner"
  | "code"
  | "headerAction"
  | "hostTiles"
  | "needsAttention"
  | "hotSpots"
  | "groupedTemperatures";
/**
 * Where the panel's data comes from, not how to fetch it: the panel's first value, and what's refetched after the live channel reconnects.
 */
export type Binding = APIBinding | CapabilityBinding | MetricsBinding;
/**
 * Where a parameter's value comes from: a parameter of the page's route (such as the machine ID), or a fixed value.
 */
export type ParameterSource = RouteParameter | FixedParameter;
/**
 * A module's ID (docs/specs/m1/module-sdk.md). core is reserved.
 */
export type ModuleID = string;
/**
 * A capability or event name, as a module declares it in Describe (docs/specs/m1/module-sdk.md AC 1).
 */
export type Name = string;
/**
 * Which machine: a parameter of the page's route (such as the host page's machine ID), or, in core screens only, a fixed machine ID.
 */
export type MachineSource = RouteParameter | FixedMachine;
/**
 * A machine's ID, as the live channel's topics take it (api/live.schema.json).
 */
export type MachineID = string;
/**
 * @minItems 1
 * @maxItems 16
 */
export type SeriesList =
  | [SeriesName]
  | [SeriesName, SeriesName]
  | [SeriesName, SeriesName, SeriesName]
  | [SeriesName, SeriesName, SeriesName, SeriesName]
  | [SeriesName, SeriesName, SeriesName, SeriesName, SeriesName]
  | [SeriesName, SeriesName, SeriesName, SeriesName, SeriesName, SeriesName]
  | [SeriesName, SeriesName, SeriesName, SeriesName, SeriesName, SeriesName, SeriesName]
  | [SeriesName, SeriesName, SeriesName, SeriesName, SeriesName, SeriesName, SeriesName, SeriesName]
  | [SeriesName, SeriesName, SeriesName, SeriesName, SeriesName, SeriesName, SeriesName, SeriesName, SeriesName]
  | [
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName
    ]
  | [
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName
    ]
  | [
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName
    ]
  | [
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName
    ]
  | [
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName
    ]
  | [
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName
    ]
  | [
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName,
      SeriesName
    ];
/**
 * A metric series as namespace.name, such as core.cpu_usage_ratio (docs/specs/m1/metrics-collection.md).
 */
export type SeriesName = string;
/**
 * A live topic that updates the panel in place, beside its binding: a panel with a live topic has a binding too, since a live topic isn't a data source on its own. Scoped like bindings: a module screen may follow only series in its own namespace and its own events, never machine state.
 */
export type LiveUpdates = MachineStateUpdates | MetricSamplesUpdates | ModuleEventsUpdates;

/**
 * A screen declared from the panel catalog (docs/specs/m1/ui-shell.md): sections, and in each a list of panels with their catalog type, options, data binding, live topic and layout. Core screens and module screens use this one format. The hub checks every declaration against this schema and its bindings (internal/hub/screens); the UI's types are generated from it (task generate).
 */
export interface Screen {
  id: Identifier;
  title: Label;
  /**
   * In display order. A screen with more than one section shows the section list.
   *
   * @minItems 1
   * @maxItems 32
   */
  sections: [Section, ...Section[]];
}
export interface Section {
  id: Identifier;
  title: Label;
  /**
   * In display order, laid out on a 12-column grid.
   *
   * @minItems 1
   * @maxItems 64
   */
  panels: [Panel, ...Panel[]];
}
export interface Panel {
  id: Identifier;
  type: PanelType;
  title?: Label;
  /**
   * Settings for the panel type, such as a table's columns. Fields of the bound data are picked with JSON pointers.
   */
  options?: {
    [k: string]: unknown;
  };
  binding?: Binding;
  live?: LiveUpdates;
  layout: Layout;
}
/**
 * An operation from the hub's OpenAPI contract (api/openapi.yaml). Core screens only.
 */
export interface APIBinding {
  kind: "api";
  /**
   * The operation's operationId.
   */
  operation: string;
  /**
   * The operation's parameters, by name.
   */
  parameters?: {
    [k: string]: ParameterSource;
  };
  /**
   * The part of the response the panel shows, as a JSON pointer (RFC 6901). The whole response when absent.
   */
  pointer?: string;
}
export interface RouteParameter {
  route: string;
}
export interface FixedParameter {
  value: string;
}
/**
 * A capability of a module on one machine, run with the panel's input. Module screens only, and only the module's own capabilities.
 */
export interface CapabilityBinding {
  kind: "capability";
  module: ModuleID;
  capability: Name;
  machine: MachineSource;
}
export interface FixedMachine {
  value: MachineID;
}
/**
 * A metrics history query for one machine. Core screens bind to core series; a module screen to series in its own namespace.
 */
export interface MetricsBinding {
  kind: "metrics";
  machine: MachineSource;
  series: SeriesList;
  /**
   * Exact label filters.
   */
  labels?: {
    [k: string]: string;
  };
  /**
   * The default time range, before the user picks another.
   */
  range?: "1h" | "6h" | "24h" | "7d" | "30d";
}
/**
 * The machine-state topic for one machine. Core screens only.
 */
export interface MachineStateUpdates {
  topic: "machineState";
  machine: MachineSource;
}
/**
 * The metric-samples topics of one machine's series, as they're stored.
 */
export interface MetricSamplesUpdates {
  topic: "metricSamples";
  machine: MachineSource;
  series: SeriesList;
}
/**
 * The module-events topic for one machine, optionally narrowed to one module and one of its events. A module screen must name itself as the module, and only events it declares.
 */
export interface ModuleEventsUpdates {
  topic: "moduleEvents";
  machine: MachineSource;
  module?: ModuleID;
  event?: Name;
}
export interface Layout {
  /**
   * How many of the grid's 12 columns the panel spans.
   */
  span: number;
}
