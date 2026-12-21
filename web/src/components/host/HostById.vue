<script setup lang="ts">
import { provideAgentUpdate } from "../../hosts/agentUpdate";
import { provideTokenIssue } from "../../hosts/tokenIssue";
import ScreenRenderer from "../screen/ScreenRenderer.vue";

/**
 * The `host` screen about one machine, with what its panels share. Give it the
 * machine's ID as its key: it belongs to one machine for as long as it's there,
 * and what the page kept of the machine's bundle goes with it.
 */
const properties = defineProps<{ machineId: string }>();

const ScreenId = "host";
provideAgentUpdate(ScreenId, properties.machineId);
provideTokenIssue(ScreenId, properties.machineId);
</script>

<template>
  <ScreenRenderer :screen-id="ScreenId" fallback-title="Host" :machine-id="machineId" />
</template>
