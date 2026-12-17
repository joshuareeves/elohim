import { attentionRank, type HealthState } from "../components/shared/healthState";

/** One row of a list: what every layout (table, tiles) needs to show it and sort it. */
export interface ListRow {
  id: string;
  name: string;
  state: HealthState;
  /** The one-line reason a problem row gives, or why and since when a deliberately-off one is off. */
  reason?: string;
  /** Cell text by column key. */
  values: Record<string, string>;
  /** The row action, named for what it does in this row's state. */
  actionLabel?: string;
}

/** A data column of a list; the name and state columns are always there and are not listed. */
export interface ListColumn {
  key: string;
  label: string;
}

/** How a list shows its rows; a list can be table-only. */
export type ListLayout = "table" | "tiles";
/** Direction of a column sort; "needs attention first" has no direction. */
export type SortDirection = "ascending" | "descending";
/** The sort key for "Needs attention first"; every other sort key is a column key. */
export const attentionSortKey = "attention";
/** The column key of the row name, the one column every list has. */
export const nameColumnKey = "name";

/** What a user chose for one list; remembered per list (see `loadPreferences`). */
export interface ListPreferences {
  layout: ListLayout;
  sortKey: string;
  sortDirection: SortDirection;
  pageSize: number;
  /** Column keys not shown in the table (the View menu's Columns). */
  hiddenColumns: Set<string>;
  /** Column keys not shown on tiles (the View menu's Show on tiles). */
  hiddenTileFields: Set<string>;
  /** Whether table cells wrap long text instead of truncating it. */
  textWrapped: boolean;
}

/** The rows-per-page choices in the View menu. */
export const pageSizes = [10, 20, 50];

/**
 * What a list starts with. Treat it as read-only: `loadPreferences` returns
 * fresh copies, and mutating this object (or its sets) would change the
 * defaults of every list.
 */
export const defaultPreferences: ListPreferences = {
  layout: "table",
  sortKey: attentionSortKey,
  sortDirection: "ascending",
  pageSize: 20,
  hiddenColumns: new Set(),
  hiddenTileFields: new Set(),
  textWrapped: false,
};

/** The states in the order the summary strip and the Status filter list them. */
export const healthStates: HealthState[] = ["down", "critical", "warning", "healthy", "off"];

/** Rows per state, for the summary strip; every state is present, possibly as 0. */
export function countByState(rows: ListRow[]): Record<HealthState, number> {
  const counts: Record<HealthState, number> = {
    down: 0,
    critical: 0,
    warning: 0,
    healthy: 0,
    off: 0,
  };
  for (const row of rows) counts[row.state] += 1;
  return counts;
}

/** Rows matching the search text (name, reason and every cell, case-insensitive) and, when any are given, one of the states. */
export function filterRows(rows: ListRow[], search: string, states: Set<HealthState>): ListRow[] {
  const needle = search.trim().toLowerCase();
  const matching: ListRow[] = [];
  for (const row of rows) {
    if (states.size > 0 && !states.has(row.state)) continue;
    if (needle !== "" && !rowText(row).includes(needle)) continue;
    matching.push(row);
  }
  return matching;
}

/** The text a row shows under a column; the name is the one column every list has. */
export function cellText(row: ListRow, columnKey: string): string {
  return columnKey === nameColumnKey ? row.name : (row.values[columnKey] ?? "");
}

function rowText(row: ListRow): string {
  const parts = [row.name, row.reason ?? ""];
  for (const value of Object.values(row.values)) parts.push(value);
  return parts.join("\n").toLowerCase();
}

const collator = new Intl.Collator(undefined, { numeric: true, sensitivity: "base" });

/**
 * Orders rows. "Needs attention first" puts the worst state first and
 * deliberately-off rows last, then by name; sorting by a column is a plain
 * ordering by that column's text, in the chosen direction.
 */
