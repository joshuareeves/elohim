<script setup lang="ts">
import { PopoverContent, PopoverPortal, PopoverRoot, PopoverTrigger } from "reka-ui";

import ActionButton from "./ActionButton.vue";
import IconGlyph, { type IconName } from "./IconGlyph.vue";

/**
 * A button that opens a floating panel of controls (checkboxes, radios): the
 * list toolbar's menus. It's a popover, not an ARIA menu, so the panel holds
 * ordinary form controls and tabbing works as in a form. Escape and a click
 * outside close it; closing returns focus to the button. A menu that's taller
 * than the window has room for scrolls.
 */
defineProps<{ label: string; icon?: IconName }>();
</script>

<template>
  <PopoverRoot>
    <PopoverTrigger as-child>
      <ActionButton>
        <IconGlyph v-if="icon" :name="icon" />
        {{ label }}
      </ActionButton>
    </PopoverTrigger>
    <PopoverPortal>
      <PopoverContent
        align="end"
        :side-offset="4"
        :collision-padding="8"
        :aria-label="label"
        class="z-40 flex max-h-(--reka-popover-content-available-height) min-w-menu flex-col gap-1 overflow-y-auto rounded-card border border-border bg-card p-2 shadow-floating *:shrink-0"
      >
        <slot />
      </PopoverContent>
    </PopoverPortal>
  </PopoverRoot>
</template>
