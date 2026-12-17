<script setup lang="ts">
import { HealthStates, type ListRow, countByState } from "../../lists/listModel";
import { computed } from "vue";
import { type HealthState, StateTextClass, StateWords } from "../shared/healthState";

/**
 * Counts by state, the strip at the top of every list. Deliberately-off
 * items are counted separately, so a forgotten one stays visible without alerting.
 */
const properties = defineProps<{ rows: ListRow[] }>();

const counts = computed(() => countByState(properties.rows));

// Only problem counts take their status color; healthy and off stay quiet.
function highlighted(state: HealthState): boolean {
  return counts.value[state] > 0 && state !== "healthy" && state !== "off";
}
</script>

<template>
  <ul aria-label="Summary" class="flex flex-wrap gap-x-6 gap-y-2 text-body">
    <li v-for="state in HealthStates" :key="state" class="flex items-baseline gap-2">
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
