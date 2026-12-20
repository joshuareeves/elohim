<script setup lang="ts" generic="TRow extends ListRow">
import { cellText, type ListColumn, type ListRow } from "../../lists/listModel";
import { isProblem, StateTextClass, StateTintClass } from "../shared/healthState";
import IconGlyph, { type IconName } from "../shared/IconGlyph.vue";
import ActionButton from "../shared/ActionButton.vue";
import StateLabel from "../shared/StateLabel.vue";
import { useFocusThroughMoves } from "./focusThroughMoves";
import ListRowName from "./ListRowName.vue";

/**
 * The tile layout of the list pattern: the row's name as the title and the
 * visible fields as label/value pairs. Problem tiles are tinted, icon included.
 *
 * For things with vital signs (style guide §4) `tileParts` gives the tile a
 * body of its own in place of the pairs and the row action: the `tile` slot
 * renders each of its parts by name. A part stands on one line with the same
 * one of the tiles beside it, whatever the others' reasons and wrapped lines
 * take, also where a row has nothing to show in it.
 */
defineProps<{ columns: ListColumn[]; rows: TRow[]; icon: IconName; tileParts?: string[] }>();

defineEmits<{ rowAction: [row: TRow] }>();

defineSlots<{
  tile?: (properties: { row: TRow; columns: ListColumn[]; part: string }) => unknown;
}>();

useFocusThroughMoves();
</script>

<template>
  <!-- Without scroll anchoring: the browser would scroll the page along with a row that moves. -->
  <ul
    class="grid gap-3 [overflow-anchor:none]"
    :class="
      tileParts
        ? 'grid-cols-[repeat(auto-fill,minmax(min(280px,100%),1fr))]'
        : 'grid-cols-[repeat(auto-fill,minmax(240px,1fr))]'
    "
  >
    <li
      v-for="row in rows"
      :key="row.id"
      class="relative gap-3 rounded-card border p-3"
      :class="[
        tileParts ? 'grid grid-rows-subgrid' : 'flex flex-col',
        StateTintClass[row.state],
        row.link !== undefined && !isProblem(row.state) ? 'hover:border-border-strong' : '',
        row.state === 'off' ? 'text-text-secondary' : 'text-text-2',
      ]"
      :style="tileParts ? { gridRow: `span ${String(tileParts.length + 1)}` } : {}"
    >
      <div class="flex min-w-0 flex-col gap-3">
        <div class="flex items-center gap-2">
          <span
            class="flex size-control shrink-0 items-center justify-center rounded-card"
            :class="[
              StateTintClass[row.state],
              row.state === 'healthy' ? 'text-text-secondary' : StateTextClass[row.state],
            ]"
          >
            <IconGlyph :name="row.kind?.icon ?? icon" class="size-4" />
          </span>
          <span v-if="row.kind?.name" class="sr-only">{{ row.kind.name }}</span>
          <h2
            class="min-w-0 flex-1 truncate text-heading font-semibold"
            :class="row.state === 'off' ? 'text-text-secondary' : 'text-text'"
          >
            <ListRowName :row="row" covers-tile />
          </h2>
          <StateLabel :state="row.state" :word="row.stateWord" />
        </div>
        <p
          v-if="row.reason"
          class="text-secondary"
          :class="row.state === 'off' ? 'text-text-secondary' : StateTextClass[row.state]"
        >
          {{ row.reason }}
        </p>
      </div>
      <template v-if="tileParts">
        <div v-for="part in tileParts" :key="part" class="min-w-0">
          <slot name="tile" :row="row" :columns="columns" :part="part" />
        </div>
      </template>
      <template v-else>
        <dl
          v-if="columns.length > 0"
          class="grid grid-cols-[auto_1fr] gap-x-3 gap-y-1 text-secondary"
        >
          <template v-for="column in columns" :key="column.key">
            <dt class="text-text-secondary">{{ column.label }}</dt>
            <dd class="text-right">{{ cellText(row, column.key) }}</dd>
          </template>
        </dl>
        <ActionButton v-if="row.actionLabel" class="self-start" @click="$emit('rowAction', row)">
          {{ row.actionLabel }}
        </ActionButton>
      </template>
    </li>
  </ul>
</template>
