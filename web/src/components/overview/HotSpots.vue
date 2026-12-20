<script setup lang="ts">
import { computed } from "vue";

import type { HotSpot, MissingSpot, Overview } from "../../hosts/overview";
import { formatMeterRatio, formatMeterTemperature } from "../../screens/values";
import { isProblem, StateTextClass, StateWords } from "../shared/healthState";
import HostChip from "../shared/HostChip.vue";

/**
 * The busiest CPU, the fullest disk and the hottest sensor of the fleet, each
 * with its host's chip linking to the host, and past a threshold with the state
 * in its color and in words. One that's missing says whether there's no value
 * or it couldn't be read. Side by side, the values stand on one line, whatever
 * the names above them take.
 */
const properties = defineProps<Pick<Overview, "hotSpots">>();

interface ShownSpot {
  label: string;
  spot: HotSpot | MissingSpot;
  format: (value: number) => string;
}

const spots = computed<ShownSpot[]>(() => [
  { label: "Busiest CPU (5 min)", spot: properties.hotSpots.cpu, format: formatMeterRatio },
  { label: "Fullest disk", spot: properties.hotSpots.disk, format: formatMeterRatio },
  {
    label: "Hottest sensor",
    spot: properties.hotSpots.temperature,
    format: formatMeterTemperature,
  },
]);

const MissingWords: Record<MissingSpot, string> = {
  noData: "No data",
  unreadable: "Couldn't be read",
};
</script>

<template>
  <div class="@container">
    <dl class="grid gap-4 @lg:grid-cols-3">
      <div
        v-for="{ label, spot, format } in spots"
        :key="label"
        class="grid min-w-0 grid-cols-1 gap-1 @lg:row-span-2 @lg:grid-rows-subgrid"
      >
        <dt class="line-clamp-2 text-secondary text-text-secondary wrap-anywhere">
          {{ label }}
          <span v-if="typeof spot !== 'string' && spot.meter.name" class="text-text-2">{{
            spot.meter.name
          }}</span>
        </dt>
        <dd v-if="typeof spot === 'string'" class="text-text-2">{{ MissingWords[spot] }}</dd>
        <dd v-else class="flex flex-wrap items-baseline gap-x-2 gap-y-1">
          <span
            class="whitespace-nowrap text-metric font-semibold"
            :class="isProblem(spot.meter.state) ? StateTextClass[spot.meter.state] : 'text-text'"
            >{{ format(spot.meter.value) }}</span
          >
          <span
            v-if="isProblem(spot.meter.state)"
            class="font-medium"
            :class="StateTextClass[spot.meter.state]"
            >{{ StateWords[spot.meter.state] }}</span
          >
          <HostChip :name="spot.host.name" :color="spot.host.color" :to="spot.host.link" />
        </dd>
      </div>
    </dl>
  </div>
</template>
