<script setup lang="ts">
import { computed } from "vue";

import type { Panel } from "../../api/screen.gen";
import type { MetricsSeries } from "../../screens/metrics";
import { optionsOf } from "../../screens/panelOptions";
import { resolvePointer } from "../../screens/pointer";
import {
  asFiniteNumber,
  asHealthState,
  asText,
  formatValue,
  unitOfSeries,
} from "../../screens/values";
import { isProblem, stateTextClass } from "../shared/healthState";
import StateLabel from "../shared/StateLabel.vue";

/**
 * The stat panel: one value as a metric number. Bound to metrics, it's the
 * first series' latest average, in the series' unit. A value whose state is
 * a problem takes the status color, with the state in words beside it and
 * the reason under it.
 */
const properties = defineProps<{
  panel: Panel & { type: "stat" };
  data: unknown;
  series?: MetricsSeries[];
}>();

const options = computed(() => optionsOf(properties.panel));

const shown = computed(() => {
  if (properties.series !== undefined) {
    const [first] = properties.series;
    const latest = first?.points[first.points.length - 1];
    if (first === undefined || latest === undefined) return undefined;
    return { text: formatValue(latest[1], options.value.unit ?? unitOfSeries(first.name)) };
  }
  const value = resolvePointer(properties.data, options.value.pointer ?? "");
  const numericValue = asFiniteNumber(value);
  const text =
    numericValue !== undefined && options.value.unit
      ? formatValue(numericValue, options.value.unit)
      : asText(value);
  if (text === undefined || text === "") return undefined;
  return {
    text,
    state:
      options.value.statePointer === undefined
        ? undefined
        : asHealthState(resolvePointer(properties.data, options.value.statePointer)),
    reason:
      options.value.reasonPointer === undefined
        ? undefined
        : asText(resolvePointer(properties.data, options.value.reasonPointer)),
  };
});
</script>

<template>
  <p v-if="shown === undefined" class="text-text-secondary">No value yet.</p>
  <div v-else class="flex flex-col gap-1">
    <p class="flex items-baseline gap-3">
      <span
        class="text-metric font-semibold"
        :class="shown.state && isProblem(shown.state) ? stateTextClass[shown.state] : 'text-text'"
        >{{ shown.text }}</span
      >
      <StateLabel v-if="shown.state && isProblem(shown.state)" :state="shown.state" />
    </p>
    <p
      v-if="shown.reason && shown.state && isProblem(shown.state)"
      class="text-secondary"
      :class="stateTextClass[shown.state]"
    >
      {{ shown.reason }}
    </p>
  </div>
</template>
