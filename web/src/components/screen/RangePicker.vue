<script setup lang="ts">
import type { MetricsRange } from "../../screens/metrics";
import { PickableRanges } from "../../screens/ranges";

/** The time range that all charts of a section show, as a row of buttons with one pressed. */
const picked = defineModel<MetricsRange>({ required: true });
</script>

<template>
  <div role="group" aria-label="Time range" class="flex flex-wrap gap-1" data-range-picker>
    <button
      v-for="option in PickableRanges"
      :key="option.range"
      type="button"
      class="h-control rounded-control border px-3 text-body"
      :class="
        option.range === picked
          ? 'border-border-strong bg-selected text-text'
          : 'border-border bg-card text-text-secondary hover:border-border-strong'
      "
      :aria-pressed="option.range === picked"
      @click="picked = option.range"
    >
      {{ option.label }}
    </button>
  </div>
</template>
