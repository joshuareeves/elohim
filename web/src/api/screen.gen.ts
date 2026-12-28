/** Generated from api/screen.schema.json by json-schema-to-typescript (task generate). Do not edit. */

/**
 * A screen, section or panel ID: lower-case words joined by hyphens or underscores (so a module ID fits). Section and panel IDs are unique within their screen. Those of a module's section and panels on a served screen begin with the module's ID and --, which no core ID has in it, so what comes before the first -- is the module that a panel is from.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "Identifier".
 */
export type Identifier = string;
/**
 * Text shown to the user.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "Label".
 */
export type Label = string;
/**
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "Panel".
 */
export type Panel = PanelTypeRules & {
  id: Identifier;
  type: PanelType;
  title?: Label;
  /**
   * Settings for the panel type: presentation, and JSON pointers (RFC 6901) that pick fields of the bound data. Each type has its own options schema (SummaryStripOptions, TableOptions and so on); an option that names a link is scoped like a binding.
   */
  options?: {
    [k: string]: unknown;
  };
  binding?: Binding;
  live?: LiveUpdates;
  layout: Layout;
  /**
   * More charts about the same thing, which open below a chart in the same card when the user asks for them. They fetch, and follow their topics, only while they're open.
   *
   * @minItems 1
   * @maxItems 4
   */
  details?:
    | [DetailChart]
    | [DetailChart, DetailChart]
    | [DetailChart, DetailChart, DetailChart]
    | [DetailChart, DetailChart, DetailChart, DetailChart];
  /**
   * Whether the panel's card is left out while its series have no data in the range, for what a whole kind of machine doesn't have. Without it the card says that there's no data.
   */
  omittedWithoutData?: boolean;
};
/**
 * What each panel type requires: its options schema, and for some a binding kind or a title. The UI reads options through types generated from the *Options definitions (web/src/screens/panelOptions.ts), so the generated Panel type doesn't carry these rules (tsType, a json-schema-to-typescript hint the validators ignore).
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "PanelTypeRules".
 */
export type PanelTypeRules = unknown;
/**
 * A type from the panel catalog: the M1 types. Public types are part of the module contract; hostList, hostHeader, hostBanners, hostEnrollment, hostToken, overview, releaseStatus, developerMode, hubBackup, hubRestore, restoreNotice, zoneList, zoneHeader, zoneChip, groupedTemperatures, diskUsage, moduleOrigin and hostModules are internal, for the core only.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "PanelType".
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
  | "hostList"
  | "hostHeader"
  | "hostBanners"
  | "hostEnrollment"
  | "hostToken"
  | "overview"
  | "releaseStatus"
  | "developerMode"
  | "hubBackup"
  | "hubRestore"
  | "restoreNotice"
  | "zoneList"
  | "zoneHeader"
  | "zoneChip"
  | "groupedTemperatures"
  | "diskUsage"
  | "moduleOrigin"
  | "hostModules";
/**
 * Where the panel's data comes from, not how to fetch it: the panel's first value, and what's refetched after the live channel reconnects.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "Binding".
 */
export type Binding = APIBinding | CapabilityBinding | MetricsBinding | ModuleEventsBinding;
/**
 * Where a parameter's value comes from: a parameter of the page's route (such as the machine ID), or a fixed value.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "ParameterSource".
 */
export type ParameterSource = RouteParameter | FixedParameter;
/**
 * A module's ID (docs/specs/m1/module-sdk.md). core is reserved.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "ModuleID".
 */
export type ModuleID = string;
/**
 * A capability or event name, as a module declares it in Describe (docs/specs/m1/module-sdk.md AC 1).
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "Name".
 */
export type Name = string;
/**
 * Which machine: a parameter of the page's route (such as the host page's machine ID), or, in core screens only, a fixed machine ID.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "MachineSource".
 */
export type MachineSource = RouteParameter | FixedMachine;
/**
 * A machine's ID, as the live channel's topics take it (api/live.schema.json).
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "MachineID".
 */
export type MachineID = string;
/**
 * @minItems 1
 * @maxItems 16
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "SeriesList".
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
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "SeriesName".
 */
export type SeriesName = string;
/**
 * A live topic that updates the panel in place, beside its binding: a panel with a live topic has a binding too, since a live topic isn't a data source on its own. Scoped like bindings: a module's panels may follow only series in its own namespace and its own events, never machine state or the fleet.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "LiveUpdates".
 */
export type LiveUpdates = FleetUpdates | MachineStateUpdates | MetricSamplesUpdates | ModuleEventsUpdates;
/**
 * A chart of a panel's details: a chart panel that has no place in the grid.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "DetailChart".
 */
export type DetailChart = PartsOfWholeRules & {
  id: Identifier;
  title: Label;
  options?: ChartOptions;
  binding: MetricsBinding;
  live?: LiveUpdates;
};
/**
 * Parts of a whole take at most three parts, the style guide's grey shades. The whole they're shown as ratios of isn't one of them.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "PartsOfWholeRules".
 */
