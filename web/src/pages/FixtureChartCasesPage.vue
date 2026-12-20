<script setup lang="ts">
import { provide, ref } from "vue";

import { provideChartSection } from "../components/chart/chartSection";
import ScreenRenderer from "../components/screen/ScreenRenderer.vue";
import { chartCasesSources } from "../fixtures/chartCases";
import { screenDataSourcesKey } from "../screens/dataSources";
import type { MetricsRange } from "../screens/metrics";

/**
 * The charts of a section that shares its time axis and crosshair, rendered
 * from the hub's `chart-cases` declaration with made-up data: gaps, lone
 * points, mirrored detail, a missing part, and "Other" as an average
 * (screenshot baselines and axe run against it).
 */
provide(screenDataSourcesKey, chartCasesSources);
provideChartSection(ref<MetricsRange>("1h"));
</script>

<template>
  <ScreenRenderer screen-id="chart-cases" fallback-title="Chart cases" />
</template>
