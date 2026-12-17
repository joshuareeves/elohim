<script setup lang="ts">
import { computed } from "vue";

import type { Panel } from "../../api/screen.gen";
import { itemLinkPath } from "../../screens/links";
import { optionsOf } from "../../screens/panelOptions";
import { resolvePointer } from "../../screens/pointer";
import { asFiniteNumber, asHealthState, asText, formatValue } from "../../screens/values";
import { AttentionRank, isProblem, StateTextClass, StateTintClass } from "../shared/healthState";
import IconGlyph from "../shared/IconGlyph.vue";
import InformationalChip from "../shared/InformationalChip.vue";
import MeterBar from "../shared/MeterBar.vue";
import StateLabel from "../shared/StateLabel.vue";

/**
 * The host tiles panel (internal): Beszel-style tiles, one per host, with
 * its icon, name, state (in words for problems), the reason, its hardware
 * and OS, meters, the hottest temperature and an update chip. Problem tiles
 * are tinted, icon included, and sort first; deliberately-off ones are grey
 * and last.
 */
const properties = defineProps<{ panel: Panel & { type: "hostTiles" }; data: unknown }>();

const options = computed(() => optionsOf(properties.panel));

function textAt(item: unknown, pointer: string | undefined): string | undefined {
  return pointer === undefined ? undefined : asText(resolvePointer(item, pointer));
}

const tiles = computed(() => {
  const items: unknown[] = Array.isArray(properties.data) ? properties.data : [];
  const shown = [];
  for (const [itemIndex, item] of items.entries()) {
    const statePointer = options.value.statePointer;
    const state =
      (statePointer === undefined
        ? undefined
        : asHealthState(resolvePointer(item, statePointer))) ?? "healthy";
    const meters = [];
    for (const meter of options.value.meters ?? []) {
      const ratio = asFiniteNumber(resolvePointer(item, meter.pointer));
      if (ratio === undefined) continue;
      const meterState =
        meter.statePointer === undefined
          ? undefined
          : asHealthState(resolvePointer(item, meter.statePointer));
      meters.push({ label: meter.label, ratio, state: meterState ?? "healthy" });
    }
    const temperaturePointer = options.value.temperaturePointer;
    const temperature =
      temperaturePointer === undefined
        ? undefined
        : asFiniteNumber(resolvePointer(item, temperaturePointer));
    const updatePointer = options.value.updateAvailablePointer;
    const details: string[] = [];
    for (const detail of [
      textAt(item, options.value.hardwarePointer),
      textAt(item, options.value.osPointer),
    ])
      if (detail) details.push(detail);

    shown.push({
      id: asText(resolvePointer(item, options.value.idPointer)) ?? `host-${String(itemIndex)}`,
      name: asText(resolvePointer(item, options.value.namePointer)) ?? "Unnamed",
      state,
      reason: textAt(item, options.value.reasonPointer),
      details: details.join(" · "),
      meters,
      temperature: temperature === undefined ? undefined : formatValue(temperature, "celsius"),
      updateAvailable: updatePointer !== undefined && resolvePointer(item, updatePointer) === true,
      link: options.value.link ? itemLinkPath(options.value.link, item) : undefined,
    });
  }
  shown.sort(
    (first, second) =>
      AttentionRank[first.state] - AttentionRank[second.state] ||
      first.name.localeCompare(second.name),
  );
  return shown;
});
</script>

<template>
  <p v-if="tiles.length === 0" class="text-text-secondary">
    {{ options.emptyMessage ?? "No hosts yet." }}
  </p>
  <ul v-else class="grid grid-cols-[repeat(auto-fill,minmax(256px,1fr))] gap-3">
    <li
      v-for="tile in tiles"
      :key="tile.id"
      class="flex flex-col gap-3 rounded-card border p-3"
      :class="[
        StateTintClass[tile.state],
        tile.state === 'off' ? 'text-text-secondary' : 'text-text-2',
      ]"
    >
      <div class="flex items-center gap-2">
        <span
          class="flex size-control items-center justify-center rounded-card"
          :class="[
            StateTintClass[tile.state],
            isProblem(tile.state) ? StateTextClass[tile.state] : 'text-text-secondary',
          ]"
        >
          <IconGlyph name="host" />
        </span>
        <h3 class="min-w-0 flex-1 truncate text-heading font-semibold">
          <RouterLink
            v-if="tile.link"
            :to="tile.link"
            class="text-link hover:text-link-hover hover:underline"
            >{{ tile.name }}</RouterLink
          >
          <span v-else :class="tile.state === 'off' ? 'text-text-secondary' : 'text-text'">{{
            tile.name
          }}</span>
        </h3>
        <StateLabel :state="tile.state" />
      </div>
      <p
        v-if="tile.reason"
        class="text-secondary"
        :class="tile.state === 'off' ? 'text-text-secondary' : StateTextClass[tile.state]"
      >
        {{ tile.reason }}
      </p>
      <p v-if="tile.details" class="text-secondary text-text-secondary">{{ tile.details }}</p>
      <MeterBar
        v-for="meter in tile.meters"
        :key="meter.label"
        :label="meter.label"
        :ratio="meter.ratio"
        :state="meter.state"
      />
      <div
        v-if="tile.temperature || tile.updateAvailable"
        class="flex items-center gap-2 text-secondary"
      >
        <span v-if="tile.temperature" class="text-text-secondary"
          >Hottest <span class="font-medium text-text-2">{{ tile.temperature }}</span></span
        >
        <InformationalChip v-if="tile.updateAvailable" class="ml-auto"
          >↑ Update available</InformationalChip
        >
      </div>
    </li>
  </ul>
</template>