export type PartsOfWholeRules = unknown;
/**
 * A value of a metric's label, exactly.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "LabelValue".
 */
export type LabelValue = string;
/**
 * How a number is shown: ratio as a percentage, bytes and bytesPerSecond in binary multiples, celsius in degrees, seconds as a duration. Charts of a metric take the unit from the series name's suffix (_ratio, _bytes, _bytes_per_second, _celsius, _seconds) unless the panel names one.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "Unit".
 */
export type Unit = "number" | "ratio" | "bytes" | "bytesPerSecond" | "celsius" | "seconds";
/**
 * A problem's status: down, critical or warning (docs/design/ui-style-guide.md §2).
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "ProblemSeverity".
 */
export type ProblemSeverity = "down" | "critical" | "warning";
/**
 * A path in the UI, with an optional query: never another site or scheme.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "InternalPath".
 */
export type InternalPath = string;
/**
 * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "Pointer".
 */
export type Pointer = string;

/**
 * A screen declared from the panel catalog (docs/specs/m1/ui-shell.md): sections, and in each a list of panels with their catalog type, options, data binding, live topic and layout. What a module declares is ModulePanels instead, whose panels have the same format: the hub puts them in their places on the host screen that it serves. The hub checks every declaration against this schema and its bindings (internal/hub/screens); the UI's types are generated from it (task generate).
 */
export interface Screen {
  id: Identifier;
  title: Label;
  object?: ScreenObject;
  /**
   * In display order. A screen with more than one section shows the section list.
   *
   * @minItems 1
   * @maxItems 32
   */
  sections: [Section, ...Section[]];
}
/**
 * Makes the screen the page of one object, such as a host (docs/design/ui-style-guide.md §5): a header, and panels above every section. The object is what the header, a hostHeader panel, is bound to. The page reads it first, and shows no panel before it's there. list is the list that has the object, which the breadcrumbs lead to. listPage is the page that the list is a section of, such as Settings, if it is: the breadcrumbs begin with it. Header action panels have their place in headerActions only, on such a page. Core screens only.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "ScreenObject".
 */
export interface ScreenObject {
  header: Panel;
  /**
   * Panels above the header and every section, at the full width, such as what is wrong with the object.
   *
   * @maxItems 64
   */
  banners?: Panel[];
  /**
   * Header actions beside the header's own. On the host screen that the hub serves, those of the machine's modules.
   *
   * @minItems 1
   * @maxItems 32
   */
  headerActions?: [Panel, ...Panel[]];
  /**
   * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
   */
  namePointer: string;
  list: LinkAction;
  listPage?: LinkAction;
  /**
   * Text shown to the user.
   */
  notFoundMessage: string;
}
/**
 * An operation from the hub's OpenAPI contract (api/openapi.yaml). Core screens only. The panels of a screen that bind to the same operation with the same parameters share one request, so they always show the same moment; each applies its own pointer to the response.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "APIBinding".
 */
export interface APIBinding {
  kind: "api";
  /**
   * The operation's operationId.
   */
  operation: string;
  parameters?: OperationParameters;
  /**
   * The part of the response the panel shows, as a JSON pointer (RFC 6901). The whole response when absent.
   */
  pointer?: string;
  /**
   * How often to fetch the response again while the page is shown, in seconds, for what no live topic announces, such as the values of meters. Counted from the last fetch, whatever it was for. Of panels that share a request the shortest interval counts. Without one, only the page's other reasons to refetch count: a live event, a reconnect, or coming back to the page.
   */
  refetchIntervalSeconds?: number;
}
/**
 * The operation's parameters, by name.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "OperationParameters".
 */
export interface OperationParameters {
  [k: string]: ParameterSource;
}
/**
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "RouteParameter".
 */
export interface RouteParameter {
  route: string;
}
export interface FixedParameter {
  value: string;
}
/**
 * A capability of a module on one machine, run with the panel's input. A module's panels only, and only the module's own capabilities.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "CapabilityBinding".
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
 * A metrics history query for one machine. Core screens bind to core series; a module's panels to series in its own namespace.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "MetricsBinding".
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
   * The time range, 1h by default. In a section with a range picker it's the one picked there instead.
   */
  range?: "1h" | "6h" | "24h" | "7d" | "30d";
}
/**
 * The latest events of a module on one machine that the hub has kept, newest first, or only those with one name. The data is a list of the API's module events (listModuleEvents), each with id, module, event, time and summary. A module's panels only: its own events, and as event only one that it declares. It doesn't follow new ones by itself: the panel's live topic does.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "ModuleEventsBinding".
 */
