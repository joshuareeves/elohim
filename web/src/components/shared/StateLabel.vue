<script setup lang="ts">
import { type HealthState, StateTextClass, StateWords } from "./healthState";

/**
 * A state for a row, tile or page header. Healthy stays a quiet dot (its word
 * is there for screen readers) and an informational one a grey dot with its
 * word; every other state is written out in its color. `word` says the state
 * in the thing's own words ("Waiting for agent").
 */
defineProps<{ state: HealthState; word?: string }>();
</script>

<template>
  <span v-if="state === 'healthy'" class="inline-flex items-center gap-2 text-text-2">
    <span aria-hidden="true" class="size-2 rounded-full bg-healthy" />
    <span class="sr-only">{{ StateWords.healthy }}</span>
  </span>
  <span
    v-else-if="state === 'informational'"
    class="inline-flex items-center gap-2 font-medium"
    :class="StateTextClass.informational"
  >
    <span aria-hidden="true" class="size-2 shrink-0 rounded-full bg-text-secondary" />
    {{ word ?? StateWords.informational }}
  </span>
  <span v-else class="font-medium" :class="StateTextClass[state]">{{
    word ?? StateWords[state]
  }}</span>
</template>
