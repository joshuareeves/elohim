<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from "vue";
import { onBeforeRouteLeave } from "vue-router";

import BreadcrumbTrail, { type Breadcrumb } from "../shell/BreadcrumbTrail.vue";
import PageFrame from "../shell/PageFrame.vue";
import type { Section } from "../shell/SectionList.vue";
import ConfirmDialog from "../shared/ConfirmDialog.vue";
import SaveBar from "./SaveBar.vue";

/**
 * The one object page (style guide §5): every object, however small, is viewed
 * and edited here. Banners for problems, the header (`ObjectHeader`), then the
 * content. Edits happen in place: set `dirty` once a field changes and the
 * sticky Save / Discard bar appears; leaving with unsaved changes asks first.
 * Slots: `banners` (top), `header`, which has the page's one h1, and the
 * default (the content, given the current section).
 */
const properties = defineProps<{
  title: string;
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
          <slot name="header" />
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
