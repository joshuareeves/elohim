<script setup lang="ts">
import { computed } from "vue";

import type { Panel } from "../../api/screen.gen";
import { optionsOf } from "../../screens/panelOptions";
import { resolvePointer } from "../../screens/pointer";
import CodeBlock from "../shared/CodeBlock.vue";

/**
 * The code panel: read-only text in Roboto Mono with a Copy button (a
 * bundle, a config file). Text is shown as it is; any other value as
 * indented JSON.
 */
const properties = defineProps<{ panel: Panel & { type: "code" }; data: unknown }>();

const text = computed(() => {
  const value = resolvePointer(properties.data, optionsOf(properties.panel).pointer ?? "");
  if (value === undefined || value === null || value === "") return undefined;
  return typeof value === "string" ? value : JSON.stringify(value, undefined, 2);
});
</script>

<template>
  <p v-if="text === undefined" class="text-text-secondary">Nothing to show yet.</p>
  <CodeBlock v-else :text="text" :label="panel.title ?? 'text'" />
</template>
