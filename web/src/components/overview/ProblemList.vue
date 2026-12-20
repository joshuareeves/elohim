<script setup lang="ts">
import type { HostProblem } from "../../hosts/overview";
import { useFocusThroughMoves } from "../list/focusThroughMoves";
import { StateTextClass, StateTintClass } from "../shared/healthState";
import HostChip from "../shared/HostChip.vue";
import StateLabel from "../shared/StateLabel.vue";

/**
 * Every problem of the fleet in the order given, each a tinted row with its
 * state in words, its host's chip linking to the host, and the reason. The
 * rows follow every refetch: the focus stays on its row's link, and nothing is
 * announced. Where there's no room for a line each, the reason goes below.
 */
defineProps<{ problems: HostProblem[]; isMetricsUnavailable: boolean }>();

useFocusThroughMoves();
</script>

<template>
  <p v-if="problems.length === 0" class="text-text-secondary">
    {{
      isMetricsUnavailable
        ? "Nothing needs attention, but only connections were checked: the hub couldn't read disks, memory and temperatures."
        : "Nothing needs attention."
    }}
  </p>
  <div v-else class="@container">
    <!-- Without scroll anchoring: the browser would scroll the page along with a row that moves. -->
    <ul
      class="grid gap-2 [overflow-anchor:none] @xl:grid-cols-[auto_fit-content(var(--spacing-cell))_minmax(0,1fr)]"
    >
      <li
        v-for="problem in problems"
        :key="problem.key"
        class="flex min-w-0 flex-wrap items-baseline gap-x-3 gap-y-1 rounded-card border px-3 py-2 @xl:col-span-3 @xl:grid @xl:grid-cols-subgrid"
        :class="StateTintClass[problem.severity]"
      >
        <StateLabel :state="problem.severity" />
        <HostChip
          class="min-w-0 justify-self-start"
          :name="problem.host.name"
          :color="problem.host.color"
          :to="problem.host.link"
        />
        <span
          class="basis-full wrap-anywhere @xl:basis-auto"
          :class="StateTextClass[problem.severity]"
          >{{ problem.reason }}</span
        >
      </li>
    </ul>
  </div>
</template>
