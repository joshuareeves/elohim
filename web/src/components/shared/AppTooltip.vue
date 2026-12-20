<script setup lang="ts">
import {
  TooltipContent,
  TooltipPortal,
  TooltipProvider,
  TooltipRoot,
  TooltipTrigger,
} from "reka-ui";
import { ref, useTemplateRef } from "vue";

/**
 * Wraps `Reka UI` tooltips so every tooltip looks and behaves the same. Put
 * the element that should show it in the default slot (it must be focusable,
 * so keyboard users get the tooltip too). `text` is announced separately by
 * the caller where it carries meaning, since tooltips are not read reliably.
 */
const properties = defineProps<{
  text: string;
  side?: "top" | "right" | "bottom" | "left";
  /** Skips the tooltip, e.g. when the label is already visible. */
  disabled?: boolean;
  /** Shows the tooltip only while the element's own text is cut, for text that has as much room as the layout leaves it. */
  onlyWhenCut?: boolean;
}>();

const isOpen = ref(false);
const trigger = useTemplateRef("trigger");

function isCut(): boolean {
  const element: unknown = trigger.value?.$el;
  return (
    element instanceof HTMLElement &&
    (element.scrollWidth > element.clientWidth || element.scrollHeight > element.clientHeight)
  );
}

function setOpen(wantsOpen: boolean) {
  isOpen.value = wantsOpen && (!properties.onlyWhenCut || isCut());
}
</script>

<template>
  <slot v-if="disabled" />
  <TooltipProvider v-else :delay-duration="300">
    <TooltipRoot :open="isOpen" @update:open="setOpen">
      <TooltipTrigger ref="trigger" as-child><slot /></TooltipTrigger>
      <TooltipPortal>
        <TooltipContent
          :side="side ?? 'top'"
          :side-offset="6"
          class="z-50 max-w-tooltip rounded-card border border-border bg-card px-3 py-1.5 text-secondary text-text shadow-floating"
        >
          {{ text }}
        </TooltipContent>
      </TooltipPortal>
    </TooltipRoot>
  </TooltipProvider>
</template>
