<script setup lang="ts">
import { computed } from "vue";

import { formatMeterRatio, wholePercentage } from "../../screens/values";
import AppTooltip from "./AppTooltip.vue";
import { type HealthState, isProblem, StateTextClass, StateWords } from "./healthState";
import NoValue from "./NoValue.vue";

/**
 * A meter for a ratio from 0 to 1 (CPU, memory, a disk). Meters are grey
 * while healthy; past a threshold they take the status color, with the state
 * in words beside the number (style guide, Meters and charts). The hub decides
 * the state (thresholds aren't copied into the UI); pass it in `state`.
 * Without a `ratio` there is no current value: it says "—" over an empty bar.
 * `detail` says which one is meant, such as a disk's mount, cut if it's long.
 */
const properties = withDefaults(
  defineProps<{ label: string; detail?: string; ratio?: number; state?: HealthState }>(),
  { detail: undefined, ratio: undefined, state: "healthy" },
);

const hasProblem = computed(() => isProblem(properties.state));
const percent = computed(() => Math.min(100, Math.max(0, (properties.ratio ?? 0) * 100)));
const FillClass: Record<"down" | "critical" | "warning", string> = {
  down: "bg-down",
  critical: "bg-critical",
  warning: "bg-warning",
};
</script>

<template>
  <div class="flex flex-col gap-1">
    <div class="flex items-baseline gap-2 text-secondary">
      <!-- With a detail it's that which gives way; a label alone may be as long as a mount's path. -->
      <AppTooltip :text="label" only-when-cut>
        <span class="text-text-secondary" :class="detail ? 'shrink-0' : 'min-w-0 truncate'">{{
          label
        }}</span>
      </AppTooltip>
      <span v-if="detail" class="min-w-0 truncate text-text-secondary">{{ detail }}</span>
      <span v-if="hasProblem" class="font-medium" :class="StateTextClass[state]">{{
        StateWords[state]
      }}</span>
      <NoValue v-if="ratio === undefined" class="ml-auto" />
      <span
        v-else
        class="ml-auto font-medium"
        :class="hasProblem ? StateTextClass[state] : 'text-text-2'"
        >{{ formatMeterRatio(ratio) }}</span
      >
    </div>
    <!-- Without a value it's no meter to a screen reader, which would read it as empty. -->
    <div v-if="ratio === undefined" class="h-1.5 rounded-full bg-divider" data-empty-bar />
    <div
      v-else
      class="h-1.5 overflow-hidden rounded-full bg-divider"
      role="meter"
      :aria-label="detail ? `${label} ${detail}` : label"
      aria-valuemin="0"
      aria-valuemax="100"
      :aria-valuenow="wholePercentage(ratio)"
      :aria-valuetext="formatMeterRatio(ratio)"
    >
      <div
        class="h-full rounded-full"
        :class="isProblem(state) ? FillClass[state] : 'bg-text-secondary'"
        :style="{ width: `${percent}%` }"
      />
    </div>
  </div>
</template>
