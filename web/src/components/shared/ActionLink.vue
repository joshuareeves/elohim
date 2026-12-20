<script setup lang="ts">
/**
 * A primary action that is a page of its own, such as + Add host: it looks
 * like the primary `ActionButton`, but it's a link, so it can be opened in a
 * new tab and says where it leads. Use `ActionButton` for what acts in place.
 */
defineProps<{ to: string }>();
</script>

<template>
  <RouterLink
    :to="to"
    class="inline-flex h-control items-center gap-2 rounded-control border border-action bg-action px-3 text-body font-medium text-page hover:border-action-hover hover:bg-action-hover"
  >
    <slot />
  </RouterLink>
</template>
