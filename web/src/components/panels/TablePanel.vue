<script setup lang="ts">
import { computed } from "vue";

import type { Panel } from "../../api/screen.gen";
import type { ListColumn, ListRow } from "../../lists/listModel";
import { optionsOf } from "../../screens/panelOptions";
import { resolvePointer } from "../../screens/pointer";
import { asFiniteNumber, asHealthState, asText, formatValue } from "../../screens/values";
import ListPage from "../list/ListPage.vue";

/**
 * The table panel: a list in the one list pattern (style guide §4), table
 * only or with tiles too. Each item of the data becomes a row; its fields
 * are picked with the declared pointers. Rows without a known state are
 * healthy. Choices are remembered per screen and panel.
 */
const properties = defineProps<{
  panel: Panel & { type: "table" };
  data: unknown;
  screenId: string;
}>();

const options = computed(() => optionsOf(properties.panel));

const columns = computed(() => {
  const listColumns: ListColumn[] = [];
  for (const column of options.value.columns ?? [])
    listColumns.push({ key: column.pointer, label: column.label });

  return listColumns;
});

const rows = computed(() => {
  const items: unknown[] = Array.isArray(properties.data) ? properties.data : [];
  const listRows: ListRow[] = [];
  for (const [itemIndex, item] of items.entries()) {
    const values: Record<string, string> = {};
    for (const column of options.value.columns ?? []) {
      const value = resolvePointer(item, column.pointer);
      const numericValue = asFiniteNumber(value);
      values[column.pointer] =
        (numericValue !== undefined && column.unit
          ? formatValue(numericValue, column.unit)
          : asText(value)) ?? "";
    }
    const { namePointer, reasonPointer } = options.value;
    const statePointer = options.value.statePointer;
    listRows.push({
      // Rows need a unique key: an item without an ID is keyed by its place.
      id: asText(resolvePointer(item, options.value.idPointer)) ?? `item-${String(itemIndex)}`,
      name:
        (namePointer === undefined ? undefined : asText(resolvePointer(item, namePointer))) ??
        "Unnamed",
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
  />
</template>
