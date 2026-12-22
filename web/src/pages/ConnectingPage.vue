<script setup lang="ts">
import { onScopeDispose, ref } from "vue";

import EntryFrame from "../components/account/EntryFrame.vue";

/**
 * Shows until the hub said for the first time who is signed in, but only if that
 * takes long: it would flash up at every load.
 */
const QuietMilliseconds = 1000;

const isShown = ref(false);
const timer = setTimeout(() => {
  isShown.value = true;
}, QuietMilliseconds);
onScopeDispose(() => {
  clearTimeout(timer);
});
</script>

<template>
  <EntryFrame v-if="isShown" title="Connecting to the hub…" />
</template>
