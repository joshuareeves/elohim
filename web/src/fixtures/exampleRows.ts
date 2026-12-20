import type { HealthState } from "../components/shared/healthState";
import type { ListColumn, ListRow } from "../lists/listModel";

/** Made-up rows for the fixture pages, until real screens use the list pattern. */
export const ExampleColumns: ListColumn[] = [
  { key: "kind", label: "Kind" },
  { key: "load", label: "Load" },
  { key: "uptime", label: "Uptime" },
];

const Reasons: Partial<Record<HealthState, string>> = {
  down: "No heartbeat for 12 minutes",
  critical: "Disk 96% full",
  warning: "Memory above 85%",
  off: "Paused since 3 March",
};
const ActionLabels: Record<HealthState, string> = {
  down: "Investigate",
  critical: "Investigate",
  warning: "Investigate",
  informational: "Open",
  healthy: "Open",
  off: "Resume",
};
const Kinds = ["Server", "Router", "Raspberry Pi"];
// Repeating pattern of 23 rows: a few problems, mostly healthy, two deliberately off.
const StateCycle: HealthState[] = [
  "healthy",
  "healthy",
  "warning",
  "healthy",
  "down",
  "healthy",
  "critical",
  "healthy",
  "off",
  "healthy",
  "healthy",
];

function formatDays(days: number): string {
  return days === 1 ? "1 day" : `${String(days)} days`;
}

function buildRows(): ListRow[] {
  const rows: ListRow[] = [];
  for (let position = 0; position < 23; position += 1) {
    const state = StateCycle[position % StateCycle.length] ?? "healthy";
    const id = `example-${String(position + 1).padStart(2, "0")}`;
    const isOff = state === "off";
    rows.push({
      id,
      name: id,
      state,
      reason: Reasons[state],
      values: {
        kind: Kinds[position % Kinds.length] ?? "Server",
        load: isOff ? "—" : `${String(10 + ((position * 7) % 80))}%`,
        uptime: isOff ? "—" : formatDays(1 + ((position * 5) % 40)),
      },
      actionLabel: ActionLabels[state],
    });
  }
  return rows;
}

/** 23 rows across every state, so the fixture list pages (20 per page) and sorts. */
export const exampleRows: ListRow[] = buildRows();
