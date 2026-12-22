<script lang="ts">
import type { IconName } from "../shared/IconGlyph.vue";

/** A count on a nav item or section: orange for critical, yellow for warning, grey for plain counts. */
export interface CountBadge {
  count: number;
  severity: "critical" | "warning" | "plain";
}

/** One destination of the main nav; `badge` flags something there that needs attention. */
export interface NavigationItem {
  label: string;
  to: string;
  icon: IconName;
  badge?: CountBadge;
}
</script>

<script setup lang="ts">
import { ref } from "vue";

import AppTooltip from "../shared/AppTooltip.vue";
import IconGlyph from "../shared/IconGlyph.vue";
import CountBadgeView from "./CountBadgeView.vue";

/**
 * The main nav: an icon rail with tooltips, which a toggle expands to show
 * labels. Items that need attention carry a badge. The slot is for what stands
 * at the very bottom, and gets whether the rail is expanded.
 */
defineProps<{ items: NavigationItem[] }>();

defineSlots<{ default?(rail: { expanded: boolean }): unknown }>();

const expanded = ref(false);
</script>

<template>
  <nav
    aria-label="Main"
    class="flex shrink-0 flex-col gap-1 border-r border-divider bg-rail p-2"
    :class="expanded ? 'w-rail-expanded' : 'w-rail'"
  >
    <div class="flex h-control items-center gap-2 px-3 text-text">
      <IconGlyph name="cube" class="size-4" />
      <span v-if="expanded" class="text-heading font-semibold">Elohim</span>
    </div>
    <AppTooltip
      v-for="item in items"
      :key="item.to"
      :text="item.label"
      side="right"
      :disabled="expanded"
    >
      <RouterLink
        :to="item.to"
        class="relative flex h-control items-center gap-3 rounded-card px-3 text-text-secondary hover:bg-hover hover:text-text"
        active-class="bg-selected text-text"
      >
        <IconGlyph :name="item.icon" class="size-4" />
        <span :class="expanded ? 'text-body font-medium' : 'sr-only'">{{ item.label }}</span>
        <CountBadgeView
          v-if="item.badge"
          :badge="item.badge"
          :class="expanded ? 'ml-auto' : 'absolute right-0.5 top-0.5'"
        />
      </RouterLink>
    </AppTooltip>
    <button
      type="button"
      class="mt-auto flex h-control items-center gap-3 rounded-card px-3 text-text-secondary hover:bg-hover hover:text-text"
      :aria-expanded="expanded"
      @click="expanded = !expanded"
    >
      <IconGlyph :name="expanded ? 'chevron-left' : 'chevron-right'" class="size-4" />
      <span :class="expanded ? 'text-body font-medium' : 'sr-only'">
        {{ expanded ? "Collapse navigation" : "Expand navigation" }}
      </span>
    </button>
    <slot :expanded="expanded" />
  </nav>
</template>
