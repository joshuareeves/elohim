<script setup lang="ts">
import LiveIndicator from "./LiveIndicator.vue";
import NavigationRail, { type NavigationItem } from "./NavigationRail.vue";

/** The frame around every page: skip link, nav rail, the page itself, and the note that live updates have paused. */
const NavigationItems: NavigationItem[] = [
  { label: "Overview", to: "/", icon: "overview" },
  { label: "Hosts", to: "/hosts", icon: "hosts" },
  { label: "Settings", to: "/settings", icon: "settings" },
];
</script>

<template>
  <div class="flex h-full">
    <a
      href="#main"
      class="sr-only focus:not-sr-only focus:absolute focus:left-2 focus:top-2 focus:z-50 focus:rounded-control focus:bg-card focus:px-3 focus:py-2 focus:text-text"
    >
      Skip to content
    </a>
    <NavigationRail :items="NavigationItems" />
    <main id="main" class="min-w-0 flex-1 overflow-y-auto" tabindex="-1">
      <slot />
    </main>
    <LiveIndicator />
  </div>
</template>
