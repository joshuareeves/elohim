<script setup lang="ts">
import { onMounted, ref } from "vue";

import { api } from "../api/client";
import PageFrame from "../components/shell/PageFrame.vue";
import type { Section } from "../components/shell/SectionList.vue";

/**
 * The Settings page: a placeholder with General and About sections until the
 * settings screens replace it. About shows the hub version, read through the
 * generated API client.
 */
const Sections: Section[] = [
  { id: "general", label: "General" },
  { id: "about", label: "About" },
];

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
  <PageFrame title="Settings" :sections="Sections">
    <template #default="{ currentSection }">
      <p v-if="currentSection === 'general'">The settings screens arrive with the settings spec.</p>
      <template v-else>
        <p v-if="loadFailed" role="alert">Couldn't reach the hub to read its version.</p>
        <p v-else-if="hubVersion !== undefined">Hub version {{ hubVersion }}</p>
        <p v-else>Loading…</p>
      </template>
    </template>
  </PageFrame>
</template>
