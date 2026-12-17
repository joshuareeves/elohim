<script setup lang="ts">
import { cellText, type ListColumn, type ListRow } from "../../lists/listModel";
import { stateTextClass, stateTintClass } from "../shared/healthState";
import IconGlyph, { type IconName } from "../shared/IconGlyph.vue";
import ActionButton from "../shared/ActionButton.vue";
import StateLabel from "../shared/StateLabel.vue";

/**
 * The tile layout of the list pattern: the row's name as the title and the
 * visible fields as label/value pairs. Problem tiles are tinted, icon included.
 */
defineProps<{ columns: ListColumn[]; rows: ListRow[]; icon: IconName }>();

defineEmits<{ rowAction: [row: ListRow] }>();
</script>

<template>
  <ul class="grid grid-cols-[repeat(auto-fill,minmax(240px,1fr))] gap-3">
    <li
      v-for="row in rows"
      :key="row.id"
      class="flex flex-col gap-3 rounded-card border p-3"
      :class="[
        stateTintClass[row.state],
        row.state === 'off' ? 'text-text-secondary' : 'text-text-2',
      ]"
    >
      <div class="flex items-center gap-2">
        <span
          class="flex size-control items-center justify-center rounded-card"
          :class="[
            stateTintClass[row.state],
            row.state === 'healthy' ? 'text-text-secondary' : stateTextClass[row.state],
          ]"
        >
          <IconGlyph :name="icon" class="size-4" />
        </span>
        <h2
          class="min-w-0 flex-1 truncate text-heading font-semibold"
          :class="row.state === 'off' ? 'text-text-secondary' : 'text-text'"
        >
          {{ row.name }}
        </h2>
        <StateLabel :state="row.state" />
      </div>
      <p
        v-if="row.reason"
        class="text-secondary"
        :class="row.state === 'off' ? 'text-text-secondary' : stateTextClass[row.state]"
      >
        {{ row.reason }}
      </p>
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
    </li>
  </ul>
</template>
