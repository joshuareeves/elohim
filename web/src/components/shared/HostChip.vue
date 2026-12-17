<script setup lang="ts">
import { type IdentityColor, IdentityTextClass } from "./identity";
import InformationalChip from "./InformationalChip.vue";

/**
 * A reference chip (■ name) where another object points at a host: the ■
 * takes the host's identity color, so rows group at a glance (style guide
 * §2). Never use it on the host's own page, where color means status. Pass
 * `to` to make the name a link to the host. A host without a known color
 * gets a grey ■.
 */
defineProps<{ name: string; color?: IdentityColor; to?: string }>();
</script>

<template>
  <InformationalChip>
    <span aria-hidden="true" :class="color ? IdentityTextClass[color] : 'text-text-secondary'"
      >■</span
    >
    <RouterLink v-if="to" :to="to" class="text-link hover:text-link-hover hover:underline">{{
      name
    }}</RouterLink>
    <span v-else>{{ name }}</span>
  </InformationalChip>
</template>
