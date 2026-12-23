<script setup lang="ts">
/**
 * A button that looks like a link, for a small action within text or under a field,
 * such as "Start over". Use `ActionButton` for what a page or a form is there for.
 */
defineEmits<{ click: [] }>();
</script>

<template>
  <button
    type="button"
    class="cursor-pointer rounded-chip text-link hover:text-link-hover hover:underline"
    @click="$emit('click')"
  >
    <slot />
  </button>
</template>
