<script setup lang="ts" generic="TRow extends ListRow">
import { useId } from "vue";

import {
  AttentionSortKey,
  cellText,
  type ListColumn,
  type ListRow,
  type SortDirection,
  NameColumnKey,
} from "../../lists/listModel";
import { isProblem, StateTextClass, StateTintClass } from "../shared/healthState";
import ActionButton from "../shared/ActionButton.vue";
import IconGlyph from "../shared/IconGlyph.vue";
import StateLabel from "../shared/StateLabel.vue";
import { useFocusThroughMoves } from "./focusThroughMoves";
import ListRowName from "./ListRowName.vue";

/**
 * The table layout of the list pattern. Headers sort (the State header
 * restores "needs attention first"); a problem row is tinted on every cell; a
 * deliberately-off row is grey. A row with a reason takes two lines: the name
 * spans both, the values are on the first, and the reason has the second to
 * itself, so it needs no wide column. The `cell` slot shows a column's value
 * in place of its text. The element around the table has to scroll it and be
 * a size container (`@container`): a reason wraps within what that shows.
 * A table of records (`isRecords`) has the time where the name is, no State
 * column, and headers that don't sort.
 */
defineProps<{
  columns: ListColumn[];
  rows: TRow[];
  sortKey: string;
  sortDirection: SortDirection;
  textWrapped: boolean;
  /** Whether rows of the list have an action: without, there is no column for it. */
  hasActions: boolean;
  /** Whether rows have a state, which things without health don't: without, there is no column for it. */
  hasState: boolean;
  isRecords?: boolean;
}>();

defineEmits<{ sort: [columnKey: string]; rowAction: [row: TRow] }>();

defineSlots<{
  cell?: (properties: { row: TRow; column: ListColumn; textWrapped: boolean }) => unknown;
}>();

const tableId = useId();
const stateHeaderId = useId();

// By its place: a row's own ID can have characters that an element's can't.
function nameHeaderId(rowIndex: number): string {
  return `${tableId}-row-${String(rowIndex)}`;
}

useFocusThroughMoves();
</script>

<template>
  <!-- Without scroll anchoring: the browser would scroll the page along with a row that moves. -->
  <table
    class="w-full [overflow-anchor:none] border-collapse text-left text-body"
    :class="textWrapped ? '' : 'whitespace-nowrap'"
  >
    <thead class="bg-inset text-secondary font-medium text-text-secondary">
      <tr>
        <th v-if="isRecords" scope="col" class="px-3 py-3 font-medium">Time</th>
        <th
          v-else
          scope="col"
          class="px-3 py-3 font-medium"
          :aria-sort="sortKey === NameColumnKey ? sortDirection : undefined"
        >
          <button
            type="button"
            class="font-medium hover:text-text"
            @click="$emit('sort', NameColumnKey)"
          >
            Name
          </button>
        </th>
        <!-- Only as wide as its words, unless a reason has no other column to run across. -->
        <th
          v-if="hasState"
          :id="stateHeaderId"
          scope="col"
          class="px-3 py-3 font-medium"
          :class="columns.length > 0 ? 'w-px' : ''"
          :aria-sort="sortKey === AttentionSortKey ? 'ascending' : undefined"
        >
          <button
            type="button"
            class="font-medium hover:text-text"
            @click="$emit('sort', AttentionSortKey)"
          >
            State
          </button>
        </th>
        <th
          v-for="column in columns"
          :key="column.key"
          scope="col"
          class="px-3 py-3 font-medium"
          :aria-sort="!isRecords && sortKey === column.key ? sortDirection : undefined"
        >
          <template v-if="isRecords">{{ column.label }}</template>
          <button
            v-else
            type="button"
            class="font-medium hover:text-text"
            @click="$emit('sort', column.key)"
          >
            {{ column.label }}
          </button>
        </th>
        <th v-if="hasActions" scope="col" class="px-3 py-3"><span class="sr-only">Action</span></th>
      </tr>
    </thead>
    <!-- A body for each row, so that its tint, border and hover take in both its lines. -->
    <tbody
      v-for="(row, rowIndex) in rows"
      :key="row.id"
      class="border-b"
      :class="[
        // A problem row keeps its tint when hovered; the others take the hover step.
        isProblem(row.state) ? StateTintClass[row.state] : 'border-divider hover:bg-hover',
        row.state === 'off' ? 'text-text-secondary' : 'text-text-2',
      ]"
    >
      <tr>
        <th
          :id="nameHeaderId(rowIndex)"
          scope="row"
          :rowspan="row.reason ? 2 : undefined"
          class="px-3 py-3 text-left font-medium"
          :class="row.state === 'off' ? 'text-text-secondary' : 'text-text'"
        >
          <div v-if="row.kind" class="flex items-center gap-2">
            <IconGlyph :name="row.kind.icon" class="text-text-secondary" />
            <span v-if="row.kind.name" class="sr-only">{{ row.kind.name }}</span>
            <div class="min-w-0 max-w-cell"><ListRowName :row="row" /></div>
          </div>
          <ListRowName v-else :row="row" />
        </th>
        <td
          v-if="hasState"
          class="whitespace-nowrap px-3 pt-3"
          :class="row.reason ? 'pb-1' : 'pb-3'"
        >
          <StateLabel :state="row.state" :word="row.stateWord" />
        </td>
        <td
          v-for="column in columns"
          :key="column.key"
          class="px-3 pt-3"
          :class="row.reason ? 'pb-1' : 'pb-3'"
        >
          <slot name="cell" :row="row" :column="column" :text-wrapped="textWrapped">{{
            cellText(row, column.key)
          }}</slot>
        </td>
        <td v-if="hasActions" class="px-3 pt-3 text-right" :class="row.reason ? 'pb-1' : 'pb-3'">
          <ActionButton v-if="row.actionLabel" @click="$emit('rowAction', row)">
            {{ row.actionLabel }}
          </ActionButton>
        </td>
      </tr>
      <tr v-if="row.reason">
        <!-- Named by its headers: it would have those of every column it spans. -->
        <td
          :colspan="columns.length + (hasState ? 1 : 0) + (hasActions ? 1 : 0)"
          :headers="
            hasState ? `${nameHeaderId(rowIndex)} ${stateHeaderId}` : nameHeaderId(rowIndex)
          "
          class="px-3 pb-3"
        >
          <!-- Stays in view while the table scrolls sideways, and wraps where what is beside
               the widest name (a cell, its icon and the cells' padding) ends. -->
          <p
            class="sticky left-3 w-fit max-w-[max(var(--spacing-cell),calc(100cqw-var(--spacing-cell)-72px))] whitespace-normal text-secondary wrap-anywhere"
            :class="row.state === 'off' ? 'text-text-secondary' : StateTextClass[row.state]"
          >
            {{ row.reason }}
          </p>
        </td>
      </tr>
    </tbody>
  </table>
</template>
