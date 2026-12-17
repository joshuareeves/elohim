<script setup lang="ts">
import { type HealthState, StateTextClass, StateWords } from "./healthState";

/**
 * A state for a row, tile or page header. Healthy stays a quiet dot (its word
 * is there for screen readers); every other state is written out in its color.
 */
defineProps<{ state: HealthState }>();
</script>

<template>
  <span v-if="state === 'healthy'" class="inline-flex items-center gap-2 text-text-2">
    <span aria-hidden="true" class="size-2 rounded-full bg-healthy" />
    <span class="sr-only">{{ StateWords.healthy }}</span>
  </span>
  <span v-else class="font-medium" :class="StateTextClass[state]">{{ StateWords[state] }}</span>
</template>
