<script setup lang="ts">
import { computed } from "vue";

import type { Panel } from "../../api/screen.gen";
import { optionsOf } from "../../screens/panelOptions";
import { resolvePointer } from "../../screens/pointer";
import { asFiniteNumber, asText, formatValue } from "../../screens/values";
import { StateTextClass } from "../shared/healthState";

/**
 * The summary strip panel: key figures in a row, such as counts by state
 * (style guide §4). A figure counting a problem state takes that state's
 * color while it's above zero; everything else stays quiet.
 */
const properties = defineProps<{ panel: Panel & { type: "summaryStrip" }; data: unknown }>();

const options = computed(() => optionsOf(properties.panel));

const figures = computed(() => {
  const shown = [];
  for (const item of options.value.items) {
    const value = resolvePointer(properties.data, item.pointer);
    const numericValue = asFiniteNumber(value);
    const text =
      numericValue !== undefined && item.unit
        ? formatValue(numericValue, item.unit)
        : asText(value);
    if (text === undefined) continue;
    const highlighted = item.state !== undefined && numericValue !== undefined && numericValue > 0;
    shown.push({
      label: item.label,
      text,
      textClass: highlighted && item.state ? StateTextClass[item.state] : "text-text",
    });
  }
  return shown;
});
</script>

<template>
  <p v-if="figures.length === 0" class="text-text-secondary">Nothing to show yet.</p>
  <ul v-else class="flex flex-wrap gap-x-6 gap-y-2 text-body">
    <li v-for="figure in figures" :key="figure.label" class="flex items-baseline gap-2">
      <span class="text-title font-semibold" :class="figure.textClass">{{ figure.text }}</span>
      <span class="text-text-secondary">{{ figure.label }}</span>
    </li>
  </ul>
</template>
