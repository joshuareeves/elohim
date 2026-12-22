import { AttentionRank, type HealthState, StateWords } from "../components/shared/healthState";
import type { IconName } from "../components/shared/IconGlyph.vue";
import type { Permission } from "../session/permissions";

/** One row of a list: what every layout (table, tiles) needs to show it and sort it. */
export interface ListRow {
  id: string;
  name: string;
  /** What kind of thing it is, where that differs by row: its icon, and the kind in words for a screen reader. */
  kind?: { icon: IconName; name?: string };
  /** The page the name links to. The name is then the row's one link, and a tile is clickable as a whole. */
  link?: string;
  state: HealthState;
  /**
   * States the row counts and is found under beside `state`, such as those of
   * lesser problems it has too. Nothing else goes by them: look, word and order
   * are `state`'s. One may be there twice, or be `state` itself.
   */
  furtherStates?: HealthState[];
  /** The state in the row's own words ("Waiting for agent") in place of the usual one. */
  stateWord?: string;
  /** The one-line reason a problem row gives, or why and since when a deliberately-off one is off. */
  reason?: string;
  /** Cell text by column key. */
  values: Record<string, string>;
  /** What sorting by a column compares, in place of the cells' text. A column without a value here sorts last, in both directions. */
  sortValues?: Record<string, string | number | undefined>;
  /** What the search looks at; the name, the reason and every cell when absent. */
  searchText?: string;
  /** What the list's own filters compare (`ListFilter`), by the filter's key. */
  filterValues?: Record<string, string>;
  /** The row action, named for what it does in this row's state. */
  actionLabel?: string;
}

/** Creating what a list is of: the page that does it, and the permission it needs. */
export interface CreateAction {
  label: string;
  to: string;
  permission: Permission;
}

/** A data column of a list; the name and state columns are always there and are not listed. */
export interface ListColumn {
  key: string;
  label: string;
  /** Left off the tiles and their View menu: a detail for who compares rows. Tiles can be sorted by it all the same. */
  tableOnly?: boolean;
}

/** A filter chip of a list ("+ Status"): what can be chosen of it. */
export interface ListFilter {
  key: string;
  label: string;
  options: { value: string; label: string }[];
}

/** What is chosen of each filter, by its key. A filter without a choice lets every row through. */
export type ChosenFilters = Record<string, string[]>;

/** The key of the one filter every list has, which compares `state` and `furtherStates`. */
export const StatusFilterKey = "status";

/** How a list shows its rows; a list can be table-only. */
export type ListLayout = "table" | "tiles";
/** Direction of a column sort; "needs attention first" has no direction. */
export type SortDirection = "ascending" | "descending";
/** The sort key for "Needs attention first"; every other sort key is a column key. */
export const AttentionSortKey = "attention";
/** The column key of the row name, the one column every list has. */
export const NameColumnKey = "name";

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
export const PageSizes = [10, 20, 50];

/**
 * What a list starts with, unless it has a default layout of its own. Treat it
 * as read-only: `loadPreferences` returns fresh copies, and mutating this
 * object (or its sets) would change the defaults of every list.
 */
export const defaultPreferences: ListPreferences = {
  layout: "table",
  sortKey: AttentionSortKey,
  sortDirection: "ascending",
  pageSize: 20,
  hiddenColumns: new Set(),
  hiddenTileFields: new Set(),
  textWrapped: false,
};

/** The states in the order the summary strip and the Status filter list them. */
export const HealthStates: HealthState[] = [
  "down",
  "critical",
  "warning",
  "informational",
  "healthy",
  "off",
];

/** The filter every list has, offering the states its rows can be in. */
export function statusFilterOf(states: HealthState[]): ListFilter {
  const options: ListFilter["options"] = [];
  for (const state of states) options.push({ value: state, label: StateWords[state] });
  return { key: StatusFilterKey, label: "Status", options };
}

/** Every state that a row counts and is found under, each once. */
function statesOf(row: ListRow): Set<HealthState> {
  const states = new Set([row.state]);
  for (const state of row.furtherStates ?? []) states.add(state);
  return states;
}

/**
 * Rows per state, for the summary strip; every state is present, possibly as
 * 0. A row with further states counts under each of them.
 */
export function countByState(rows: ListRow[]): Record<HealthState, number> {
  const counts: Record<HealthState, number> = {
    down: 0,
    critical: 0,
    warning: 0,
    informational: 0,
    healthy: 0,
    off: 0,
  };
  for (const row of rows) for (const state of statesOf(row)) counts[state] += 1;

  return counts;
}

