<script setup lang="ts">
import { computed } from "vue";
import { useRoute } from "vue-router";

import ScreenRenderer from "../components/screen/ScreenRenderer.vue";

/**
 * Renders any screen the hub serves, by ID, with the real data sources:
 * end-to-end tests run the renderer against the hub's embedded `fixture`
 * screen through it.
 */
const route = useRoute();
const screenId = computed(() => String(route.params.id));
</script>

<template>
  <ScreenRenderer :key="screenId" :screen-id="screenId" fallback-title="Screen" />
</template>
