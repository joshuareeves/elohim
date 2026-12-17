<script setup lang="ts">
/**
 * A grey informational chip (style guide: something to know about, not a
 * health state): a host's name with its identity square, or a note such as
 * "↑ Update available". The slot is its content.
 */
</script>

<template>
  <span
    class="inline-flex items-center gap-1.5 rounded-chip border border-border bg-card px-1.5 text-secondary text-text-2"
  >
    <slot />
  </span>
</template>
