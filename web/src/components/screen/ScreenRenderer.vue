<script setup lang="ts">
import { useQuery } from "@tanstack/vue-query";
import { computed, watch } from "vue";

import type { Panel } from "../../api/screen.gen";
import { PanelLoadError, useScreenDataSources } from "../../screens/dataSources";
import PageFrame from "../shell/PageFrame.vue";
import type { Section } from "../shell/SectionList.vue";
import PanelCard from "./PanelCard.vue";
import PanelHost from "./PanelHost.vue";

/**
 * Renders a declared screen (docs/specs/m1/ui-shell.md): fetches its
 * declaration from the hub, and lays out each section's panels as declared,
 * on a 12-column grid with each panel spanning its declared columns, in
 * order. A screen with several sections gets the section list, one section
 * showing at a time; header action panels go in the page header. Every
 * panel loads on its own. `fallbackTitle` is the page title until the
 * declaration (and its title) is in.
 */
const properties = defineProps<{ screenId: string; fallbackTitle: string }>();

const sources = useScreenDataSources();
const query = useQuery({
  queryKey: computed(() => ["screen", properties.screenId]),
  queryFn: ({ signal }) => sources.fetchScreen(properties.screenId, signal),
});

// As in PanelHost: anything but the hub's answer is a bug, for the console.
watch(query.error, (failure) => {
  if (failure !== null && !(failure instanceof PanelLoadError)) console.error(failure);
});

const screen = computed(() => query.data.value);

const sectionList = computed(() => {
  const sections: Section[] = [];
  for (const section of screen.value?.sections ?? [])
    sections.push({ id: section.id, label: section.title });

  return sections.length > 1 ? sections : undefined;
});

// Header actions sit in the page header whichever section declares them;
// every other panel stays in its section's grid.
const headerActions = computed(() => {
  const actions: Panel[] = [];
  for (const section of screen.value?.sections ?? [])
    for (const panel of section.panels) if (panel.type === "headerAction") actions.push(panel);

  return actions;
});

function gridPanels(sectionId: string): Panel[] {
  const sections = screen.value?.sections ?? [];
  let shown = sections[0];
  for (const section of sections) if (section.id === sectionId) shown = section;

  const panels: Panel[] = [];
  for (const panel of shown?.panels ?? []) if (panel.type !== "headerAction") panels.push(panel);
  return panels;
}

// Tailwind generates only classes it finds spelled out, so each span is written in full.
const SpanClasses = [
  "col-span-1",
  "col-span-2",
  "col-span-3",
  "col-span-4",
  "col-span-5",
  "col-span-6",
  "col-span-7",
  "col-span-8",
  "col-span-9",
  "col-span-10",
  "col-span-11",
  "col-span-12",
];

function retry() {
  void query.refetch();
}

const errorReason = computed(() => {
  const failure = query.error.value;
  return failure instanceof PanelLoadError ? failure.message : "Something went wrong loading it.";
});
</script>

<template>
  <PageFrame :title="screen?.title ?? fallbackTitle" :sections="sectionList">
    <template #heading>
      <div class="flex flex-wrap items-center gap-3">
        <h1 class="text-title font-semibold text-text">{{ screen?.title ?? fallbackTitle }}</h1>
        <div v-if="headerActions.length > 0" class="ml-auto flex items-center gap-2">
          <PanelHost
            v-for="panel in headerActions"
            :key="panel.id"
            :screen-id="screenId"
            :panel="panel"
          />
        </div>
      </div>
    </template>
    <template #default="{ currentSection }">
      <PanelCard
        v-if="screen === undefined"
        :title="query.isError.value ? 'This screen' : undefined"
        :status="query.isError.value ? 'error' : 'loading'"
        :error-reason="errorReason"
        :framed="false"
        @retry="retry"
      />
      <div v-else class="grid grid-cols-12 gap-3" data-grid>
        <div
          v-for="panel in gridPanels(currentSection)"
          :key="panel.id"
          :class="SpanClasses[panel.layout.span - 1]"
          :data-span="panel.layout.span"
        >
          <PanelHost :screen-id="screenId" :panel="panel" />
        </div>
      </div>
    </template>
  </PageFrame>
</template>
