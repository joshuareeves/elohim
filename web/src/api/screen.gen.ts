/** Generated from api/screen.schema.json by json-schema-to-typescript (task generate). Do not edit. */

/**
 * A screen, section or panel ID: lower-case words joined by hyphens or underscores (so a module ID fits). Section and panel IDs are unique within their screen.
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
};
/**
 * What each panel type requires: its options schema, and for some a binding kind or a title. The UI reads options through types generated from the *Options definitions (web/src/screens/panelOptions.ts), so the generated Panel type doesn't carry these rules (tsType, a json-schema-to-typescript hint the validators ignore).
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "PanelTypeRules".
 */
export type PanelTypeRules = unknown;
/**
 * A type from the panel catalog: the M1 types. Public types are part of the module contract; hostTiles, needsAttention, hotSpots and groupedTemperatures are internal, for core screens only.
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
  | "hostTiles"
  | "needsAttention"
  | "hotSpots"
  | "groupedTemperatures";
/**
 * Where the panel's data comes from, not how to fetch it: the panel's first value, and what's refetched after the live channel reconnects.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "Binding".
 */
export type Binding = APIBinding | CapabilityBinding | MetricsBinding;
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
 * A live topic that updates the panel in place, beside its binding: a panel with a live topic has a binding too, since a live topic isn't a data source on its own. Scoped like bindings: a module screen may follow only series in its own namespace and its own events, never machine state or the fleet.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "LiveUpdates".
 */
export type LiveUpdates = FleetUpdates | MachineStateUpdates | MetricSamplesUpdates | ModuleEventsUpdates;
/**
 * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "Pointer".
 */
export type Pointer = string;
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
 * A value of a metric's label, exactly.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "LabelValue".
 */
export type LabelValue = string;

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
/**
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "Section".
 */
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
  /**
   * How often to fetch the response again while the page is shown, in seconds, for what no live topic announces, such as the values of meters. Counted from the last fetch, whatever it was for. Of panels that share a request the shortest interval counts. Without one, only the page's other reasons to refetch count: a live event, a reconnect, or coming back to the page.
   */
  refetchIntervalSeconds?: number;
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
 * A capability of a module on one machine, run with the panel's input. Module screens only, and only the module's own capabilities.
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
 * A metrics history query for one machine. Core screens bind to core series; a module screen to series in its own namespace.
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
   * The default time range, before the user picks another.
   */
  range?: "1h" | "6h" | "24h" | "7d" | "30d";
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
 * The module-events topic for one machine, optionally narrowed to one module and one of its events. A module screen must name itself as the module, and only events it declares.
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
 * A link from each item to its page: path holds {name} placeholders, each filled from the item by a pointer and escaped. Core screens only.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "ItemLink".
 */
