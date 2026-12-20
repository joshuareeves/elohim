<script setup lang="ts">
import { computed } from "vue";

import type { Panel } from "../../api/screen.gen";
import { useMeterThresholds } from "../../screens/meterThresholds";
import type { MetricsHistory } from "../../screens/metrics";
import { optionsOf } from "../../screens/panelOptions";
import { unitOfSeries } from "../../screens/values";
import { categoryPlaces, type ChartSeries, prepareChart, type TimeSpan } from "../chart/chartModel";
import { useChartTimeSpan } from "../chart/chartSection";
import ChartView from "../chart/ChartView.vue";
import { chartSeriesOf } from "./chartSeries";
import { StateWords } from "../shared/healthState";
import MissingThresholdsNotice from "./MissingThresholdsNotice.vue";
import { NoDataText } from "./noData";

/**
 * The chart panel: the bound metrics as lines over their min/max bands,
 * colored by what the series are (`seriesKind`), with the declared
 * thresholds, its own or those of a meter, which come from the hub. The unit
 * comes from the first series' name unless the panel names one, and is a
 * percentage where the series are shown as ratios of a total. `history` is
 * what to draw, live samples included, and `fetched` the last answer as it
 * came: which series get a color is decided by it, so that live samples don't
 * change colors.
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

const unit = computed(() => {
  const { unit: declaredUnit, totalSeries } = options.value;
  if (declaredUnit !== undefined) return declaredUnit;
  return totalSeries === undefined
    ? unitOfSeries(properties.history?.series[0]?.name ?? "")
    : "ratio";
});
const shareUnit = computed(() =>
  options.value.totalSeries === undefined ? undefined : unitOfSeries(options.value.totalSeries),
);

const {
  thresholds: meterThresholds,
  failureReason,
  retry,
} = useMeterThresholds(() => options.value.thresholdsOf);

const thresholds = computed(() => {
  const drawn = [...(options.value.thresholds ?? [])];
  // In a stack they count for the first part, and the next one's edge may run right along them.
  const firstPart = lines.value[0]?.stacked ? lines.value[0].name : undefined;
  for (const threshold of meterThresholds.value) {
    const word = StateWords[threshold.severity];
    drawn.push({
      ...threshold,
      label: firstPart === undefined ? word : `${firstPart}: ${word.toLowerCase()}`,
    });
  }
  return drawn;
});
</script>

<template>
  <p v-if="lines.length === 0" class="text-text-secondary">{{ NoDataText }}</p>
  <template v-else>
    <MissingThresholdsNotice v-if="failureReason" :reason="failureReason" @retry="retry" />
    <ChartView
      :lines="lines"
      :unit="unit"
      :share-unit="shareUnit"
      :thresholds="thresholds"
      :label="panel.title ?? 'Chart'"
    />
  </template>
</template>