export interface ModuleEventsBinding {
  kind: "moduleEvents";
  module: ModuleID;
  event?: Name;
  machine: MachineSource;
}
/**
 * The fleet topic: any machine was added, removed or changed. For a panel about all machines. Core screens only.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "FleetUpdates".
 */
export interface FleetUpdates {
  topic: "fleet";
}
/**
 * The machine-state topic for one machine. Core screens only.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "MachineStateUpdates".
 */
export interface MachineStateUpdates {
  topic: "machineState";
  machine: MachineSource;
}
/**
 * The metric-samples topics of one machine's series, as they're stored.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "MetricSamplesUpdates".
 */
export interface MetricSamplesUpdates {
  topic: "metricSamples";
  machine: MachineSource;
  series: SeriesList;
}
/**
 * The module-events topic for one machine, optionally narrowed to one module and one of its events. A module's panels must name it as the module, and only events it declares.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "ModuleEventsUpdates".
 */
export interface ModuleEventsUpdates {
  topic: "moduleEvents";
  machine: MachineSource;
  module?: ModuleID;
  event?: Name;
}
/**
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "Layout".
 */
export interface Layout {
  /**
   * How many of the grid's 12 columns the panel spans.
   */
  span: number;
}
/**
 * A chart of the bound metrics (docs/design/ui-style-guide.md, Meters and charts): each series' average as a line, with its min/max band behind it.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "ChartOptions".
 */
export interface ChartOptions {
  /**
   * What the series are, which decides their colors: single (light grey), pair (one grey, mirrored around the axis: the first metric above, the second below; with a labelKey, one color for each of its values instead, such as each interface, at most 5 and the rest as Other), partsOfWhole (areas stacked in grey shades, in order; at most three series), categories (the dusty palette, at most 5, the rest as Other). The default is single for one series and categories otherwise. Hosts in their identity colors aren't declarable until a binding yields one series per host (docs/specs/m1/ui-shell.md, Decisions).
   */
  seriesKind?: "single" | "pair" | "partsOfWhole" | "categories";
  /**
   * Display names by series (namespace.name).
   */
  names?: {
    [k: string]: Label;
  };
  /**
   * The label whose value names each series, such as interface; takes precedence over names.
   */
  labelKey?: string;
  /**
   * The labelKey's values in the order to show them, each with its display name if it isn't the value itself (1m as 1 min). Values that aren't listed follow.
   *
   * @minItems 0
   * @maxItems 64
   */
  labelValues?: {
    value: LabelValue;
    name?: Label;
  }[];
  /**
   * Values of the labelKey whose series the chart leaves out, such as idle among the CPU's states. They don't count in Other either.
   *
   * @minItems 0
   * @maxItems 64
   */
  omittedLabelValues?: LabelValue[];
  /**
   * What Other is of the series past the five largest: their sum, their average or the highest of them. The default is sum; summing temperatures, for one, would mean nothing.
   */
  other?: "sum" | "average" | "highest";
  unit?: Unit;
  /**
   * A metric series as namespace.name, such as core.cpu_usage_ratio (docs/specs/m1/metrics-collection.md).
   */
  totalSeries?: string;
  /**
   * The meter whose thresholds the chart draws, as the hub has them (GET /api/v1/metrics/thresholds). In a chart of parts of a whole they are for the first part. Core screens only.
   */
  thresholdsOf?: "memory" | "disk";
  /**
   * @minItems 0
   * @maxItems 4
   */
  thresholds?:
    | []
    | [Threshold]
    | [Threshold, Threshold]
    | [Threshold, Threshold, Threshold]
    | [Threshold, Threshold, Threshold, Threshold];
}
/**
 * A threshold line, dashed in its status's color.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "Threshold".
 */
export interface Threshold {
  value: number;
  severity: ProblemSeverity;
  label?: Label;
}
/**
 * A link to another page of the UI, as an action's button. Core screens only.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "LinkAction".
 */
export interface LinkAction {
  label: Label;
  to: InternalPath;
}
/**
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "Section".
 */
export interface Section {
  id: Identifier;
  title: Label;
  /**
   * The small heading that the section stands under in the section list. Sections with the same one stand together.
   */
  group?: string;
  /**
   * Whether the section has a range picker above its panels: 1 h, 6 h, 24 h, 7 d or 30 d, 1 h until the user picks another, remembered for the screen. It counts for every metrics binding in the section, so none of them may have a range of its own.
   */
  hasRangePicker?: boolean;
  /**
   * In display order, laid out on a 12-column grid.
   *
   * @minItems 1
   * @maxItems 64
   */
  panels: [Panel, ...Panel[]];
}
/**
 * The panels that a module declares in Describe, by where they go on the page of a host that it's enabled on. IDs are unique within the document and have at most 30 characters, since the hub puts the module's ID and -- in front of each. Panel types are the public ones; bindings and live topics are the module's own, of the machine that the route parameter machineId names. Its cards and header actions together follow at most 8 distinct live topics, and its section at most 64: one for each series of metric samples, and one for module events. No text holds a control or format character.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "ModulePanels".
 */
