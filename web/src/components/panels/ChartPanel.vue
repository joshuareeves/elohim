<script setup lang="ts">
import { computed } from "vue";

import type { Panel } from "../../api/screen.gen";
import type { MetricsHistory } from "../../screens/metrics";
import { optionsOf } from "../../screens/panelOptions";
import { unitOfSeries } from "../../screens/values";
import { categoryPlaces, type ChartSeries, prepareChart, type TimeSpan } from "../chart/chartModel";
import { useChartTimeSpan } from "../chart/chartSection";
import ChartView from "../chart/ChartView.vue";
import { chartSeriesOf } from "./chartSeries";

/**
 * The chart panel: the bound metrics as lines over their min/max bands,
 * colored by what the series are (`seriesKind`), with the declared
 * thresholds. The unit comes from the first series' name unless the panel
 * names one. `history` is what to draw, live samples included, and `fetched`
 * the last answer as it came: which series get a color is decided by it, so
 * that live samples don't change colors.
 */
const properties = defineProps<{
  panel: Panel & { type: "chart" };
  history?: MetricsHistory;
  fetched?: MetricsHistory;
}>();

const options = computed(() => optionsOf(properties.panel));
const timeSpan = useChartTimeSpan(() => properties.history);

function seriesOf(history: MetricsHistory | undefined, shownSpan?: TimeSpan): ChartSeries[] {
  const { binding } = properties.panel;
  if (history === undefined || binding?.kind !== "metrics") return [];
  return chartSeriesOf(history, binding.series, options.value, shownSpan);
}

const places = computed(() => categoryPlaces(seriesOf(properties.fetched)));
const lines = computed(() =>
  prepareChart(seriesOf(properties.history, timeSpan.value), options.value.seriesKind, {
    other: options.value.other,
    places: places.value,
  }),
);

const unit = computed(
  () => options.value.unit ?? unitOfSeries(properties.history?.series[0]?.name ?? ""),
);
</script>

<template>
  <p v-if="lines.length === 0" class="text-text-secondary">No data in this range yet.</p>
  <ChartView
    v-else
    :lines="lines"
    :unit="unit"
    :thresholds="options.thresholds ?? []"
    :label="panel.title ?? 'Chart'"
  />
</template>
