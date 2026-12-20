import type { ListColumn, ListFilter, ListRow } from "../lists/listModel";
import { type HealthState } from "../components/shared/healthState";
import { type Host, PlatformNames, updateText, worstMeterState } from "./host";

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
  | "agentVersion"
  | "uptime"
  | "lastSeen";

/**
 * The columns of the hosts table, and the fields of a host's tile. The vital
 * signs come first: not every column fits into a window.
 */
export const HostColumns: (ListColumn & { key: HostColumnKey })[] = [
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

/** The filter of hosts by what their agent is installed on. */
export const platformFilter: ListFilter = {
  key: PlatformFilterKey,
  label: "Platform",
  options: Object.entries(PlatformNames).map(([value, label]) => ({ value, label })),
};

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
    stateWord: host.stateWord,
    vitalState: worstMeterState(host),
    reason: host.reason,
    values: {},
    sortValues,
    host,
    searchText: `${host.name}\n${host.address}`,
    filterValues: { [PlatformFilterKey]: host.platform },
  };
}
