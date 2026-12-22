<script setup lang="ts">
import { onBeforeUnmount, onMounted } from "vue";

import { useDocumentTitle } from "./documentTitle";

/**
 * Hides the whole page while it's there, dialogs and the title in the browser tab
 * included, and shows its slot instead. What it hides stays as it is and shows
 * again afterwards, with what was typed, how far it was scrolled and the focus:
 * for a page that may turn out to be somebody else's (`SessionView`).
 */
useDocumentTitle(() => undefined);

/** Keeps Escape from a hidden dialog or menu, which it would close wherever the focus is. */
function keepEscape(event: KeyboardEvent) {
  if (event.key === "Escape") event.stopPropagation();
}

// Hidden, it loses the focus.
const { activeElement: focusedElement } = document;
onMounted(() => {
  document.body.toggleAttribute("data-covered", true);
  document.addEventListener("keydown", keepEscape, { capture: true });
});
// Not once it's gone: a page that takes the hidden one's place focuses its first field by then.
onBeforeUnmount(() => {
  document.removeEventListener("keydown", keepEscape, { capture: true });
  document.body.toggleAttribute("data-covered", false);
  if (focusedElement instanceof HTMLElement && focusedElement.isConnected)
    focusedElement.focus({ preventScroll: true });
});
</script>

<template>
  <!--
    Beside the app: an open dialog has marked that as inactive, where a screen
    reader wouldn't find the slot. It also takes the pointer away from the body.
  -->
  <Teleport to="body">
    <div data-page-cover class="pointer-events-auto fixed inset-0 bg-page">
      <slot />
    </div>
  </Teleport>
</template>
