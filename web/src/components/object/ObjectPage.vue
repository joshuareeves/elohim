<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from "vue";
import { onBeforeRouteLeave } from "vue-router";

import BreadcrumbTrail, { type Breadcrumb } from "../shell/BreadcrumbTrail.vue";
import PageFrame from "../shell/PageFrame.vue";
import type { Section } from "../shell/SectionList.vue";
import ConfirmDialog from "../shared/ConfirmDialog.vue";
import type { HealthState } from "../shared/healthState";
import IconGlyph, { type IconName } from "../shared/IconGlyph.vue";
import StateLabel from "../shared/StateLabel.vue";
import SaveBar from "./SaveBar.vue";

/**
 * The one object page (style guide §5): every object, however small, is viewed
 * and edited here. Header (icon, name, state, key facts, actions), banners
 * for problems, then the content. Edits happen in place: set `dirty` once a
 * field changes and the sticky Save / Discard bar appears; leaving with
 * unsaved changes asks first. Slots: `actions` (header, right), `banners`
 * (top), default (the content, given the current section).
 */
const properties = defineProps<{
  title: string;
  icon: IconName;
  state: HealthState;
  /** The key facts in one line under the name, e.g. "Debian 13", "up 12 days". */
  facts: string[];
  breadcrumbs: Breadcrumb[];
  /** For objects with sub-pages (a host's Overview, Disks...): shows the section list; the default slot gets `currentSection`. */
  sections?: Section[];
  dirty: boolean;
  saveBlockedReason?: string;
}>();

defineEmits<{ save: []; discard: [] }>();

const confirmingLeave = ref(false);
let answerLeave: ((leaveConfirmed: boolean) => void) | undefined;

onBeforeRouteLeave(() => {
  if (!properties.dirty) return true;
  confirmingLeave.value = true;
  return new Promise<boolean>((resolve) => {
    answerLeave = resolve;
  });
});

function answer(leaveConfirmed: boolean) {
  confirmingLeave.value = false;
  answerLeave?.(leaveConfirmed);
  answerLeave = undefined;
}

// Closing the tab or reloading isn't a route change; the browser shows its own prompt.
function warnBeforeUnload(event: BeforeUnloadEvent) {
  if (properties.dirty) event.preventDefault();
}

onMounted(() => {
  window.addEventListener("beforeunload", warnBeforeUnload);
});
onBeforeUnmount(() => {
  window.removeEventListener("beforeunload", warnBeforeUnload);
});
</script>

<template>
  <div class="flex min-h-full flex-col">
    <PageFrame :title="title" :sections="sections" class="flex-1">
      <template #breadcrumbs><BreadcrumbTrail :breadcrumbs="breadcrumbs" /></template>
      <template #heading>
        <div class="mt-2 flex flex-col gap-6">
          <slot name="banners" />
          <header class="flex flex-wrap items-center gap-3">
            <span
              class="flex size-control items-center justify-center rounded-card border border-border bg-card text-text-secondary"
            >
              <IconGlyph :name="icon" />
            </span>
            <h1 class="text-title font-semibold text-text">{{ title }}</h1>
            <StateLabel :state="state" />
            <p class="text-text-secondary">{{ facts.join(" · ") }}</p>
            <div class="ml-auto flex items-center gap-2"><slot name="actions" /></div>
          </header>
        </div>
      </template>
      <template #default="{ currentSection }">
        <slot :current-section="currentSection" />
      </template>
    </PageFrame>
    <SaveBar
      v-if="dirty"
      :save-blocked-reason="saveBlockedReason"
      @save="$emit('save')"
      @discard="$emit('discard')"
    />
    <ConfirmDialog
      :open="confirmingLeave"
      title="Leave without saving?"
      description="You have unsaved changes. If you leave this page they are lost."
      confirm-label="Discard changes and leave"
      cancel-label="Keep editing"
      destructive
      @confirm="answer(true)"
      @cancel="answer(false)"
    />
  </div>
</template>
