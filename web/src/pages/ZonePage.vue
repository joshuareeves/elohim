<script setup lang="ts">
import { computed } from "vue";
import { useRoute } from "vue-router";

import ScreenRenderer from "../components/screen/ScreenRenderer.vue";

/** One zone's page: the `zone` screen, about the zone that the address names. */
const route = useRoute();
const zoneId = computed(() => String(route.params.zoneId));
</script>

<template>
  <ScreenRenderer :key="zoneId" screen-id="zone" fallback-title="Zone" />
</template>
