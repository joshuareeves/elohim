<script setup lang="ts">
import { computed, ref, useId } from "vue";

import type { Panel } from "../../api/screen.gen";
import type { MetricsSeries } from "../../screens/metrics";
import { optionsOf } from "../../screens/panelOptions";
import ActionButton from "../shared/ActionButton.vue";
import { prepareChart } from "../chart/chartModel";
import ChartView from "../chart/ChartView.vue";
import { groupTemperatures } from "./temperatureGroups";

/**
 * The grouped temperatures panel (internal): one line per sensor group (CPU,
 * storage, network, board), the group's hottest sensor, with only the marks
 * every group shares (another group's mark would make a healthy line read as
 * a breach); expanding shows each group's sensors with their own high and
 * critical lines. Avoids the spaghetti of one line per sensor on a
 * many-core host (ARCHITECTURE §12).
 */
const properties = defineProps<{
  panel: Panel & { type: "groupedTemperatures" };
  series?: MetricsSeries[];
}>();

const options = computed(() => optionsOf(properties.panel));
const expanded = ref(false);
const sensorsId = useId();

const grouped = computed(() =>
  groupTemperatures(
    properties.series ?? [],
    options.value.sensorLabel ?? "sensor",
    options.value.groupLabel ?? "group",
  ),
);
const summaryLines = computed(() => prepareChart(grouped.value.hottest, "categories"));
const groupCharts = computed(() => {
  const charts = [];
  for (const group of grouped.value.groups)
    charts.push({ group, lines: prepareChart(group.sensors, "categories") });

  return charts;
});
</script>

<template>
  <p v-if="grouped.groups.length === 0" class="text-text-secondary">
    No temperature sensors reported yet.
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
      :aria-expanded="expanded ? 'true' : 'false'"
      :aria-controls="sensorsId"
      @click="expanded = !expanded"
    >
      {{ expanded ? "Hide each sensor" : "Show each sensor" }}
    </ActionButton>
    <div v-show="expanded" :id="sensorsId" class="flex flex-col gap-4">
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
