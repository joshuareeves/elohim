<script setup lang="ts">
import { provide } from "vue";

import type { Screen } from "../api/screen.gen";
import ScreenRenderer from "../components/screen/ScreenRenderer.vue";
import declaration from "../fixtures/screens/fixture.json";
import { hubDataSources, screenDataSourcesKey } from "../screens/dataSources";

/**
 * Renders the `fixture` declaration with the hub's own data: end-to-end tests
 * run the renderer and the real data sources through it.
 */
provide(screenDataSourcesKey, {
  ...hubDataSources,
  fetchScreen: () => Promise.resolve(declaration as Screen),
});
</script>

<template>
  <ScreenRenderer screen-id="fixture" fallback-title="Declaration fixture" />
</template>