export interface ModulePanels {
  /**
   * Cards on the host Overview, after the core's, whose range picker counts for them too: any panel but a banner or a header action.
   *
   * @minItems 1
   * @maxItems 3
   */
  cards?: [Panel] | [Panel, Panel] | [Panel, Panel, Panel];
  /**
   * Header actions, beside the host's own.
   *
   * @minItems 1
   * @maxItems 2
   */
  headerActions?: [Panel] | [Panel, Panel];
  section?: ModuleSection;
}
/**
 * A section of the module's own on the host page.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "ModuleSection".
 */
export interface ModuleSection {
  title: Label;
  /**
   * The core's group in the section list that the section stands in, after the core's sections there: System, Workloads or Host.
   */
  group: "system" | "workloads" | "host";
  /**
   * As a screen's section has it.
   */
  hasRangePicker?: boolean;
  /**
   * In display order, without header actions. The hub puts one before them that says which module they're from, so there is one fewer than in a screen's section.
   *
   * @minItems 1
   * @maxItems 63
   */
  panels: [Panel, ...Panel[]];
}
/**
 * A value picked from the data and its label.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "Field".
 */
export interface Field {
  label: Label;
  pointer: Pointer;
  unit?: Unit;
}
/**
 * A row of key figures, such as counts by state or a machine's current values. One that the data doesn't have is shown as —.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "SummaryStripOptions".
 */
