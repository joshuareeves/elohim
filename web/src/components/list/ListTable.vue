<script setup lang="ts">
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
import StateLabel from "../shared/StateLabel.vue";

/**
 * The table layout of the list pattern. Headers sort (the State header
 * restores "needs attention first"); a problem row is tinted on every cell and
 * gives its reason under its state; a deliberately-off row is grey.
 */
defineProps<{
  columns: ListColumn[];
  rows: ListRow[];
  sortKey: string;
  sortDirection: SortDirection;
  textWrapped: boolean;
}>();

defineEmits<{ sort: [columnKey: string]; rowAction: [row: ListRow] }>();
</script>

<template>
  <table
    class="w-full border-collapse text-left text-body"
    :class="textWrapped ? '' : 'whitespace-nowrap'"
  >
    <thead class="bg-inset text-secondary font-medium text-text-secondary">
      <tr>
        <th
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
        <th
          scope="col"
          class="px-3 py-3 font-medium"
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
          :aria-sort="sortKey === column.key ? sortDirection : undefined"
        >
          <button
            type="button"
            class="font-medium hover:text-text"
            @click="$emit('sort', column.key)"
          >
            {{ column.label }}
          </button>
        </th>
        <th scope="col" class="px-3 py-3"><span class="sr-only">Action</span></th>
      </tr>
    </thead>
    <tbody>
      <tr
        v-for="row in rows"
        :key="row.id"
        class="border-b"
        :class="[
          // A problem row keeps its tint when hovered; the others take the hover step.
          isProblem(row.state) ? StateTintClass[row.state] : 'border-divider hover:bg-hover',
          row.state === 'off' ? 'text-text-secondary' : 'text-text-2',
        ]"
      >
        <th
          scope="row"
          class="px-3 py-3 text-left font-medium"
          :class="row.state === 'off' ? 'text-text-secondary' : 'text-text'"
        >
          {{ row.name }}
        </th>
        <td class="px-3 py-3">
          <StateLabel :state="row.state" />
          <p
            v-if="row.reason"
            class="text-secondary"
            :class="row.state === 'off' ? 'text-text-secondary' : StateTextClass[row.state]"
          >
            {{ row.reason }}
          </p>
        </td>
        <td v-for="column in columns" :key="column.key" class="px-3 py-3">
          {{ cellText(row, column.key) }}
        </td>
        <td class="px-3 py-3 text-right">
          <ActionButton v-if="row.actionLabel" @click="$emit('rowAction', row)">
            {{ row.actionLabel }}
          </ActionButton>
        </td>
      </tr>
    </tbody>
  </table>
</template>
