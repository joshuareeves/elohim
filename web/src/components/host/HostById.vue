<script setup lang="ts">
import { provideAgentUpdate } from "../../hosts/agentUpdate";
import ScreenRenderer from "../screen/ScreenRenderer.vue";

/**
 * The `host` screen about one machine, with what its panels share. Give it the
 * machine's ID as its key: it belongs to one machine for as long as it's there.
 */
const properties = defineProps<{ machineId: string }>();

const ScreenId = "host";
provideAgentUpdate(ScreenId, properties.machineId);
</script>

<template>
  <ScreenRenderer :screen-id="ScreenId" fallback-title="Host" />
</template>
