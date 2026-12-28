<script setup lang="ts">
import { computed, ref, shallowReactive, watch } from "vue";

import type { Panel, Section } from "../../api/screen.gen";
import type { MetricsRange } from "../../screens/metrics";
import { moduleIdOf, moduleOfSection } from "../../screens/modulePanels";
import { loadPickedRange, savePickedRange } from "../../screens/ranges";
import { provideChartSection } from "../chart/chartSection";
import { panelsInRowsOf } from "./gridRows";
import PanelHost from "./PanelHost.vue";
import RangePicker from "./RangePicker.vue";

/**
 * One section of a declared screen: its range picker, if it has one, and its
 * panels on a 12-column grid, each spanning its declared columns, in order.
 * Where that would make the charts too narrow to read, every panel takes the
 * full width. A picked range counts for every metrics panel of the section,
 * whose charts then share one time axis and crosshair, and is remembered for
 * the screen. The cards of a row are equally high, unless one of them has its
 * details open: each then has its own height. Header actions aren't shown here: they're in the page header.
 * A module's card in another section than its module's own has the module's ID on it.
 * Give it the section's ID as its key: which section it is never changes.
 */
const properties = defineProps<{ screenId: string; section: Section }>();

const range = ref<MetricsRange>(loadPickedRange(properties.screenId));
watch(range, (picked) => {
  savePickedRange(properties.screenId, picked);
});
if (properties.section.hasRangePicker) provideChartSection(range);

const gridPanels = computed(() => {
  const panels: Panel[] = [];
  for (const panel of properties.section.panels)
    if (panel.type !== "headerAction") panels.push(panel);

  return panels;
});

/** The module whose ID a panel's card shows: its module's, unless it's in that module's section. */
function shownModuleId(panel: Panel): string | undefined {
  const moduleId = moduleIdOf(panel.id);
  return moduleId === moduleOfSection(properties.section.id) ? undefined : moduleId;
}

/** The panels whose cards are left out, by ID. */
const omittedIds = shallowReactive(new Set<string>());
/** The panels whose details are open, by ID. */
const openIds = shallowReactive(new Set<string>());

function keepIn(ids: Set<string>, id: string, isMember: boolean) {
  if (isMember) ids.add(id);
  else ids.delete(id);
}

const unstretchedIds = computed(() => {
  const shown: Panel[] = [];
  for (const panel of gridPanels.value) if (!omittedIds.has(panel.id)) shown.push(panel);

  return panelsInRowsOf(shown, openIds);
});

// Tailwind generates only classes it finds spelled out, so each span is written in full.
const SpanClasses = [
  "@3xl:col-span-1",
  "@3xl:col-span-2",
  "@3xl:col-span-3",
  "@3xl:col-span-4",
  "@3xl:col-span-5",
  "@3xl:col-span-6",
  "@3xl:col-span-7",
  "@3xl:col-span-8",
  "@3xl:col-span-9",
  "@3xl:col-span-10",
  "@3xl:col-span-11",
  "@3xl:col-span-12",
];
</script>

<template>
  <RangePicker v-if="section.hasRangePicker" v-model="range" />
  <div class="@container">
    <div class="grid grid-cols-12 gap-3" data-grid>
      <!-- Empty while its panel is left out, and then no gap in the grid either. Nor is there one
           for a panel that has nothing in the layout (`PanelCard`). -->
      <div
        v-for="panel in gridPanels"
        :key="panel.id"
        class="col-span-12 empty:hidden [&:not(:has(>*>:not(.sr-only,:empty)))]:absolute"
        :class="[
          SpanClasses[panel.layout.span - 1],
          unstretchedIds.has(panel.id) ? 'self-start' : '',
        ]"
        :data-span="panel.layout.span"
      >
        <PanelHost
          :screen-id="screenId"
          :panel="panel"
          :shown-module-id="shownModuleId(panel)"
          @omit="keepIn(omittedIds, panel.id, $event)"
          @toggle-details="keepIn(openIds, panel.id, $event)"
        />
      </div>
    </div>
  </div>
</template>
