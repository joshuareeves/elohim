<script setup lang="ts">
import { provide } from "vue";

import ScreenRenderer from "../components/screen/ScreenRenderer.vue";
import { demoSources } from "../fixtures/demo";
import { screenDataSourcesKey } from "../screens/dataSources";

/**
 * The live demo: the hub's `demo` declaration, using every M1 panel type,
 * fed by the hub's fake live source (ELOHIM_DEMO=1). Development only, like
 * the other fixture pages.
 */
provide(screenDataSourcesKey, demoSources);
</script>

<template>
  <ScreenRenderer screen-id="demo" fallback-title="Live demo" />
</template>
