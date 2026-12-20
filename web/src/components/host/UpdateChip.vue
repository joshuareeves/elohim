<script setup lang="ts">
import { type HostUpdate, updateText } from "../../hosts/host";
import InformationalChip from "../shared/InformationalChip.vue";

/**
 * The chip of an agent update that is available or goes on (`Host.update`). A
 * failed update has none: it's a warning, with its reason beside the state.
 */
defineProps<{ update: HostUpdate }>();
</script>

<template>
  <InformationalChip class="wrap-anywhere">
    <span v-if="update.state === 'available'" aria-hidden="true">↑</span>
    <span>{{ updateText(update) }}</span>
  </InformationalChip>
</template>
