<script setup lang="ts">
import type { ListRow } from "../../lists/listModel";
import AppTooltip from "../shared/AppTooltip.vue";

/**
 * A row's name in either layout: its one link where it has a page. A name
 * that's too long for its place is cut, with the whole of it as a tooltip.
 * In a tile (`coversTile`) the link's click area is the whole tile, which has to
 * be positioned (`relative`), and so is its focus ring.
 */
defineProps<{ row: ListRow; coversTile?: boolean }>();

const CoveringClass =
  "after:absolute after:inset-0 after:rounded-card focus-visible:outline-none focus-visible:after:outline-2 focus-visible:after:outline-offset-2 focus-visible:after:outline-action";
</script>

<template>
  <AppTooltip v-if="row.link !== undefined" :text="row.name" only-when-cut>
    <RouterLink
      :to="row.link"
      class="block truncate text-link hover:text-link-hover hover:underline"
      :class="coversTile ? CoveringClass : ''"
      >{{ row.name }}</RouterLink
    >
  </AppTooltip>
  <template v-else>{{ row.name }}</template>
</template>
