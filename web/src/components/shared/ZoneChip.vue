<script setup lang="ts">
import AppTooltip from "./AppTooltip.vue";
import IconGlyph from "./IconGlyph.vue";

/**
 * A zone's chip (style guide §2): grey, or purple with a small globe for a
 * zone marked exposed, the one place that purple appears. A screen reader
 * hears "(exposed)" after the name, for what the color and the globe say. It's
 * a label and never a link. A name that's too long for its place is cut, with
 * the whole of it as a tooltip: give it a maximum width where it shows.
 */
defineProps<{ name: string; exposed: boolean }>();
</script>

<template>
  <span
    class="inline-flex items-center gap-1 rounded-chip border px-1.5 align-top text-secondary"
    :class="
      exposed
        ? 'border-exposed-border bg-exposed-tint text-exposed'
        : 'border-border bg-card text-text-2'
    "
    data-zone-chip
  >
    <IconGlyph v-if="exposed" name="globe" class="size-3" />
    <AppTooltip :text="name" only-when-cut>
      <span class="min-w-0 truncate">{{ name }}</span>
    </AppTooltip>
    <span v-if="exposed" class="sr-only">(exposed)</span>
  </span>
</template>
