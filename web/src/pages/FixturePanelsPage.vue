<script setup lang="ts">
import { provide } from "vue";

import ScreenRenderer from "../components/screen/ScreenRenderer.vue";
import { panelGallerySources } from "../fixtures/panelGallery";
import { screenDataSourcesKey } from "../screens/dataSources";

/**
 * Every panel type, rendered by the screen renderer from the hub's
 * `panel-gallery` declaration with made-up data (screenshot baselines and
 * axe run against it), plus a panel in each of the loading, error and empty
 * states.
 */
provide(screenDataSourcesKey, panelGallerySources);
</script>

<template>
  <ScreenRenderer screen-id="panel-gallery" fallback-title="Panel gallery" />
</template>