export interface SummaryStripOptions {
  /**
   * A warning above the figures, shown while the data has true at the pointer: that they couldn't be read, for one, which says nothing about what they measure.
   */
  warning?: {
    pointer: Pointer;
    message: Label;
  };
  /**
   * @minItems 1
   * @maxItems 8
   */
  items:
    | [
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * A problem's status: down, critical or warning (docs/design/ui-style-guide.md §2).
           */
          state?: "down" | "critical" | "warning";
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          statePointer?: string;
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          namePointer?: string;
        }
      ]
    | [
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * A problem's status: down, critical or warning (docs/design/ui-style-guide.md §2).
           */
          state?: "down" | "critical" | "warning";
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          statePointer?: string;
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          namePointer?: string;
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * A problem's status: down, critical or warning (docs/design/ui-style-guide.md §2).
           */
          state?: "down" | "critical" | "warning";
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          statePointer?: string;
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          namePointer?: string;
        }
      ]
    | [
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * A problem's status: down, critical or warning (docs/design/ui-style-guide.md §2).
           */
          state?: "down" | "critical" | "warning";
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          statePointer?: string;
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          namePointer?: string;
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * A problem's status: down, critical or warning (docs/design/ui-style-guide.md §2).
           */
          state?: "down" | "critical" | "warning";
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          statePointer?: string;
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          namePointer?: string;
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * A problem's status: down, critical or warning (docs/design/ui-style-guide.md §2).
           */
          state?: "down" | "critical" | "warning";
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          statePointer?: string;
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          namePointer?: string;
        }
      ]
    | [
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * A problem's status: down, critical or warning (docs/design/ui-style-guide.md §2).
           */
          state?: "down" | "critical" | "warning";
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          statePointer?: string;
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          namePointer?: string;
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * A problem's status: down, critical or warning (docs/design/ui-style-guide.md §2).
           */
          state?: "down" | "critical" | "warning";
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          statePointer?: string;
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          namePointer?: string;
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * A problem's status: down, critical or warning (docs/design/ui-style-guide.md §2).
           */
          state?: "down" | "critical" | "warning";
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          statePointer?: string;
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          namePointer?: string;
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * A problem's status: down, critical or warning (docs/design/ui-style-guide.md §2).
           */
          state?: "down" | "critical" | "warning";
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          statePointer?: string;
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          namePointer?: string;
        }
      ]
    | [
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * A problem's status: down, critical or warning (docs/design/ui-style-guide.md §2).
           */
          state?: "down" | "critical" | "warning";
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          statePointer?: string;
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          namePointer?: string;
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * A problem's status: down, critical or warning (docs/design/ui-style-guide.md §2).
           */
          state?: "down" | "critical" | "warning";
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          statePointer?: string;
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          namePointer?: string;
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * A problem's status: down, critical or warning (docs/design/ui-style-guide.md §2).
           */
          state?: "down" | "critical" | "warning";
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          statePointer?: string;
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          namePointer?: string;
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * A problem's status: down, critical or warning (docs/design/ui-style-guide.md §2).
           */
          state?: "down" | "critical" | "warning";
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          statePointer?: string;
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          namePointer?: string;
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * A problem's status: down, critical or warning (docs/design/ui-style-guide.md §2).
           */
          state?: "down" | "critical" | "warning";
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          statePointer?: string;
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          namePointer?: string;
        }
      ]
    | [
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * A problem's status: down, critical or warning (docs/design/ui-style-guide.md §2).
           */
          state?: "down" | "critical" | "warning";
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          statePointer?: string;
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          namePointer?: string;
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * A problem's status: down, critical or warning (docs/design/ui-style-guide.md §2).
           */
          state?: "down" | "critical" | "warning";
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          statePointer?: string;
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          namePointer?: string;
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * A problem's status: down, critical or warning (docs/design/ui-style-guide.md §2).
           */
          state?: "down" | "critical" | "warning";
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          statePointer?: string;
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          namePointer?: string;
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * A problem's status: down, critical or warning (docs/design/ui-style-guide.md §2).
           */
          state?: "down" | "critical" | "warning";
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          statePointer?: string;
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          namePointer?: string;
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * A problem's status: down, critical or warning (docs/design/ui-style-guide.md §2).
           */
          state?: "down" | "critical" | "warning";
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          statePointer?: string;
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          namePointer?: string;
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * A problem's status: down, critical or warning (docs/design/ui-style-guide.md §2).
           */
          state?: "down" | "critical" | "warning";
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          statePointer?: string;
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          namePointer?: string;
        }
      ]
    | [
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * A problem's status: down, critical or warning (docs/design/ui-style-guide.md §2).
           */
          state?: "down" | "critical" | "warning";
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          statePointer?: string;
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          namePointer?: string;
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * A problem's status: down, critical or warning (docs/design/ui-style-guide.md §2).
           */
          state?: "down" | "critical" | "warning";
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          statePointer?: string;
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          namePointer?: string;
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * A problem's status: down, critical or warning (docs/design/ui-style-guide.md §2).
           */
          state?: "down" | "critical" | "warning";
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          statePointer?: string;
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          namePointer?: string;
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * A problem's status: down, critical or warning (docs/design/ui-style-guide.md §2).
           */
          state?: "down" | "critical" | "warning";
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          statePointer?: string;
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          namePointer?: string;
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * A problem's status: down, critical or warning (docs/design/ui-style-guide.md §2).
           */
          state?: "down" | "critical" | "warning";
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          statePointer?: string;
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          namePointer?: string;
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * A problem's status: down, critical or warning (docs/design/ui-style-guide.md §2).
           */
          state?: "down" | "critical" | "warning";
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          statePointer?: string;
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          namePointer?: string;
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * A problem's status: down, critical or warning (docs/design/ui-style-guide.md §2).
           */
          state?: "down" | "critical" | "warning";
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          statePointer?: string;
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          namePointer?: string;
        }
      ]
    | [
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * A problem's status: down, critical or warning (docs/design/ui-style-guide.md §2).
           */
          state?: "down" | "critical" | "warning";
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          statePointer?: string;
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          namePointer?: string;
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * A problem's status: down, critical or warning (docs/design/ui-style-guide.md §2).
           */
          state?: "down" | "critical" | "warning";
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          statePointer?: string;
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          namePointer?: string;
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * A problem's status: down, critical or warning (docs/design/ui-style-guide.md §2).
           */
          state?: "down" | "critical" | "warning";
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          statePointer?: string;
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          namePointer?: string;
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * A problem's status: down, critical or warning (docs/design/ui-style-guide.md §2).
           */
          state?: "down" | "critical" | "warning";
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          statePointer?: string;
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          namePointer?: string;
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * A problem's status: down, critical or warning (docs/design/ui-style-guide.md §2).
           */
          state?: "down" | "critical" | "warning";
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          statePointer?: string;
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          namePointer?: string;
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * A problem's status: down, critical or warning (docs/design/ui-style-guide.md §2).
           */
          state?: "down" | "critical" | "warning";
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          statePointer?: string;
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          namePointer?: string;
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * A problem's status: down, critical or warning (docs/design/ui-style-guide.md §2).
           */
          state?: "down" | "critical" | "warning";
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          statePointer?: string;
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          namePointer?: string;
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * A problem's status: down, critical or warning (docs/design/ui-style-guide.md §2).
           */
          state?: "down" | "critical" | "warning";
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          statePointer?: string;
          /**
           * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
           */
          namePointer?: string;
        }
      ];
  minItems?: 0;
}
/**
 * A list in the list pattern (docs/design/ui-style-guide.md §4). The data, after the binding's pointer, is an array of items; the pointers pick each item's fields.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "TableOptions".
 */
