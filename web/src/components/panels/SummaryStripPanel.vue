<script setup lang="ts">
import { computed } from "vue";

import type { Panel, Unit } from "../../api/screen.gen";
import { optionsOf } from "../../screens/panelOptions";
import { resolvePointer } from "../../screens/pointer";
import {
  asFiniteNumber,
  asHealthState,
  asText,
  formatMeterRatio,
  formatMeterTemperature,
  formatValue,
} from "../../screens/values";
import AppTooltip from "../shared/AppTooltip.vue";
import { type HealthState, isProblem, StateTextClass } from "../shared/healthState";
import NoValue from "../shared/NoValue.vue";
import BannerRegion from "../shared/BannerRegion.vue";
import PageBanner from "../shared/PageBanner.vue";
import StateLabel from "../shared/StateLabel.vue";

/**
 * The summary strip panel: key figures in a row, such as counts by state
 * (style guide §4) or a host's current values. A figure counting a problem
 * state takes that state's color while it's above zero, and one whose own
 * state is a problem takes that color, with the state in words beside it;
 * everything else stays quiet. One that the data doesn't have is a dash, so
 * that it isn't taken for a zero, or for a figure that all is well with. The
 * declared warning says when the data itself couldn't be read.
 */
const properties = defineProps<{ panel: Panel & { type: "summaryStrip" }; data: unknown }>();

const options = computed(() => optionsOf(properties.panel));

function valueAt(pointer: string | undefined): unknown {
  return pointer === undefined ? undefined : resolvePointer(properties.data, pointer);
}

/** A figure as the hub's reasons have it: percentages and temperatures in whole numbers, rounded down. */
function formatCurrentValue(value: number, unit: Unit): string {
  if (unit === "ratio") return formatMeterRatio(value);
  if (unit === "celsius") return formatMeterTemperature(value);
  return formatValue(value, unit);
}

const figures = computed(() => {
  const shown = [];
  for (const item of options.value.items) {
    const value = valueAt(item.pointer);
    const numericValue = asFiniteNumber(value);
    const text =
      numericValue !== undefined && item.unit
        ? formatCurrentValue(numericValue, item.unit)
        : asText(value);
    const isCounted = item.state !== undefined && numericValue !== undefined && numericValue > 0;
    const state: HealthState | undefined = isCounted
      ? item.state
      : asHealthState(valueAt(item.statePointer));
    shown.push({
      label: item.label,
      text,
      textClass: state !== undefined && isProblem(state) ? StateTextClass[state] : "text-text",
      // In words too, except for a count, whose label is the state.
      wordedState: !isCounted && state !== undefined && isProblem(state) ? state : undefined,
      name: asText(valueAt(item.namePointer)),
    });
  }
  return shown;
});

const warning = computed(() => {
  const declared = options.value.warning;
  return declared !== undefined && valueAt(declared.pointer) === true
    ? declared.message
    : undefined;
});
</script>

<template>
  <BannerRegion><PageBanner v-if="warning" severity="warning" :message="warning" /></BannerRegion>
  <ul class="flex flex-wrap gap-x-6 gap-y-2 text-body">
    <li v-for="figure in figures" :key="figure.label" class="flex min-w-0 items-baseline gap-2">
      <NoValue v-if="figure.text === undefined" class="text-title font-semibold" />
      <span v-else class="text-title font-semibold whitespace-nowrap" :class="figure.textClass">{{
        figure.text
      }}</span>
      <StateLabel v-if="figure.wordedState" :state="figure.wordedState" />
      <span class="whitespace-nowrap text-text-secondary">{{ figure.label }}</span>
      <AppTooltip v-if="figure.name" :text="figure.name" only-when-cut>
        <span class="max-w-menu min-w-0 truncate text-text-2">{{ figure.name }}</span>
      </AppTooltip>
    </li>
  </ul>
</template>
