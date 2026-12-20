<script setup lang="ts">
import type { HostMeter } from "../../hosts/host";
import { formatMeterTemperature } from "../../screens/values";
import { isProblem, StateTextClass, StateWords } from "../shared/healthState";

/**
 * A host's temperature (`Host.temperature`) on one line, with the sensor it's
 * from, and past the sensor's marks the state in its color and in words. The
 * sensor is the one in the worst state, which isn't always the hottest, so
 * it's never called that. A host without a current one has no such row.
 */
defineProps<{ temperature: HostMeter }>();
</script>

<template>
  <p class="flex items-baseline gap-2 text-secondary">
    <span class="text-text-secondary">Temperature</span>
    <span v-if="temperature.name" class="min-w-0 truncate text-text-secondary">{{
      temperature.name
    }}</span>
    <span
      v-if="isProblem(temperature.state)"
      class="font-medium"
      :class="StateTextClass[temperature.state]"
      >{{ StateWords[temperature.state] }}</span
    >
    <span
      class="ml-auto whitespace-nowrap font-medium"
      :class="isProblem(temperature.state) ? StateTextClass[temperature.state] : 'text-text-2'"
      >{{ formatMeterTemperature(temperature.value) }}</span
    >
  </p>
</template>