export interface TableOptions {
  /**
   * Text shown to the user.
   */
  itemName: string;
  emptyMessage?: Label;
  /**
   * Whether the list also has the tile layout: for things you manage, each with a state and a few vital signs. Long lists of uniform records are table only (the default).
   */
  tilesAllowed?: boolean;
  idPointer: Pointer;
  /**
   * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
   */
  namePointer?: string;
  /**
   * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
   */
  timePointer?: string;
  /**
   * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
   */
  statePointer?: string;
  reasonPointer?: Pointer;
  /**
   * @minItems 0
   * @maxItems 16
   */
  columns?:
    | []
    | [Field]
    | [Field, Field]
    | [Field, Field, Field]
    | [Field, Field, Field, Field]
    | [Field, Field, Field, Field, Field]
    | [Field, Field, Field, Field, Field, Field]
    | [Field, Field, Field, Field, Field, Field, Field]
    | [Field, Field, Field, Field, Field, Field, Field, Field]
    | [Field, Field, Field, Field, Field, Field, Field, Field, Field]
    | [Field, Field, Field, Field, Field, Field, Field, Field, Field, Field]
    | [Field, Field, Field, Field, Field, Field, Field, Field, Field, Field, Field]
    | [Field, Field, Field, Field, Field, Field, Field, Field, Field, Field, Field, Field]
    | [Field, Field, Field, Field, Field, Field, Field, Field, Field, Field, Field, Field, Field]
    | [Field, Field, Field, Field, Field, Field, Field, Field, Field, Field, Field, Field, Field, Field]
    | [Field, Field, Field, Field, Field, Field, Field, Field, Field, Field, Field, Field, Field, Field, Field]
    | [Field, Field, Field, Field, Field, Field, Field, Field, Field, Field, Field, Field, Field, Field, Field, Field];
}
/**
 * One value as a metric number. Bound to metrics, it shows the first series' latest average.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "StatOptions".
 */
export interface StatOptions {
  pointer?: Pointer;
  unit?: Unit;
  /**
   * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
   */
  statePointer?: string;
  reasonPointer?: Pointer;
}
/**
 * One field of a form: a JSON Schema for a string, number, integer or boolean, in the subset the form renders. pattern is checked by the hub, not in the browser.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "FormField".
 */
export interface FormField {
  type: "string" | "number" | "integer" | "boolean";
  title: Label;
  description?: string;
  default?: string | number | boolean;
  /**
   * @minItems 1
   * @maxItems 64
   */
  enum?: [string, ...string[]];
  minLength?: number;
  maxLength?: number;
  pattern?: string;
  minimum?: number;
  maximum?: number;
}
/**
 * The form's fields, as a JSON Schema object in the subset the form renders: no references, nesting or arrays. Without any field the form is only its button.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "FormSchema".
 */
export interface FormSchema {
  type: "object";
  properties: {
    [k: string]: FormField;
  };
  /**
   * @maxItems 32
   */
  required?: string[];
  additionalProperties?: never;
}
/**
 * A form rendered from a JSON Schema, with inline validation. Bound to a capability, submitting runs it with the form's values and shows the result. With stored it's a form for what the hub stores instead.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "FormOptions".
 */
export interface FormOptions {
  schema: FormSchema;
  /**
   * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
   */
  valuePointer?: string;
  submitLabel?: Label;
  /**
   * What a form bound to a capability shows of its result, beside how long the run took and the size of the answer: these fields, each left out while its value is empty. Without it the whole result, as JSON; an empty list shows nothing of it.
   *
   * @minItems 0
   * @maxItems 16
   */
  result?:
    | []
    | [ResultField]
    | [ResultField, ResultField]
    | [ResultField, ResultField, ResultField]
    | [ResultField, ResultField, ResultField, ResultField]
    | [ResultField, ResultField, ResultField, ResultField, ResultField]
    | [ResultField, ResultField, ResultField, ResultField, ResultField, ResultField]
    | [ResultField, ResultField, ResultField, ResultField, ResultField, ResultField, ResultField]
    | [ResultField, ResultField, ResultField, ResultField, ResultField, ResultField, ResultField, ResultField]
    | [
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField
      ]
    | [
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField
      ]
    | [
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField
      ]
    | [
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField
      ]
    | [
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField
      ]
    | [
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField
      ]
    | [
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField
      ]
    | [
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField,
        ResultField
      ];
  stored?: StoredForm;
}
/**
 * A value of a capability's result and its label.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "ResultField".
 */
export interface ResultField {
  label: Label;
  pointer: Pointer;
  unit?: Unit;
  /**
   * The words for some of its values, such as Succeeded for true. A value that isn't listed is shown as it is.
   *
   * @minItems 1
   * @maxItems 16
   */
  valueNames?:
    | [ValueName]
    | [ValueName, ValueName]
    | [ValueName, ValueName, ValueName]
    | [ValueName, ValueName, ValueName, ValueName]
    | [ValueName, ValueName, ValueName, ValueName, ValueName]
    | [ValueName, ValueName, ValueName, ValueName, ValueName, ValueName]
    | [ValueName, ValueName, ValueName, ValueName, ValueName, ValueName, ValueName]
    | [ValueName, ValueName, ValueName, ValueName, ValueName, ValueName, ValueName, ValueName]
    | [ValueName, ValueName, ValueName, ValueName, ValueName, ValueName, ValueName, ValueName, ValueName]
    | [ValueName, ValueName, ValueName, ValueName, ValueName, ValueName, ValueName, ValueName, ValueName, ValueName]
    | [
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName
      ]
    | [
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName
      ]
    | [
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName
      ]
    | [
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName
      ]
    | [
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName
      ]
    | [
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName,
        ValueName
      ];
}
/**
 * The words for one value.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "ValueName".
 */
