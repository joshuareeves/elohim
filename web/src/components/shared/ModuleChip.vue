<script setup lang="ts">
import IconGlyph from "./IconGlyph.vue";
import InformationalChip from "./InformationalChip.vue";

/**
 * Says that a card is a module's, by the module's ID (docs/specs/m1/settings-screens.md,
 * "A module's panels say whose they are"): a grey chip with the module icon,
 * "Module" and the ID in monospace, which a screen reader reads as "From the
 * module" and the ID. The ID, not a title, since the hub checks it.
 */
defineProps<{ moduleId: string }>();
</script>

<template>
  <InformationalChip class="shrink-0" data-module-chip>
    <IconGlyph name="module" />
    <span aria-hidden="true">Module</span>
    <span class="sr-only">From the module </span>
    <span class="font-mono">{{ moduleId }}</span>
  </InformationalChip>
</template>
