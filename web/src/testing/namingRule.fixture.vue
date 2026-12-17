<script setup lang="ts">
// Test cases for the naming rule in .vue files (see namingRule.fixture.ts).
import { defineAsyncComponent, ref } from "vue";

defineProps<{
  // ruleid: naming
  hubURL: string;
  // ruleid: naming
  msgCount: number;
  // ok: naming
  machineId: string;
}>();

// ruleid: naming
const tmpLabel = ref("x");

// ok: naming
const label = ref("x");

// <script setup>'s top level counts as module level.
// ruleid: naming
const maximumItems = 10;

// ok: naming
const MaximumLength = 20;

// ruleid: naming
const Count = ref(0);

// A component bound in <script setup> is Pascal case, to match its tag.
// ok: naming
const LazyApp = defineAsyncComponent(() => import("../App.vue"));

// ruleid: naming
const n = ref(1);
</script>

<template>
  <p>{{ tmpLabel }} {{ label }} {{ maximumItems }} {{ MaximumLength }} {{ Count }} {{ n }}</p>
  <LazyApp />
</template>
