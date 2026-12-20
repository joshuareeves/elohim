<script setup lang="ts">
import {
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogOverlay,
  AlertDialogPortal,
  AlertDialogRoot,
  AlertDialogTitle,
} from "reka-ui";

import ActionButton from "./ActionButton.vue";

/**
 * A confirmation or one-shot action dialog (never a form). Name the action in
 * `confirmLabel` ("Delete host", not "OK"). `open` is controlled by the
 * caller; closing by Escape or Cancel emits `cancel`. The focus then goes back
 * to what had it before: `returnFocus` comes just before that, and preventing
 * its default leaves the focus to the caller.
 */
defineProps<{
  open: boolean;
  title: string;
  description: string;
  confirmLabel: string;
  cancelLabel?: string;
  destructive?: boolean;
}>();

const emit = defineEmits<{ confirm: []; cancel: []; returnFocus: [event: Event] }>();

// The confirm button also closes the dialog, and Reka reports that as
// "closed" before or after our click handler runs. The flag, checked after
// the click has finished, tells a confirmation from a cancellation.
let confirmed = false;

function confirm() {
  confirmed = true;
  emit("confirm");
}

function closed(isOpen: boolean) {
  if (isOpen) return;
  queueMicrotask(() => {
    if (!confirmed) emit("cancel");
    confirmed = false;
  });
}
</script>

<template>
  <AlertDialogRoot :open="open" @update:open="closed">
    <AlertDialogPortal>
      <AlertDialogOverlay class="fixed inset-0 z-40 bg-rail/80" />
      <AlertDialogContent
        class="fixed left-1/2 top-1/3 z-50 w-dialog max-w-[90vw] -translate-x-1/2 rounded-card border border-border bg-card p-4 shadow-floating"
        @close-auto-focus="$emit('returnFocus', $event)"
      >
        <AlertDialogTitle class="text-heading font-semibold wrap-anywhere text-text">{{
          title
        }}</AlertDialogTitle>
        <AlertDialogDescription class="mt-2 text-body wrap-anywhere text-text-2">{{
          description
        }}</AlertDialogDescription>
        <div class="mt-4 flex justify-end gap-2">
          <AlertDialogCancel as-child>
            <ActionButton>{{ cancelLabel ?? "Cancel" }}</ActionButton>
          </AlertDialogCancel>
          <AlertDialogAction as-child>
            <ActionButton :variant="destructive ? 'destructive' : 'default'" @click="confirm">
              {{ confirmLabel }}
            </ActionButton>
          </AlertDialogAction>
        </div>
      </AlertDialogContent>
    </AlertDialogPortal>
  </AlertDialogRoot>
</template>