/** Rows matching the search text (case-insensitive) and, of every filter with a choice, one of the values chosen. */
export function filterRows<TRow extends ListRow>(
  rows: TRow[],
  search: string,
  chosen: ChosenFilters,
): TRow[] {
  const needle = search.trim().toLowerCase();
  const chosenByKey = new Map<string, Set<string>>();
  for (const [key, values] of Object.entries(chosen))
    if (values.length > 0) chosenByKey.set(key, new Set(values));

  const matching: TRow[] = [];
  for (const row of rows) {
    if (!passesFilters(row, chosenByKey)) continue;
    if (needle !== "" && !rowText(row).includes(needle)) continue;
    matching.push(row);
  }
  return matching;
}

function passesFilters(row: ListRow, chosenByKey: Map<string, Set<string>>): boolean {
  for (const [key, chosenValues] of chosenByKey) {
    if (key === StatusFilterKey) {
      if (!hasChosenState(row, chosenValues)) return false;
      continue;
    }
    const value = row.filterValues?.[key];
    if (value === undefined || !chosenValues.has(value)) return false;
  }
  return true;
}

function hasChosenState(row: ListRow, chosenStates: Set<string>): boolean {
  if (chosenStates.has(row.state)) return true;
  for (const state of row.furtherStates ?? []) if (chosenStates.has(state)) return true;

  return false;
}

/** The text a row shows under a column; the name is the one column every list has. */
export function cellText(row: ListRow, columnKey: string): string {
  return columnKey === NameColumnKey ? row.name : (row.values[columnKey] ?? "");
}

function rowText(row: ListRow): string {
  if (row.searchText !== undefined) return row.searchText.toLowerCase();
  const parts = [row.name, row.reason ?? ""];
  for (const value of Object.values(row.values)) parts.push(value);
  return parts.join("\n").toLowerCase();
}

const collator = new Intl.Collator(undefined, { numeric: true, sensitivity: "base" });

function sortValue(row: ListRow, columnKey: string): string | number | undefined {
  if (columnKey === NameColumnKey || row.sortValues === undefined) return cellText(row, columnKey);
  return row.sortValues[columnKey];
}

function compareColumn(first: ListRow, second: ListRow, columnKey: string, sign: number): number {
  const firstValue = sortValue(first, columnKey);
  const secondValue = sortValue(second, columnKey);
  // No value is neither the lowest nor the highest one.
  if (firstValue === undefined || secondValue === undefined)
    return Number(firstValue === undefined) - Number(secondValue === undefined);
  if (typeof firstValue === "number" && typeof secondValue === "number")
    return sign * (firstValue - secondValue);
  return sign * collator.compare(String(firstValue), String(secondValue));
}

/**
 * Orders rows. "Needs attention first" puts the worst state first and
 * deliberately-off rows last, then by name; sorting by a column is a plain ordering by that column's value (its
 * text, unless the rows say otherwise), in the chosen direction.
 */
export function sortRows<TRow extends ListRow>(
  rows: TRow[],
  sortKey: string,
  direction: SortDirection,
): TRow[] {
  const sorted = [...rows];
  if (sortKey === AttentionSortKey) {
    sorted.sort(
      (first, second) =>
        AttentionRank[first.state] - AttentionRank[second.state] ||
        collator.compare(first.name, second.name),
    );
    return sorted;
  }
  const sign = direction === "ascending" ? 1 : -1;
  sorted.sort(
    (first, second) =>
      compareColumn(first, second, sortKey, sign) || collator.compare(first.name, second.name),
  );
  return sorted;
}

/**
 * The rows on one page, with the "1–20 of 23" numbers. `page` (1-based) is
 * clamped into range, so rows that shrink under the user (filtering, a
 * refetch) never leave an empty page; the page actually shown is returned.
 */
export function pageOf<TRow extends ListRow>(rows: TRow[], page: number, pageSize: number) {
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
 * `defaultLayout` is the layout until the user chooses one.
 */
export function loadPreferences(
  listId: string,
  columnKeys: string[],
  defaultLayout: ListLayout = defaultPreferences.layout,
): ListPreferences {
  const preferences: ListPreferences = {
    ...defaultPreferences,
    layout: defaultLayout,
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
  const sortable = new Set([NameColumnKey, ...columnKeys]);

  if (record.layout === "table" || record.layout === "tiles") preferences.layout = record.layout;
  if (
    record.sortKey === AttentionSortKey ||
    (typeof record.sortKey === "string" && sortable.has(record.sortKey))
  )
    preferences.sortKey = record.sortKey;

  if (record.sortDirection === "ascending" || record.sortDirection === "descending")
    preferences.sortDirection = record.sortDirection;

  if (typeof record.pageSize === "number" && PageSizes.includes(record.pageSize))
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
