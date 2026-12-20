<script setup lang="ts">
import AppTooltip from "./AppTooltip.vue";
import { type IdentityColor, IdentityTextClass } from "./identity";
import InformationalChip from "./InformationalChip.vue";

/**
 * A reference chip (■ name) where another object points at a host: the ■
 * takes the host's identity color, so rows group at a glance (style guide
 * §2). Never use it on the host's own page, where color means status. Pass
 * `to` to make the name a link to the host. A host without a known color
 * gets a grey ■. A name that's too long for its place is cut; a link has the
 * whole of it as a tooltip.
 */
defineProps<{ name: string; color?: IdentityColor; to?: string }>();
</script>

<template>
  <InformationalChip class="max-w-full">
    <span aria-hidden="true" :class="color ? IdentityTextClass[color] : 'text-text-secondary'"
      >■</span
    >
    <AppTooltip v-if="to" :text="name" only-when-cut>
      <RouterLink :to="to" class="truncate text-link hover:text-link-hover hover:underline">{{
        name
      }}</RouterLink>
    </AppTooltip>
    <span v-else class="truncate">{{ name }}</span>
  </InformationalChip>
</template>