export interface ItemLink {
  path: string;
  parameters: {
    [k: string]: Pointer;
  };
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
 * A row of key figures, such as counts by state.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "SummaryStripOptions".
 */
export interface SummaryStripOptions {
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
           * The status the figure counts: it takes that status's color while it's above zero.
           */
          state?: "down" | "critical" | "warning";
        }
      ]
    | [
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * The status the figure counts: it takes that status's color while it's above zero.
           */
          state?: "down" | "critical" | "warning";
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * The status the figure counts: it takes that status's color while it's above zero.
           */
          state?: "down" | "critical" | "warning";
        }
      ]
    | [
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * The status the figure counts: it takes that status's color while it's above zero.
           */
          state?: "down" | "critical" | "warning";
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * The status the figure counts: it takes that status's color while it's above zero.
           */
          state?: "down" | "critical" | "warning";
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * The status the figure counts: it takes that status's color while it's above zero.
           */
          state?: "down" | "critical" | "warning";
        }
      ]
    | [
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * The status the figure counts: it takes that status's color while it's above zero.
           */
          state?: "down" | "critical" | "warning";
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * The status the figure counts: it takes that status's color while it's above zero.
           */
          state?: "down" | "critical" | "warning";
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * The status the figure counts: it takes that status's color while it's above zero.
           */
          state?: "down" | "critical" | "warning";
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * The status the figure counts: it takes that status's color while it's above zero.
           */
          state?: "down" | "critical" | "warning";
        }
      ]
    | [
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * The status the figure counts: it takes that status's color while it's above zero.
           */
          state?: "down" | "critical" | "warning";
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * The status the figure counts: it takes that status's color while it's above zero.
           */
          state?: "down" | "critical" | "warning";
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * The status the figure counts: it takes that status's color while it's above zero.
           */
          state?: "down" | "critical" | "warning";
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * The status the figure counts: it takes that status's color while it's above zero.
           */
          state?: "down" | "critical" | "warning";
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * The status the figure counts: it takes that status's color while it's above zero.
           */
          state?: "down" | "critical" | "warning";
        }
      ]
    | [
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * The status the figure counts: it takes that status's color while it's above zero.
           */
          state?: "down" | "critical" | "warning";
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * The status the figure counts: it takes that status's color while it's above zero.
           */
          state?: "down" | "critical" | "warning";
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * The status the figure counts: it takes that status's color while it's above zero.
           */
          state?: "down" | "critical" | "warning";
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * The status the figure counts: it takes that status's color while it's above zero.
           */
          state?: "down" | "critical" | "warning";
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * The status the figure counts: it takes that status's color while it's above zero.
           */
          state?: "down" | "critical" | "warning";
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * The status the figure counts: it takes that status's color while it's above zero.
           */
          state?: "down" | "critical" | "warning";
        }
      ]
    | [
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * The status the figure counts: it takes that status's color while it's above zero.
           */
          state?: "down" | "critical" | "warning";
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * The status the figure counts: it takes that status's color while it's above zero.
           */
          state?: "down" | "critical" | "warning";
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * The status the figure counts: it takes that status's color while it's above zero.
           */
          state?: "down" | "critical" | "warning";
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * The status the figure counts: it takes that status's color while it's above zero.
           */
          state?: "down" | "critical" | "warning";
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * The status the figure counts: it takes that status's color while it's above zero.
           */
          state?: "down" | "critical" | "warning";
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * The status the figure counts: it takes that status's color while it's above zero.
           */
          state?: "down" | "critical" | "warning";
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * The status the figure counts: it takes that status's color while it's above zero.
           */
          state?: "down" | "critical" | "warning";
        }
      ]
    | [
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * The status the figure counts: it takes that status's color while it's above zero.
           */
          state?: "down" | "critical" | "warning";
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * The status the figure counts: it takes that status's color while it's above zero.
           */
          state?: "down" | "critical" | "warning";
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * The status the figure counts: it takes that status's color while it's above zero.
           */
          state?: "down" | "critical" | "warning";
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * The status the figure counts: it takes that status's color while it's above zero.
           */
          state?: "down" | "critical" | "warning";
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * The status the figure counts: it takes that status's color while it's above zero.
           */
          state?: "down" | "critical" | "warning";
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * The status the figure counts: it takes that status's color while it's above zero.
           */
          state?: "down" | "critical" | "warning";
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * The status the figure counts: it takes that status's color while it's above zero.
           */
          state?: "down" | "critical" | "warning";
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
          /**
           * The status the figure counts: it takes that status's color while it's above zero.
           */
          state?: "down" | "critical" | "warning";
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
  namePointer: Pointer;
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
 * The form's fields, as a JSON Schema object in the subset the form renders: no references, nesting or arrays.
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
 * A form rendered from a JSON Schema, with inline validation. Bound to a capability, submitting runs it with the form's values and shows the result.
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
 * A meter: a ratio from 0 to 1, grey while healthy.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "Meter".
 */
export interface Meter {
  label: Label;
  pointer: Pointer;
  /**
   * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
   */
  statePointer?: string;
}
/**
 * Internal. Beszel-style host tiles: the data is an array of hosts; the pointers pick each host's fields.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "HostTilesOptions".
 */
export interface HostTilesOptions {
  idPointer: Pointer;
  namePointer: Pointer;
  statePointer?: Pointer;
  reasonPointer?: Pointer;
  hardwarePointer?: Pointer;
  osPointer?: Pointer;
  /**
   * @minItems 0
   * @maxItems 4
   */
  meters?: [] | [Meter] | [Meter, Meter] | [Meter, Meter, Meter] | [Meter, Meter, Meter, Meter];
  /**
   * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
   */
  temperaturePointer?: string;
  /**
   * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
   */
  updateAvailablePointer?: string;
  link?: ItemLink;
  emptyMessage?: Label;
}
/**
 * Where an item names its host: the name, and the identity color of its chip.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "HostReference".
 */
export interface HostReference {
  namePointer: Pointer;
  colorPointer?: Pointer;
}
/**
 * Internal. The problems, worst first: the data is an array of conditions.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "NeedsAttentionOptions".
 */
export interface NeedsAttentionOptions {
  severityPointer: Pointer;
  reasonPointer: Pointer;
  host: HostReference;
  link?: ItemLink;
  emptyMessage?: Label;
}
/**
 * Internal. The busiest, fullest and hottest: each spot is an object in the data holding a value and its host.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "HotSpotsOptions".
 */
export interface HotSpotsOptions {
  /**
   * @minItems 1
   * @maxItems 6
   */
  spots:
    | [
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
        }
      ]
    | [
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
        }
      ]
    | [
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
        }
      ]
    | [
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
        }
      ]
    | [
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
        }
      ]
    | [
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
        },
        {
          label: Label;
          pointer: Pointer;
          unit?: Unit;
        }
      ];
  /**
   * A JSON pointer (RFC 6901) into the panel's data; the empty pointer is the whole of it.
   */
  valuePointer: string;
  host: HostReference;
}
/**
 * Internal. Temperature sensors grouped (CPU, storage, network, board), each group's hottest as a line; expanding shows each sensor with its high and critical lines. Bound to core.temperature_celsius, and optionally core.temperature_high_celsius and core.temperature_critical_celsius.
 *
 * This interface was referenced by `Screen`'s JSON-Schema
 * via the `definition` "GroupedTemperaturesOptions".
 */
export interface GroupedTemperaturesOptions {
  /**
   * The label naming each sensor (default sensor).
   */
  sensorLabel?: string;
  /**
   * The label naming each sensor's group (default group); sensors without one are in Board.
   */
  groupLabel?: string;
}