export function sortRows(rows: ListRow[], sortKey: string, direction: SortDirection): ListRow[] {
  const sorted = [...rows];
  if (sortKey === attentionSortKey) {
    sorted.sort(
      (first, second) =>
        attentionRank[first.state] - attentionRank[second.state] ||
        collator.compare(first.name, second.name),
    );
    return sorted;
  }
  const sign = direction === "ascending" ? 1 : -1;
  sorted.sort(
    (first, second) =>
      sign * collator.compare(cellText(first, sortKey), cellText(second, sortKey)) ||
      collator.compare(first.name, second.name),
  );
  return sorted;
}

/**
 * The rows on one page, with the "1–20 of 23" numbers. `page` (1-based) is
 * clamped into range, so rows that shrink under the user (filtering, a
 * refetch) never leave an empty page; the page actually shown is returned.
 */
export function pageOf(rows: ListRow[], page: number, pageSize: number) {
  const pageCount = Math.max(1, Math.ceil(rows.length / pageSize));
  const shownPage = Math.min(Math.max(page, 1), pageCount);
  const first = (shownPage - 1) * pageSize;
  return {
    page: shownPage,
    rows: rows.slice(first, first + pageSize),
    firstShown: rows.length === 0 ? 0 : first + 1,
    lastShown: Math.min(first + pageSize, rows.length),
    total: rows.length,
    pageCount,
  };
}

function storageKey(listId: string): string {
  return `elohim.list.${listId}`;
}

function onlyStrings(value: unknown): string[] {
  const strings: string[] = [];
  if (!Array.isArray(value)) return strings;
  for (const item of value as unknown[]) if (typeof item === "string") strings.push(item);

  return strings;
}

/**
 * Reads a list's remembered choices from this browser (M1 has no per-user
 * storage yet). Stored text is untrusted: anything malformed or out of range
 * falls back to the default for that field, and unknown column keys are dropped.
 */
export function loadPreferences(listId: string, columnKeys: string[]): ListPreferences {
  const preferences: ListPreferences = {
    ...defaultPreferences,
    hiddenColumns: new Set(),
    hiddenTileFields: new Set(),
  };
  let stored: unknown;
  try {
    stored = JSON.parse(localStorage.getItem(storageKey(listId)) ?? "null");
  } catch {
    // Corrupt JSON in storage: use the defaults rather than failing the page.
    return preferences;
  }
  if (typeof stored !== "object" || stored === null) return preferences;
  const record = stored as Record<string, unknown>;
  const known = new Set(columnKeys);
  const sortable = new Set([nameColumnKey, ...columnKeys]);

  if (record.layout === "table" || record.layout === "tiles") preferences.layout = record.layout;
  if (
    record.sortKey === attentionSortKey ||
    (typeof record.sortKey === "string" && sortable.has(record.sortKey))
  )
    preferences.sortKey = record.sortKey;

  if (record.sortDirection === "ascending" || record.sortDirection === "descending")
    preferences.sortDirection = record.sortDirection;

  if (typeof record.pageSize === "number" && pageSizes.includes(record.pageSize))
    preferences.pageSize = record.pageSize;

  for (const key of onlyStrings(record.hiddenColumns))
    if (known.has(key)) preferences.hiddenColumns.add(key);

  for (const key of onlyStrings(record.hiddenTileFields))
    if (known.has(key)) preferences.hiddenTileFields.add(key);

  if (typeof record.textWrapped === "boolean") preferences.textWrapped = record.textWrapped;
  return preferences;
}

/** Remembers a list's choices in this browser. Storage can be full or blocked; the choices then last for the page only. */
export function savePreferences(listId: string, preferences: ListPreferences): void {
  try {
    localStorage.setItem(
      storageKey(listId),
      JSON.stringify({
        ...preferences,
        hiddenColumns: [...preferences.hiddenColumns],
        hiddenTileFields: [...preferences.hiddenTileFields],
      }),
    );
  } catch {
    // Remembering is a convenience: losing it must not break the list.
  }
}
