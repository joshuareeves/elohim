<script setup lang="ts">
import { computed } from "vue";

import type { Panel } from "../../api/screen.gen";
import type { MetricsSeries } from "../../screens/metrics";
import { optionsOf } from "../../screens/panelOptions";
import { unitOfSeries } from "../../screens/values";
import { type ChartSeries, prepareChart } from "../chart/chartModel";
import ChartView from "../chart/ChartView.vue";
import { seriesDisplayName, seriesKey } from "./seriesNames";

/**
 * The chart panel: the bound metrics as lines over their min/max bands,
 * colored by what the series are (`seriesKind`), with the declared
 * thresholds. The unit comes from the first series' name unless the panel
 * names one.
 */
const properties = defineProps<{ panel: Panel & { type: "chart" }; series?: MetricsSeries[] }>();

const options = computed(() => optionsOf(properties.panel));

const lines = computed(() => {
  const chartSeries: ChartSeries[] = [];
  for (const series of properties.series ?? []) {
    chartSeries.push({
      key: seriesKey(series),
      name: seriesDisplayName(series, options.value.names, options.value.labelKey),
      points: series.points,
    });
  }
  return prepareChart(chartSeries, options.value.seriesKind);
});

const hasPoints = computed(() => {
  for (const chartLine of lines.value) if (chartLine.points.length > 0) return true;

  return false;
});

const unit = computed(() => options.value.unit ?? unitOfSeries(properties.series?.[0]?.name ?? ""));
</script>

<template>
  <p v-if="!hasPoints" class="text-text-secondary">No data in this range yet.</p>
  <ChartView
    v-else
    :lines="lines"
    :unit="unit"
    :thresholds="options.thresholds ?? []"
    :label="panel.title ?? 'Chart'"
  />
</template>
