<script setup lang="ts">
import { computed, useId } from "vue";

import type { Panel } from "../../api/screen.gen";
import { type MetricsHistory, SampleIntervalMilliseconds } from "../../screens/metrics";
import { optionsOf } from "../../screens/panelOptions";
import ActionButton from "../shared/ActionButton.vue";
import { categoryPlaces, prepareChart, type TimeSpan } from "../chart/chartModel";
import { useChartTimeSpan } from "../chart/chartSection";
import ChartView from "../chart/ChartView.vue";
import { NoDataText } from "./noData";
import { type GroupedTemperatures, groupTemperatures } from "./temperatureGroups";

/**
 * The grouped temperatures panel (internal): one line per sensor group (CPU,
 * storage, network, board, by the sensors' names), the group's hottest sensor, with only the marks
 * every group shares (another group's mark would make a healthy line read as
 * a breach); expanding shows each group's sensors with their own high and
 * critical lines. Avoids the spaghetti of one line per sensor on a
 * many-core host (ARCHITECTURE §12). `history` is what to draw, and
 * `fetched` the last answer as it came, which decides the colors.
 */
const properties = defineProps<{
  panel: Panel & { type: "groupedTemperatures" };
  history?: MetricsHistory;
  fetched?: MetricsHistory;
}>();

const options = computed(() => optionsOf(properties.panel));
const isExpanded = defineModel<boolean>("isExpanded", { required: true });
const sensorsId = useId();

const timeSpan = useChartTimeSpan(() => properties.history);

function groupsOf(history: MetricsHistory | undefined, shownSpan?: TimeSpan): GroupedTemperatures {
  return groupTemperatures(
    history ?? { pointIntervalMilliseconds: SampleIntervalMilliseconds, series: [] },
    options.value.sensorLabel ?? "sensor",
    shownSpan,
  );
}

const grouped = computed(() => groupsOf(properties.history, timeSpan.value));

/** The colors of the groups' lines, and of the sensors within each group, by its name. */
const places = computed(() => {
  const { groups, hottest } = groupsOf(properties.fetched);
  const sensors = new Map<string, Map<string, number>>();
  for (const group of groups) sensors.set(group.name, categoryPlaces(group.sensors));
  return { groups: categoryPlaces(hottest), sensors };
});

const summaryLines = computed(() =>
  prepareChart(grouped.value.hottest, "categories", {
    other: "highest",
    places: places.value.groups,
  }),
);
const groupCharts = computed(() => {
  const charts = [];
  for (const group of grouped.value.groups) {
    const lines = prepareChart(group.sensors, "categories", {
      other: "highest",
      places: places.value.sensors.get(group.name),
    });
    charts.push({ group, lines });
  }
  return charts;
});
</script>

<template>
  <p v-if="grouped.groups.length === 0" class="text-text-secondary">
    {{ NoDataText }}
  </p>
  <template v-else>
    <ChartView
      :lines="summaryLines"
      unit="celsius"
      :thresholds="grouped.thresholds"
      :label="`${panel.title ?? 'Temperatures'}, hottest sensor per group`"
    />
    <ActionButton
      class="self-start"
      :aria-expanded="isExpanded ? 'true' : 'false'"
      :aria-controls="sensorsId"
      @click="isExpanded = !isExpanded"
    >
      {{ isExpanded ? "Hide each sensor" : "Show each sensor" }}
    </ActionButton>
    <div v-show="isExpanded" :id="sensorsId" class="flex flex-col gap-4">
      <section v-for="chart in groupCharts" :key="chart.group.name" class="flex flex-col gap-2">
        <h3 class="text-body font-medium text-text">{{ chart.group.name }}</h3>
        <ChartView
          :lines="chart.lines"
          unit="celsius"
          :thresholds="chart.group.thresholds"
          :label="`${chart.group.name} temperatures, each sensor`"
        />
      </section>
    </div>
  </template>
</template>
