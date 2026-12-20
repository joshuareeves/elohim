<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref, useTemplateRef, watch } from "vue";
import { onBeforeRouteLeave, onBeforeRouteUpdate } from "vue-router";

import BreadcrumbTrail, { type Breadcrumb } from "../shell/BreadcrumbTrail.vue";
import PageFrame from "../shell/PageFrame.vue";
import type { Section } from "../shell/SectionList.vue";
import ConfirmDialog from "../shared/ConfirmDialog.vue";
import { useFocusHandover } from "../shared/focusHandover";
import SaveBar from "./SaveBar.vue";

/**
 * The one object page (style guide §5): every object, however small, is viewed
 * and edited here. Banners for problems, the header (`ObjectHeader`), then the
 * content. Edits happen in place: set `dirty` once a field changes and the
 * sticky Save / Discard bar appears; leaving with unsaved changes asks first,
 * and so does going to another section or another object. Once the bar has done
 * its work, the focus goes back to what had it on the page before.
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
  /** Why the last save failed, as a sentence. */
  saveFailure?: string;
}>();

defineEmits<{ save: []; discard: [] }>();

const confirmingLeave = ref(false);
let answerLeave: ((leaveConfirmed: boolean) => void) | undefined;

function askBeforeLeaving(): true | Promise<boolean> {
  if (!properties.dirty) return true;
  confirmingLeave.value = true;
  return new Promise<boolean>((resolve) => {
    answerLeave = resolve;
  });
}

onBeforeRouteLeave(askBeforeLeaving);
// The same page with another object or another section. Anything else, such as
// the skip link's #main, leaves what's being edited where it is.
onBeforeRouteUpdate((to, from) =>
  to.path === from.path && to.query.section === from.query.section ? true : askBeforeLeaving(),
);

function answer(leaveConfirmed: boolean) {
  confirmingLeave.value = false;
  answerLeave?.(leaveConfirmed);
  answerLeave = undefined;
}

// Closing the tab or reloading isn't a route change; the browser shows its own prompt.
function warnBeforeUnload(event: BeforeUnloadEvent) {
  if (properties.dirty) event.preventDefault();
}

const page = useTemplateRef<HTMLElement>("page");
const saveBar = useTemplateRef("saveBar");
let lastFocused: HTMLElement | undefined;

function rememberFocus({ target }: FocusEvent) {
  if (target instanceof HTMLElement) lastFocused = target;
}

useFocusHandover(
  () => properties.dirty,
  () => (saveBar.value?.$el as HTMLElement | undefined)?.contains(document.activeElement) === true,
  () => {
    if (lastFocused?.isConnected === true) lastFocused.focus();
    else page.value?.querySelector("h1")?.focus();
  },
);

// The bar's height, for what has to stay clear of it (style.css): it's sticky in
// the page, and the note that live updates have paused is outside the page.
const SaveBarHeightProperty = "--save-bar-height";
let saveBarObserver: ResizeObserver | undefined;
function stopMeasuringSaveBar() {
  saveBarObserver?.disconnect();
  saveBarObserver = undefined;
  document.documentElement.style.removeProperty(SaveBarHeightProperty);
}
watch(
  () => saveBar.value?.$el as HTMLElement | undefined,
  (bar) => {
    stopMeasuringSaveBar();
    if (bar === undefined) return;
    saveBarObserver = new ResizeObserver(() => {
      const height = `${String(bar.getBoundingClientRect().height)}px`;
      document.documentElement.style.setProperty(SaveBarHeightProperty, height);
    });
    saveBarObserver.observe(bar);
  },
  { flush: "post" },
);

onMounted(() => {
  window.addEventListener("beforeunload", warnBeforeUnload);
});
onBeforeUnmount(() => {
  window.removeEventListener("beforeunload", warnBeforeUnload);
  stopMeasuringSaveBar();
});
</script>

<template>
  <div ref="page" class="flex min-h-full flex-col">
    <PageFrame :title="title" :sections="sections" class="flex-1" @focusin="rememberFocus">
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
    <!-- Always there, so that a screen reader says it when the bar appears, and only then. -->
    <p role="status" class="sr-only">
      {{ dirty ? "Unsaved changes: save or discard them at the end of the page." : "" }}
    </p>
    <SaveBar
      v-if="dirty"
      ref="saveBar"
      :save-blocked-reason="saveBlockedReason"
      :save-failure="saveFailure"
      @save="$emit('save')"
      @discard="$emit('discard')"
    />
    <ConfirmDialog
      :open="confirmingLeave"
      title="Leave without saving?"
      description="You have unsaved changes. If you leave now they are lost."
      confirm-label="Discard changes and leave"
      cancel-label="Keep editing"
      destructive
      @confirm="answer(true)"
      @cancel="answer(false)"
    />
  </div>
</template>
