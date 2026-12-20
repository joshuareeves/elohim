<script setup lang="ts">
/**
 * What stands where a value isn't there: "—", which a screen reader hears in
 * words. A missing value is never a zero, and never an empty place.
 */
</script>

<template>
  <span class="text-text-secondary"
    ><span aria-hidden="true">—</span><span class="sr-only">No value</span></span
  >
</template>
