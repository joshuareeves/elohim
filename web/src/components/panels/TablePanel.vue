<script setup lang="ts">
import { computed } from "vue";

import type { Panel, Unit } from "../../api/screen.gen";
import type { ListColumn, ListRow } from "../../lists/listModel";
import { optionsOf } from "../../screens/panelOptions";
import { resolvePointer } from "../../screens/pointer";
import {
  asFiniteNumber,
  asHealthState,
  asMoment,
  asText,
  formatMomentToSecond,
  formatValue,
} from "../../screens/values";
import ListPage from "../list/ListPage.vue";

/**
 * The table panel: a list in the one list pattern (style guide §4), table
 * only or with tiles too. Each item of the data becomes a row; its fields
 * are picked with the declared pointers. Rows without a known state are
 * healthy. Choices are remembered per screen and panel. With a `timePointer`
 * it's the records layout (docs/specs/m1/settings-screens.md): each row's time
 * to the second heads it, in the data's order, without states. A row or
 * column whose key another one has already gets one of its own, since the
 * data, and a module's declaration, can repeat them.
 */
const properties = defineProps<{
  panel: Panel & { type: "table" };
  data: unknown;
  screenId: string;
}>();

const options = computed(() => optionsOf(properties.panel));

/**
 * Gives out keys that are unique within one list, each the one asked for unless
 * that's taken: then it gets a count after it.
 */
function uniqueKeys(): (wanted: string) => string {
  const given = new Set<string>();
  const counts = new Map<string, number>();
  return (wanted) => {
    let key = wanted;
    let count = counts.get(wanted) ?? 0;
    while (given.has(key)) {
      count += 1;
      key = `${wanted}#${String(count)}`;
    }
    counts.set(wanted, count);
    given.add(key);
    return key;
  };
}

/** The declared columns, each with the key of its values. */
const keyedColumns = computed(() => {
  const keyOf = uniqueKeys();
  const keyed: { key: string; pointer: string; label: string; unit?: Unit }[] = [];
  for (const { pointer, label, unit } of options.value.columns ?? [])
    keyed.push({ key: keyOf(pointer), pointer, label, unit });

  return keyed;
});

const columns = computed(() => {
  const listColumns: ListColumn[] = [];
  for (const { key, label } of keyedColumns.value) listColumns.push({ key, label });

  return listColumns;
});

function timeText(item: unknown, timePointer: string): string {
  const time = asMoment(resolvePointer(item, timePointer));
  return time === undefined ? "Unknown time" : formatMomentToSecond(time);
}

const rows = computed(() => {
  const items: unknown[] = Array.isArray(properties.data) ? properties.data : [];
  const listRows: ListRow[] = [];
  const rowKeyOf = uniqueKeys();
  for (const [itemIndex, item] of items.entries()) {
    const values: Record<string, string> = {};
    for (const column of keyedColumns.value) {
      const value = resolvePointer(item, column.pointer);
      const numericValue = asFiniteNumber(value);
      values[column.key] =
        (numericValue !== undefined && column.unit
          ? formatValue(numericValue, column.unit)
          : asText(value)) ?? "";
    }
    const { namePointer, reasonPointer, timePointer } = options.value;
    const statePointer = options.value.statePointer;
    const name =
      timePointer === undefined
        ? ((namePointer === undefined ? undefined : asText(resolvePointer(item, namePointer))) ??
          "Unnamed")
        : timeText(item, timePointer);
    listRows.push({
      // Rows need a unique key: an item without an ID is keyed by its place.
      id: rowKeyOf(
        asText(resolvePointer(item, options.value.idPointer)) ?? `item-${String(itemIndex)}`,
      ),
      name,
      state:
        (statePointer === undefined
          ? undefined
          : asHealthState(resolvePointer(item, statePointer))) ?? "healthy",
      reason: reasonPointer === undefined ? undefined : asText(resolvePointer(item, reasonPointer)),
      values,
    });
  }
  return listRows;
});
</script>

<template>
  <ListPage
    :list-id="`${screenId}.${panel.id}`"
    :item-name="options.itemName"
    :columns="columns"
    :rows="rows"
    :empty-message="options.emptyMessage ?? `No ${options.itemName} yet.`"
    :tiles-allowed="options.tilesAllowed ?? false"
    :is-records="options.timePointer !== undefined"
  />
</template>