export interface ValueName {
  value: string | number | boolean;
  name: Label;
}
/**
 * Makes a form one for values that the hub stores. A section has at most one, also counting one among the banners of an object's page, since the page's Save bar saves one form. A field follows the bound data until it's changed. The page's Save bar sends the changed fields only, text without the spaces around it and an optional field that was emptied as null, but one in lists as a list, also when it's empty. Core screens only.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "StoredForm".
 */
export interface StoredForm {
  /**
   * The operationId of the PATCH operation that stores the changes. It answers with what is stored then, as the operation of the panel's binding does.
   */
  operation: string;
  parameters?: OperationParameters;
  /**
   * What to say, and at which field, when the hub refuses the changes because of something else that it stores (409). The hub's own words in the Save bar without it.
   */
  conflict?: {
    /**
     * The name of the form's field that the message shows at.
     */
    field: string;
    message: Label;
  };
  /**
   * The choices of fields that are picked from a few, by the field's name.
   */
  choices?: {
    [k: string]: FieldChoices;
  };
  /**
   * The choices of fields that are picked from what the hub has, by the field's name. A field is here or in choices, not in both.
   */
  fetchedChoices?: {
    [k: string]: FetchedChoices;
  };
  /**
   * The optional text fields that hold a list, by the field's name. Such a field has only its type, title and description: the other options are for a single value. The bound data has a list of texts for such a field, which is a text field of several lines then, with one entry on each. Saving sends the lines without the spaces around them and without empty ones. An empty list is a value too, never null. A field is here or has choices, not both.
   */
  lists?: {
    [k: string]: FieldList;
  };
}
/**
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "FieldChoices".
 */
export interface FieldChoices {
  /**
   * A first choice, for leaving an optional field without a value.
   */
  none?: {
    label: Label;
    /**
     * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
     */
    standsForPointer?: string;
  };
  /**
   * @minItems 1
   * @maxItems 32
   */
  options: [FieldChoice, ...FieldChoice[]];
}
/**
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "FieldChoice".
 */
export interface FieldChoice {
  value: string;
  label: Label;
  /**
   * A color of the identity palette (docs/design/ui-style-guide.md), shown before the label, which has to name it.
   */
  swatch?: "aqua" | "violet" | "pink" | "teal" | "orchid" | "mint" | "magenta" | "periwinkle";
}
/**
 * Choices that an operation answers with, for an optional field, which is a dropdown then. While they can't be read, the field shows the value that is stored, and only this field can't be changed.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "FetchedChoices".
 */
export interface FetchedChoices {
  /**
   * The operationId of the GET operation that has them. It takes no parameters.
   */
  operation: string;
  /**
   * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
   */
  listPointer: string;
  /**
   * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
   */
  valuePointer: string;
  /**
   * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
   */
  labelPointer: string;
  /**
   * Words after the name of an item that has true at the pointer, such as (exposed).
   */
  mark?: {
    pointer: Pointer;
    text: Label;
  };
  /**
   * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
   */
  storedItemPointer?: string;
  /**
   * Text shown to the user.
   */
  noneLabel: string;
  /**
   * Text shown to the user.
   */
  emptyHint: string;
}
/**
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "FieldList".
 */
export interface FieldList {
  /**
   * The list that the button under the field fills in, which waits for Save like anything typed.
   *
   * @maxItems 32
   */
  default: string[];
}
/**
 * A problem banner with its fix action. It shows only while the message in the data is a non-empty string.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "BannerOptions".
 */
export interface BannerOptions {
  messagePointer: Pointer;
  /**
   * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
   */
  severityPointer?: string;
  severity?: ProblemSeverity;
  action?: LinkAction;
}
/**
 * Read-only text in Roboto Mono, with a copy button.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "CodeOptions".
 */
export interface CodeOptions {
  pointer?: Pointer;
}
/**
 * A button in the page header, labelled with the panel's title.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "HeaderActionOptions".
 */
export interface HeaderActionOptions {
  action?: LinkAction;
  /**
   * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
   */
  disabledReasonPointer?: string;
}
/**
 * Internal. The hosts in the list pattern, as tiles with their vital signs or as a table. The panel knows the API's machine, so the data is an array of those (listMachines).
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "HostListOptions".
 */
