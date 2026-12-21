<script setup lang="ts">
import { computed } from "vue";

import type { Host } from "../../hosts/host";
import {
  formatMeterRatio,
  formatMeterTemperature,
  formatMoment,
  formatValue,
} from "../../screens/values";
import AppTooltip from "../shared/AppTooltip.vue";
import { isProblem, StateTextClass, StateWords } from "../shared/healthState";
import NoValue from "../shared/NoValue.vue";
import ZoneChip from "../shared/ZoneChip.vue";
import UpdateChip from "./UpdateChip.vue";

/**
 * One cell of the hosts table (`HostColumns`). What has no value says "—", and
 * a host that was never seen "Never". Nothing in it takes the focus, so its
 * tooltips are for the pointer: the row's one tab stop is its name. `loadedAt`
 * is when the host was read (Unix milliseconds), which "last seen" counts back
 * from. Without `textWrapped` every value is on one line, cut where it's long.
 */
const properties = defineProps<{
  host: Host;
  columnKey: string;
  loadedAt: number;
  textWrapped: boolean;
}>();

const meter = computed(() => {
  const { host, columnKey } = properties;
  switch (columnKey) {
    case "cpu":
    case "memory":
    case "disk":
    case "temperature":
      return host[columnKey];
    default:
      return undefined;
  }
});

const text = computed(() => {
  const { host, columnKey } = properties;
  switch (columnKey) {
    case "address":
    case "hardware":
    case "os":
    case "agentVersion":
      return host[columnKey];
    case "uptime":
      return host.uptimeSeconds === undefined
        ? undefined
        : formatValue(host.uptimeSeconds, "seconds");
    default:
      return undefined;
  }
});

// A browser whose clock is behind the hub's would have it seen in the future.
const sinceSeen = computed(() =>
  formatValue(
    Math.max(0, properties.loadedAt - (properties.host.lastSeenAt ?? 0)) / 1000,
    "seconds",
  ),
);
</script>

<template>
  <UpdateChip
    v-if="columnKey === 'update' && host.update"
    class="w-max max-w-cell"
    :update="host.update"
  />
  <ZoneChip
    v-else-if="columnKey === 'zone' && host.zone"
    class="max-w-cell"
    :name="host.zone.name"
    :exposed="host.zone.exposed"
  />
  <template v-else-if="columnKey === 'lastSeen'">
    <AppTooltip v-if="host.lastSeenAt !== undefined" :text="formatMoment(host.lastSeenAt)">
      <time class="whitespace-nowrap" :datetime="new Date(host.lastSeenAt).toISOString()"
        >{{ sinceSeen }} ago</time
      >
    </AppTooltip>
    <template v-else>Never</template>
  </template>
  <div v-else-if="meter" class="flex items-baseline gap-2">
    <span class="font-medium" :class="isProblem(meter.state) ? StateTextClass[meter.state] : ''">{{
      columnKey === "temperature"
        ? formatMeterTemperature(meter.value)
        : formatMeterRatio(meter.value)
    }}</span>
    <span v-if="isProblem(meter.state)" class="font-medium" :class="StateTextClass[meter.state]">{{
      StateWords[meter.state]
    }}</span>
    <AppTooltip v-if="meter.name" :text="meter.name" only-when-cut>
      <span class="max-w-cell truncate text-secondary text-text-secondary">{{ meter.name }}</span>
    </AppTooltip>
  </div>
  <AppTooltip v-else-if="text" :text="text" only-when-cut>
    <span
      class="w-max"
      :class="[
        columnKey === 'hardware' ? 'max-w-cell-wide' : 'max-w-cell',
        textWrapped ? 'line-clamp-2 wrap-anywhere' : 'block truncate',
      ]"
      >{{ text }}</span
    >
  </AppTooltip>
  <NoValue v-else />
</template>
