<script setup lang="ts">
import IconGlyph, { type IconName } from "../shared/IconGlyph.vue";

/**
 * The header of an object's page (style guide §5): icon, name and state, the
 * key facts under them, and the actions at the right. Slots: `state` (beside
 * the name), `facts`, `actions`. Long texts wrap, so none is cut. `iconLabel`
 * says what the icon shows to who can't see it. The name can take the focus from
 * code, for when what had it is gone.
 */
defineProps<{ title: string; icon: IconName; iconLabel?: string }>();
</script>

<template>
  <header class="flex flex-wrap items-start gap-3">
    <span
      class="flex size-control shrink-0 items-center justify-center rounded-card border border-border bg-card text-text-secondary"
    >
      <IconGlyph :name="icon" />
      <span v-if="iconLabel" class="sr-only">{{ iconLabel }}</span>
    </span>
    <div class="flex min-w-0 grow basis-menu flex-col gap-1">
      <div class="flex flex-wrap items-center gap-x-3 gap-y-1">
        <h1 tabindex="-1" class="min-w-0 text-title font-semibold wrap-anywhere text-text">
          {{ title }}
        </h1>
        <slot name="state" />
      </div>
      <div class="wrap-anywhere text-text-secondary"><slot name="facts" /></div>
    </div>
    <div class="ml-auto flex max-w-full flex-wrap items-center justify-end gap-2">
      <slot name="actions" />
    </div>
  </header>
</template>
