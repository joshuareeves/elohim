<script setup lang="ts">
import { type ListRow, countByState } from "../../lists/listModel";
import { computed } from "vue";
import { type HealthState, isProblem, StateTextClass, StateWords } from "../shared/healthState";

/**
 * Counts by state, the strip at the top of every list, of the states its rows
 * can be in. A row with problems of two states counts in both. Deliberately-off items are counted separately, so a forgotten one
 * stays visible without alerting; so are informational ones.
 */
const properties = defineProps<{ rows: ListRow[]; states: HealthState[] }>();

const counts = computed(() => countByState(properties.rows));

// Only problem counts take their status color; the others stay quiet.
function highlighted(state: HealthState): boolean {
  return counts.value[state] > 0 && isProblem(state);
}
</script>

<template>
  <ul aria-label="Summary" class="flex flex-wrap gap-x-6 gap-y-2 text-body">
    <li v-for="state in states" :key="state" class="flex items-baseline gap-2">
      <span
        class="text-title font-semibold"
        :class="highlighted(state) ? StateTextClass[state] : 'text-text'"
      >
        {{ counts[state] }}
      </span>
      <span class="text-text-secondary">{{ StateWords[state] }}</span>
    </li>
  </ul>
</template>
