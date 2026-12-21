<script setup lang="ts">
import { computed } from "vue";

import { useObjectEdit } from "../object/objectEdit";
import ZoneChip from "../shared/ZoneChip.vue";

/**
 * The chip of a zone as it will look (internal), from what its page's form
 * shows in its fields `name` and `exposed`, typed or stored: purple once
 * Exposed is checked, before it's saved.
 */
const edit = useObjectEdit();

const name = computed(() => {
  const shown = edit?.value?.shownValues().name;
  return typeof shown === "string" ? shown.trim() : "";
});
const exposed = computed(() => edit?.value?.shownValues().exposed === true);
</script>

<template>
  <p class="flex flex-wrap items-center gap-3 text-secondary text-text-secondary">
    <ZoneChip v-if="name !== ''" :name="name" :exposed="exposed" class="max-w-cell" />
    <template v-if="name === ''">The chip shows once the zone has a name.</template>
    <template v-else>As it shows on its hosts.</template>
  </p>
</template>
