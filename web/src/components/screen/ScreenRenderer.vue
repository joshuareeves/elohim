<script setup lang="ts">
import { useQuery } from "@tanstack/vue-query";
import { computed, watch } from "vue";

import type { Panel } from "../../api/screen.gen";
import { PanelLoadError, useScreenDataSources } from "../../screens/dataSources";
import { provideObjectEdit } from "../object/objectEdit";
import ObjectPage from "../object/ObjectPage.vue";
import ObjectScreen from "./ObjectScreen.vue";
import PanelCard from "./PanelCard.vue";
import PanelHost from "./PanelHost.vue";
import ScreenSection from "./ScreenSection.vue";
import { listedSections, sectionShown } from "./sections";

/**
 * Renders a declared screen (docs/specs/m1/ui-shell.md): fetches its
 * declaration from the hub, and shows its panels by section (`ScreenSection`).
 * A screen with several sections gets the section list, one section
 * showing at a time; header action panels go in the page header. One that is
 * about an object is that object's page (`ObjectScreen`). A form for stored
 * values in the section shown gets the page's Save bar, and its question before
 * the page or the section is left. Every panel loads on its own.
 * `fallbackTitle` is the page title until the declaration (and its title) is in.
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

const sectionList = computed(() =>
  screen.value === undefined ? undefined : listedSections(screen.value),
);

// Header actions sit in the page header whichever section declares them;
// every other panel stays in its section's grid.
const headerActions = computed(() => {
  const actions: Panel[] = [];
  for (const section of screen.value?.sections ?? [])
    for (const panel of section.panels) if (panel.type === "headerAction") actions.push(panel);

  return actions;
});

const edit = provideObjectEdit();

function retry() {
  void query.refetch();
}

const errorReason = computed(() => {
  const failure = query.error.value;
  return failure instanceof PanelLoadError ? failure.message : "Something went wrong loading it.";
});
</script>

<template>
  <ObjectScreen
    v-if="screen?.object"
    :screen-id="screenId"
    :screen="screen"
    :object="screen.object"
  />
  <ObjectPage
    v-else
    :title="screen?.title ?? fallbackTitle"
    :sections="sectionList"
    :dirty="edit?.isDirty() ?? false"
    :save-blocked-reason="edit?.saveBlockedReason()"
    :save-failure="edit?.saveFailure()"
    @save="edit?.save()"
    @discard="edit?.discard()"
  >
    <template #header>
      <div class="flex flex-wrap items-center gap-3">
        <h1 tabindex="-1" class="text-title font-semibold text-text">
          {{ screen?.title ?? fallbackTitle }}
        </h1>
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
  </ObjectPage>
</template>
