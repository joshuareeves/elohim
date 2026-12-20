<script setup lang="ts">
import { useQuery } from "@tanstack/vue-query";
import { computed, watch } from "vue";

import type { Panel, Screen, Section as DeclaredSection } from "../../api/screen.gen";
import { PanelLoadError, useScreenDataSources } from "../../screens/dataSources";
import PageFrame from "../shell/PageFrame.vue";
import type { Section } from "../shell/SectionList.vue";
import PanelCard from "./PanelCard.vue";
import PanelHost from "./PanelHost.vue";
import ScreenSection from "./ScreenSection.vue";

/**
 * Renders a declared screen (docs/specs/m1/ui-shell.md): fetches its
 * declaration from the hub, and shows its panels by section (`ScreenSection`).
 * A screen with several sections gets the section list, one section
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

function sectionShown(shown: Screen, sectionId: string): DeclaredSection {
  for (const section of shown.sections) if (section.id === sectionId) return section;

  return shown.sections[0];
}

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
      <ScreenSection
        v-else
        :key="currentSection"
        :screen-id="screenId"
        :section="sectionShown(screen, currentSection)"
      />
    </template>
  </PageFrame>
</template>
