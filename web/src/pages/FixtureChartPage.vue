<script setup lang="ts">
import { type ChartLine, prepareChart } from "../components/chart/chartModel";
import ChartView from "../components/chart/ChartView.vue";
import PageFrame from "../components/shell/PageFrame.vue";
import { type ChartRuleExample, chartRuleExamples } from "../fixtures/chartRules";

/**
 * One chart per rule of the style guide's chart table (end-to-end tests,
 * axe and screenshot baselines run against it). Hosts in their identity
 * colors only show here: no M1 binding yields host series yet.
 */
const examples: (ChartRuleExample & { lines: ChartLine[] })[] = [];
for (const example of chartRuleExamples)
  examples.push({ ...example, lines: prepareChart(example.series, example.kind) });
</script>

<template>
  <PageFrame title="Chart fixture">
    <div class="grid grid-cols-2 gap-3">
      <section
        v-for="example in examples"
        :key="example.id"
        :data-chart="example.id"
        class="flex flex-col gap-3 rounded-card border border-border bg-card p-4"
      >
        <h2 class="text-heading font-semibold text-text">{{ example.title }}</h2>
        <ChartView
          :lines="example.lines"
          :unit="example.unit"
          :thresholds="example.thresholds"
          :label="example.title"
        />
      </section>
    </div>
  </PageFrame>
</template>
