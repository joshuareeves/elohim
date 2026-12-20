import type { Panel } from "../../api/screen.gen";

const GridColumns = 12;

/**
 * The IDs of all panels in the same row of the 12-column grid as any of
 * `soughtIds`, those included. The panels are in their order, without any that
 * isn't shown; a panel that doesn't fit beside the one before it begins a row.
 */
export function panelsInRowsOf(
  panels: Pick<Panel, "id" | "layout">[],
  soughtIds: Set<string>,
): Set<string> {
  const found = new Set<string>();
  let row: string[] = [];
  let isSought = false;
  let columnsTaken = 0;
  for (const { id, layout } of panels) {
    if (columnsTaken + layout.span > GridColumns) {
      row = [];
      isSought = false;
      columnsTaken = 0;
    }
    row.push(id);
    columnsTaken += layout.span;
    if (soughtIds.has(id)) isSought = true;
    if (isSought) for (const rowId of row) found.add(rowId);
  }
  return found;
}