export interface HostListOptions {
  /**
   * Keeps the chosen filters in the page's address, so that links, reload and Back work. Only for the list its screen is about: two lists would share them.
   */
  keepsFiltersInAddress?: boolean;
}
/**
 * Internal. The header of a host's page: its icon, name, state and key facts, and the update of its agent. The panel knows the API's machine, so the data is one of those (getMachine). It takes no options.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "HostHeaderOptions".
 */
export interface HostHeaderOptions {}
/**
 * Internal. A banner for each condition about a host's connection at warning or worse, with its fix where there is one. The data is the API's machine (getMachine). It takes no options.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "HostBannersOptions".
 */
export interface HostBannersOptions {}
/**
 * Internal. A host's enrollment banner: the install bundle of a token that the page issued, shown once, or what became of the host's token, with Issue new token where that's the fix. The data is the API's machine (getMachine). It takes no options.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "HostEnrollmentOptions".
 */
export interface HostEnrollmentOptions {}
/**
 * Internal. Issue new token for a host, with the platform it's for; the bundle shows in the enrollment banner. The data is the API's machine (getMachine). It takes no options.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "HostTokenOptions".
 */
export interface HostTokenOptions {}
/**
 * Internal. The fleet summed up: the hosts counted by state, what needs attention, and the hot spots. The panel knows the API's overview, so the data is one of those (getOverview), and there is nothing to choose.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "OverviewOptions".
 */
export interface OverviewOptions {}
/**
 * Internal. Whether the hub has the signed list of its own release's files, with its version, and a banner with the reason while it fails to get one. The data is the API's release status (getRelease). It takes no options.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "ReleaseStatusOptions".
 */
export interface ReleaseStatusOptions {}
/**
 * Internal. The switch for developer mode, which acts at once and asks before turning it off. The data is the API's settings (getSettings). It takes no options.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "DeveloperModeOptions".
 */
export interface DeveloperModeOptions {}
/**
 * Internal. The card for backing the hub up: its backup folder, the switch for the metric history, the button, and the backups. The data is the API's state of the backups (getBackups). It takes no options.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "HubBackupOptions".
 */
export interface HubBackupOptions {}
/**
 * Internal. The card for restoring the hub from a backup or from the data that the last restore replaced, which it can also delete. While the hub restarts for it, a page that says so covers the app. The data is the API's state of the backups (getBackups). It takes no options.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "HubRestoreOptions".
 */
export interface HubRestoreOptions {}
/**
 * Internal. The notice after a restore of the hub: to which time, which hosts need a new token, and which haven't answered since. Nothing shows without one. An Admin dismisses it. The data is the API's notice (getRestoreNotice); the hosts are the ones that the screen reads with listMachines. It takes no options.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "RestoreNoticeOptions".
 */
export interface RestoreNoticeOptions {}
/**
 * Internal. The zones in the list pattern, as a table. The panel knows the API's zone, so the data is an array of those (listZones). It takes no options.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "ZoneListOptions".
 */
export interface ZoneListOptions {}
/**
 * Internal. The header of a zone's page: its name, how many hosts are in it, and Delete zone, which asks first. The panel knows the API's zone, so the data is one of those (getZone). It takes no options.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "ZoneHeaderOptions".
 */
export interface ZoneHeaderOptions {}
/**
 * Internal. The chip of a zone as it will look, from what the section's form for stored values shows in its fields name and exposed. So it has no binding, and it takes no options.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "ZoneChipOptions".
 */
export interface ZoneChipOptions {}
/**
 * Internal. Temperature sensors grouped by their names (CPU, storage, network, board), each group's hottest as a line; expanding shows each sensor with its high and critical lines. Bound to core.temperature_celsius, and optionally core.temperature_high_celsius and core.temperature_critical_celsius.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "GroupedTemperaturesOptions".
 */
export interface GroupedTemperaturesOptions {
  /**
   * The label naming each sensor (default sensor).
   */
  sensorLabel?: string;
}
/**
 * Internal. A row for each mount, in the order of their paths: a meter with its state, the space used of the total, and a small line of its history. Bound to core.disk_used_bytes and core.disk_total_bytes. It takes no options.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "DiskUsageOptions".
 */
export interface DiskUsageOptions {}
/**
 * Internal. Says which module of the host a section's panels are from, always, and while that module is failed also why. The hub puts it first in every module's section. The data is the API's list of the host's modules (listMachineModules).
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "ModuleOriginOptions".
 */
export interface ModuleOriginOptions {
  module: ModuleID;
}
/**
 * Internal. A card for each module of the host, in the order of their IDs: its state with the reason, whether it can run on the host, the switch that enables it and the form of its settings, from its config schema. The data is the API's list of the host's modules (listMachineModules). It takes no options.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "HostModulesOptions".
 */
export interface HostModulesOptions {}
