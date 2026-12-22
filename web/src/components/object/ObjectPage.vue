<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, useTemplateRef, watch } from "vue";
import { onBeforeRouteLeave, onBeforeRouteUpdate } from "vue-router";

import BreadcrumbTrail, { type Breadcrumb } from "../shell/BreadcrumbTrail.vue";
import PageFrame from "../shell/PageFrame.vue";
import type { Section } from "../shell/SectionList.vue";
import ConfirmDialog from "../shared/ConfirmDialog.vue";
import { useFocusHandover } from "../shared/focusHandover";
import SaveBar from "./SaveBar.vue";
import type { LeaveQuestion, PageHold } from "./pageHold";

/**
 * The one object page (style guide §5): every object, however small, is viewed
 * and edited here. A page that isn't about one object but has forms to save,
 * such as Settings, is one too, without `breadcrumbs`. Banners for problems, the
 * header (`ObjectHeader`), then the content. Edits happen in place: set `dirty` once a field changes and the
 * sticky Save / Discard bar appears; leaving with unsaved changes asks first,
 * and so does going to another section or another object. Once the bar has done
 * its work, the focus goes back to what had it on the page before. A page that
 * creates its object (`isCreating`) has the bar from the start. While
 * something shows that the page has only once, it asks `leaveQuestion` before
 * it's left for another object or page, one question with the unsaved changes,
 * but only about those for another of its sections.
 * Slots: `banners` (top), `header`, which has the page's one h1, and the
 * default (the content, given the current section).
 */
const properties = defineProps<{
  title: string;
  breadcrumbs?: Breadcrumb[];
  /** For objects with sub-pages (a host's Overview, Disks...): shows the section list; the default slot gets `currentSection`. */
  sections?: Section[];
  /** As `PageFrame` has it. */
  keepsModuleSections?: boolean;
  dirty: boolean;
  saveBlockedReason?: string;
  /** Why the last save failed, as a sentence. */
  saveFailure?: string;
  /** The page of an object that isn't stored yet, which Save stores. */
  isCreating?: boolean;
  /** What to ask before the page is left, while something shows on it only once (`PageHold`). */
  leaveQuestion?: PageHold["leaveQuestion"];
  /**
   * Whether the page is about to go to another itself, as Add host does to the
   * host it added: a leave that was asked about then doesn't happen.
   */
  isReplacingItself?: boolean;
}>();

defineEmits<{ save: []; discard: [] }>();

const UnsavedQuestion: LeaveQuestion = {
  title: "Leave without saving?",
  description: "You have unsaved changes. If you leave now they are lost.",
  confirmLabel: "Discard changes and leave",
  cancelLabel: "Keep editing",
};

/**
 * A leave that waits for its answer, and whether it's to another section. The
 * question it shows follows the page while it's open: a bundle that arrives
 * behind it is named too.
 */
const pendingLeave = ref<{ isSectionChange: boolean }>();
let answerLeave: ((leaveConfirmed: boolean) => void) | undefined;

function questionFor(isSectionChange: boolean): LeaveQuestion | undefined {
  const heldQuestion = isSectionChange ? undefined : properties.leaveQuestion?.(properties.dirty);
  if (heldQuestion === false) return undefined;
  return heldQuestion ?? (properties.dirty ? UnsavedQuestion : undefined);
}

/** The question being asked, while one is. */
const askedQuestion = computed(() =>
  pendingLeave.value === undefined ? undefined : questionFor(pendingLeave.value.isSectionChange),
);

function askBeforeLeaving(isSectionChange: boolean): true | Promise<boolean> {
  if (questionFor(isSectionChange) === undefined) return true;
  pendingLeave.value = { isSectionChange };
  return new Promise<boolean>((resolve) => {
    answerLeave = resolve;
  });
}

// Once nothing would be lost any more, such as a bundle whose token was used,
// there's nothing left to ask, and the page is left as asked; unless it goes
// elsewhere itself, which mustn't race the leave.
watch(askedQuestion, (question) => {
  if (question === undefined && pendingLeave.value !== undefined)
    answer(!properties.isReplacingItself);
});

onBeforeRouteLeave(() => askBeforeLeaving(false));
// The same page with another object or another section. Anything else, such as
// the skip link's #main, leaves what's being edited where it is.
onBeforeRouteUpdate((to, from) => {
  if (to.path !== from.path) return askBeforeLeaving(false);
  return to.query.section === from.query.section ? true : askBeforeLeaving(true);
});

function answer(leaveConfirmed: boolean) {
  pendingLeave.value = undefined;
  answerLeave?.(leaveConfirmed);
  answerLeave = undefined;
}

// Closing the tab or reloading isn't a route change; the browser shows its own prompt.
function warnBeforeUnload(event: BeforeUnloadEvent) {
  if (questionFor(false) !== undefined) event.preventDefault();
}

defineExpose({
  /** Whether the page asks now whether to leave it. */
  isAskingToLeave: () => pendingLeave.value !== undefined,
});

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

// A page that may not create its object any more loses its form, and the bar.
useFocusHandover(
  () => properties.isCreating,
  () => page.value?.contains(document.activeElement) === true,
  () => page.value?.querySelector("h1")?.focus(),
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
  // What it asked about went with the page, such as an object that's gone. What
  // has taken the page's place is there to be read, so nobody leaves for it.
  if (pendingLeave.value !== undefined) answer(false);
});
</script>

<template>
  <div ref="page" class="flex min-h-full flex-col">
    <PageFrame
      :title="title"
      :sections="sections"
      :keeps-module-sections="keepsModuleSections"
      class="flex-1"
      @focusin="rememberFocus"
    >
      <template v-if="breadcrumbs" #breadcrumbs>
        <BreadcrumbTrail :breadcrumbs="breadcrumbs" />
      </template>
      <template #heading>
        <div class="flex flex-col gap-6" :class="breadcrumbs ? 'mt-2' : ''">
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
      v-if="dirty || isCreating"
      ref="saveBar"
      :message="isCreating ? 'Save to add it.' : undefined"
      :save-blocked-reason="saveBlockedReason"
      :save-failure="saveFailure"
      @save="$emit('save')"
      @discard="$emit('discard')"
    />
    <ConfirmDialog
      :open="askedQuestion !== undefined"
      :title="askedQuestion?.title ?? ''"
      :description="askedQuestion?.description ?? ''"
      :confirm-label="askedQuestion?.confirmLabel ?? ''"
      :cancel-label="askedQuestion?.cancelLabel"
      destructive
      @confirm="answer(true)"
      @cancel="answer(false)"
    />
  </div>
</template>
