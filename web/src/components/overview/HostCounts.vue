<script setup lang="ts">
import { computed } from "vue";

import type { Overview } from "../../hosts/overview";
import { StatusFilterKey } from "../../lists/listModel";
import { StateTextClass, StateWords } from "../shared/healthState";

/**
 * The hosts counted by state, and all of them first. A host with problems of
 * two states counts in both, as it does on Hosts. Each number has its
 * state's color while it counts something, and the word beside it links to
 * Hosts, filtered to the hosts that were counted (style guide §2). A zero
 * links too.
 */
const properties = defineProps<Pick<Overview, "hostCount" | "counts">>();

const figures = computed(() => {
  const shown = [
    {
      count: properties.hostCount,
      word: "All hosts",
      linkName: "All hosts",
      to: "/hosts",
      numberClass: "text-text",
    },
  ];
  for (const { state, count } of properties.counts) {
    shown.push({
      count,
      word: StateWords[state],
      // Read out alone, "Down" says nothing about where the link goes.
      linkName: `${StateWords[state]} hosts`,
      to: `/hosts?${StatusFilterKey}=${state}`,
      numberClass: count > 0 ? StateTextClass[state] : "text-text-secondary",
    });
  }
  return shown;
});
</script>

<template>
  <div class="@container">
    <ul class="grid grid-cols-2 gap-x-6 gap-y-3 @md:grid-cols-3 @2xl:grid-cols-6">
      <li v-for="figure in figures" :key="figure.word" class="flex items-baseline gap-2">
        <span class="text-metric font-semibold" :class="figure.numberClass">{{
          figure.count
        }}</span>
        <RouterLink
          :to="figure.to"
          :aria-label="figure.linkName"
          class="text-link hover:text-link-hover hover:underline"
          >{{ figure.word }}</RouterLink
        >
      </li>
    </ul>
  </div>
</template>
