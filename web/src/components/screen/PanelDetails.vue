<script setup lang="ts">
import { computed, useId } from "vue";

import type { DetailChart, Panel } from "../../api/screen.gen";
import ActionButton from "../shared/ActionButton.vue";
import PanelHost from "./PanelHost.vue";

/**
 * The charts of a panel's details, behind a button that opens them in the
 * panel's card. Each loads, follows its topics and fails on its own, and only
 * while they're open: closed, they aren't there at all.
 */
const properties = defineProps<{ screenId: string; panelTitle: string; details: DetailChart[] }>();

const isOpen = defineModel<boolean>("isOpen", { required: true });
const detailsId = useId();

const detailPanels = computed(() => {
  const panels: Panel[] = [];
  for (const detail of properties.details) {
    panels.push({
      ...detail,
      type: "chart",
      options: { ...detail.options },
      layout: { span: 12 },
    });
  }

  return panels;
});
</script>

<template>
  <ActionButton
    class="self-start"
    :aria-expanded="isOpen ? 'true' : 'false'"
    :aria-controls="isOpen ? detailsId : undefined"
    @click="isOpen = !isOpen"
  >
    {{ isOpen ? "Hide detail" : "Show detail" }}
    <span class="sr-only">of {{ panelTitle }}</span>
  </ActionButton>
  <div v-if="isOpen" :id="detailsId" class="flex flex-col gap-4">
    <PanelHost
      v-for="panel in detailPanels"
      :key="panel.id"
      :screen-id="screenId"
      :panel="panel"
      is-detail
    />
  </div>
</template>
