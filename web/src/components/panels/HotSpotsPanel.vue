<script setup lang="ts">
import { computed } from "vue";

import type { Panel } from "../../api/screen.gen";
import { optionsOf } from "../../screens/panelOptions";
import { resolvePointer } from "../../screens/pointer";
import { asFiniteNumber, asText, formatValue } from "../../screens/values";
import HostChip from "../shared/HostChip.vue";
import { asIdentityColor } from "../shared/identity";

/**
 * The Hot spots panel (internal): the busiest, fullest and hottest across
 * the fleet, each a metric number with its host's chip. A spot the data
 * doesn't have says so instead of showing a stale or made-up value.
 */
const properties = defineProps<{ panel: Panel & { type: "hotSpots" }; data: unknown }>();

const options = computed(() => optionsOf(properties.panel));

const spots = computed(() => {
  const shown = [];
  for (const spot of options.value.spots) {
    const found = resolvePointer(properties.data, spot.pointer);
    const value = asFiniteNumber(resolvePointer(found, options.value.valuePointer));
    const host = options.value.host;
    shown.push({
      label: spot.label,
      value: value === undefined ? undefined : formatValue(value, spot.unit ?? "number"),
      hostName: asText(resolvePointer(found, host.namePointer)),
      hostColor:
        host.colorPointer === undefined
          ? undefined
          : asIdentityColor(resolvePointer(found, host.colorPointer)),
    });
  }
  return shown;
});

const hasAnyValue = computed(() => {
  for (const spot of spots.value) if (spot.value !== undefined) return true;

  return false;
});
</script>

<template>
  <p v-if="!hasAnyValue" class="text-text-secondary">Nothing to show yet.</p>
  <dl v-else class="grid grid-cols-[repeat(auto-fit,minmax(160px,1fr))] gap-3">
    <div v-for="spot in spots" :key="spot.label" class="flex flex-col gap-1">
      <dt class="text-secondary text-text-secondary">{{ spot.label }}</dt>
      <dd v-if="spot.value === undefined" class="text-text-secondary">No data yet</dd>
      <dd v-else class="flex flex-col items-start gap-1">
        <span class="text-metric font-semibold text-text">{{ spot.value }}</span>
        <HostChip v-if="spot.hostName" :name="spot.hostName" :color="spot.hostColor" />
      </dd>
    </div>
  </dl>
</template>
