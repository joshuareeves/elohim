<script setup lang="ts">
import type { CountBadge } from "./NavigationRail.vue";

/**
 * A count badge in the status colors. Text on a solid is the page grey; plain
 * counts are grey. The severity is also spoken, since color is never alone.
 */
defineProps<{ badge: CountBadge }>();

const solidClass = {
  critical: "bg-critical text-page",
  warning: "bg-warning text-page",
  plain: "bg-selected text-text-2",
};
const spokenSeverity = { critical: "critical", warning: "warning", plain: "" };
</script>

<template>
  <span
    class="inline-flex min-w-4 items-center justify-center rounded-full px-1 text-badge font-medium"
    :class="solidClass[badge.severity]"
  >
    <span aria-hidden="true">{{ badge.count }}</span>
    <span class="sr-only">{{ badge.count }} {{ spokenSeverity[badge.severity] }}</span>
  </span>
</template>
