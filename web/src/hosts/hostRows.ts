import type { ListColumn, ListFilter, ListRow } from "../lists/listModel";
import { type HealthState } from "../components/shared/healthState";
import { isZoneId, NoZoneLabel } from "../zones/zone";
import { type Host, PlatformNames, updateText } from "./host";

/** The fields of a host that the View menu can hide: everything but its name, state and reason. */
export type HostColumnKey =
  | "address"
  | "hardware"
  | "os"
  | "cpu"
  | "memory"
  | "disk"
  | "temperature"
  | "update"
  | "zone"
  | "agentVersion"
  | "uptime"
  | "lastSeen";

/**
 * The columns of the hosts table, and the fields of a host's tile. The zone
 * and the vital signs come first, right after the state: not every column fits
 * into a window.
 */
export const HostColumns: (ListColumn & { key: HostColumnKey })[] = [
  { key: "zone", label: "Zone" },
  { key: "cpu", label: "CPU" },
  { key: "memory", label: "Memory" },
  { key: "disk", label: "Disk" },
  { key: "temperature", label: "Temperature" },
  { key: "update", label: "Update" },
  { key: "address", label: "Address", tableOnly: true },
  { key: "hardware", label: "Hardware" },
  { key: "os", label: "OS" },
  { key: "agentVersion", label: "Agent version", tableOnly: true },
  { key: "uptime", label: "Uptime", tableOnly: true },
  { key: "lastSeen", label: "Last seen", tableOnly: true },
];

/** The states a host can be in. None is deliberately off before hosts can be paused (M3). */
export const HostStates: HealthState[] = [
  "down",
  "critical",
  "warning",
  "informational",
  "healthy",
];

/**
 * What a host's tile has under its name, state and reason, from top to bottom:
 * what it runs on, its meters and its temperature.
 */
export const HostTileParts = ["machine", "meters", "temperature"];

const PlatformFilterKey = "platform";
const ZoneFilterKey = "zone";
/** The zone filter's value for hosts in none. */
const NoZoneValue = "none";
const zoneCollator = new Intl.Collator(undefined, { numeric: true, sensitivity: "base" });

/** The filter of hosts by what their agent is installed on. */
export const platformFilter: ListFilter = {
  key: PlatformFilterKey,
  label: "Platform",
  options: Object.entries(PlatformNames).map(([value, label]) => ({ value, label })),
};

/**
 * The filter of hosts by their zone, by its ID, and `none` for hosts in none:
 * the zones that the hosts of `rows` are in, by name, and those of `chosen` beside them,
 * which stay so that a list filtered to a zone without hosts says that none
 * match, by the name that `lastNames` has for them. What can't be a zone's ID
 * isn't one of them. Undefined while no host is in a zone and none is chosen.
 */
export function zoneFilter(
  rows: readonly HostRow[],
  chosen: string[],
  lastNames: ReadonlyMap<string, string>,
): ListFilter | undefined {
  const names = new Map<string, string>();
  let hasHostWithout = false;
  for (const {
    host: { zone },
  } of rows) {
    if (zone === undefined) hasHostWithout = true;
    else names.set(zone.id, zone.name);
  }
  for (const zoneId of chosen) {
    if (isZoneId(zoneId) && !names.has(zoneId))
      names.set(zoneId, lastNames.get(zoneId) ?? "Unknown zone");
  }
  if (names.size === 0) return undefined;
  const options: ListFilter["options"] = [];
  if (hasHostWithout || chosen.includes(NoZoneValue))
    options.push({ value: NoZoneValue, label: NoZoneLabel });
  const byName: ListFilter["options"] = [];
  for (const [value, label] of names) byName.push({ value, label });
  byName.sort((first, second) => zoneCollator.compare(first.label, second.label));
  for (const option of byName) options.push(option);
  return { key: ZoneFilterKey, label: "Zone", options };
}

/** A host as a row of the list pattern: its cells and its tile are drawn from `host`, so `values` is empty. */
export interface HostRow extends ListRow {
  host: Host;
}

/**
 * Makes a host's row: what the list orders, searches and filters by.
 * `hostIndex` is the host's place in the data, the key of one without an ID.
 */
export function hostRow(host: Host, hostIndex: number): HostRow {
  const sortValues: Record<HostColumnKey, string | number | undefined> = {
    address: host.address,
    hardware: host.hardware,
    os: host.os,
    cpu: host.cpu?.value,
    memory: host.memory?.value,
    disk: host.disk?.value,
    temperature: host.temperature?.value,
    update: host.update && updateText(host.update),
    zone: host.zone?.name,
    agentVersion: host.agentVersion,
    uptime: host.uptimeSeconds,
    lastSeen: host.lastSeenAt,
  };
  return {
    id: host.id ?? `host-${String(hostIndex)}`,
    name: host.name,
    kind: host.kind,
    link: host.link,
    state: host.state,
    furtherStates: host.problemStates,
    stateWord: host.stateWord,
    reason: host.reason,
    values: {},
    sortValues,
    host,
    searchText: `${host.name}\n${host.address}`,
    filterValues: {
      [PlatformFilterKey]: host.platform,
      [ZoneFilterKey]: host.zone?.id ?? NoZoneValue,
    },
  };
}
