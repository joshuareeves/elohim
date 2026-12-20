<script setup lang="ts">
/**
 * Where a component puts its `PageBanner`s: a live region that is there before
 * any banner, so a screen reader says each one that comes, which it may not for
 * a region inserted together with its text. Keep it in the page while banners
 * come and go (put the `v-if` or `v-for` on the banners in it). Empty, it's
 * out of the layout, and a panel that holds only such regions takes no room
 * (`PanelCard`). `isAssertive` is for what is down: it interrupts.
 */
defineProps<{ isAssertive?: boolean }>();
</script>

<template>
  <div :role="isAssertive ? 'alert' : 'status'" class="flex flex-col gap-3 empty:sr-only">
    <slot />
  </div>
</template>
