<script setup lang="ts">
import { onMounted, ref } from "vue";

import { api } from "./api/client";

const hubVersion = ref<string>();
const loadFailed = ref(false);

onMounted(async () => {
  try {
    const { data } = await api.GET("/api/v1/version");
    if (data === undefined) loadFailed.value = true;
    else hubVersion.value = data.version;
  } catch {
    // Network failure or an unparsable body: both mean the hub can't be read.
    loadFailed.value = true;
  }
});
</script>

<template>
  <main class="p-8">
    <h1 class="text-2xl font-semibold">Elohim</h1>
    <p v-if="loadFailed" role="alert">Couldn't reach the hub to read its version.</p>
    <p v-else-if="hubVersion !== undefined">Hub version {{ hubVersion }}</p>
    <p v-else>Loading…</p>
  </main>
</template>
