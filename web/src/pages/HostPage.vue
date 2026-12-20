<script setup lang="ts">
import { computed } from "vue";
import { useRoute } from "vue-router";

import HostById from "../components/host/HostById.vue";

/** One host's page: the `host` screen, about the machine that the address names. */
const route = useRoute();
const machineId = computed(() => String(route.params.machineId));
</script>

<template>
  <HostById :key="machineId" :machine-id="machineId" />
</template>
