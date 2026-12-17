<script setup lang="ts">
import { computed } from "vue";

import { formatValue } from "../../screens/values";
import { type HealthState, isProblem, stateTextClass, stateWords } from "./healthState";

/**
 * A meter for a ratio from 0 to 1 (CPU, memory, a disk). Meters are grey
 * while healthy; past a threshold they take the status color, with the state
 * in words beside the number (style guide, Meters and charts). The hub decides
 * the state (thresholds aren't copied into the UI); pass it in `state`.
 */
const properties = withDefaults(
  defineProps<{ label: string; ratio: number; state?: HealthState }>(),
  { state: "healthy" },
);

const hasProblem = computed(() => isProblem(properties.state));
const percent = computed(() => Math.min(100, Math.max(0, properties.ratio * 100)));
const fillClass: Record<"down" | "critical" | "warning", string> = {
  down: "bg-down",
  critical: "bg-critical",
  warning: "bg-warning",
};
</script>

<template>
  <div class="flex flex-col gap-1">
    <div class="flex items-baseline gap-2 text-secondary">
      <span class="text-text-secondary">{{ label }}</span>
      <span v-if="hasProblem" class="font-medium" :class="stateTextClass[state]">{{
        stateWords[state]
      }}</span>
      <span
        class="ml-auto font-medium"
        :class="hasProblem ? stateTextClass[state] : 'text-text-2'"
        >{{ formatValue(ratio, "ratio") }}</span
      >
    </div>
    <div
      class="h-1.5 overflow-hidden rounded-full bg-divider"
      role="meter"
      :aria-label="label"
      aria-valuemin="0"
      aria-valuemax="100"
      :aria-valuenow="Math.round(percent)"
    >
      <div
        class="h-full rounded-full"
        :class="isProblem(state) ? fillClass[state] : 'bg-text-secondary'"
        :style="{ width: `${percent}%` }"
      />
    </div>
  </div>
</template>
