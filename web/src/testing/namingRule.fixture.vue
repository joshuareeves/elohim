<script setup lang="ts">
// Test cases for the naming rule in .vue files (see namingRule.fixture.ts).
import { ref } from "vue";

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
</script>

<template>
  <p>{{ tmpLabel }} {{ label }} {{ maximumItems }} {{ MaximumLength }}</p>
</template>
