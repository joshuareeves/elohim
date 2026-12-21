<script setup lang="ts">
import { computed } from "vue";

import type { Host } from "../../hosts/host";
import type { HostColumnKey } from "../../hosts/hostRows";
import type { ListColumn } from "../../lists/listModel";
import MeterBar from "../shared/MeterBar.vue";
import ZoneChip from "../shared/ZoneChip.vue";
import TemperatureRow from "./TemperatureRow.vue";
import UpdateChip from "./UpdateChip.vue";

/**
 * One part (`HostTileParts`) of a host's tile under its name, state and
 * reason, with the fields the View menu leaves in `columns`. The meters keep
 * their place without a value; the rest is left out.
 */
const properties = defineProps<{ host: Host; columns: ListColumn[]; part: string }>();

const shownKeys = computed(() => {
  const keys = new Set<string>();
  for (const column of properties.columns) keys.add(column.key);
  return keys;
});

function isShown(key: HostColumnKey): boolean {
  return shownKeys.value.has(key);
}
</script>

<template>
  <div
    v-if="part === 'machine'"
    class="flex flex-col items-start gap-1 text-secondary text-text-secondary"
  >
    <p v-if="host.hardware && isShown('hardware')" class="line-clamp-2 wrap-anywhere">
      {{ host.hardware }}
    </p>
    <p v-if="host.os && isShown('os')" class="line-clamp-2 wrap-anywhere">{{ host.os }}</p>
    <div
      v-if="(host.zone && isShown('zone')) || (host.update && isShown('update'))"
      class="mt-1 flex max-w-full flex-wrap gap-2"
    >
      <!-- Above the name's link, which covers the tile, so that a cut name shows its tooltip. -->
      <ZoneChip
        v-if="host.zone && isShown('zone')"
        class="relative max-w-full"
        :name="host.zone.name"
        :exposed="host.zone.exposed"
      />
      <UpdateChip v-if="host.update && isShown('update')" :update="host.update" />
    </div>
  </div>
  <div v-else-if="part === 'meters'" class="flex flex-col gap-2">
    <MeterBar v-if="isShown('cpu')" label="CPU" :ratio="host.cpu?.value" :state="host.cpu?.state" />
    <MeterBar
      v-if="isShown('memory')"
      label="Memory"
      :ratio="host.memory?.value"
      :state="host.memory?.state"
    />
    <MeterBar
      v-if="isShown('disk')"
      label="Disk"
      :detail="host.disk?.name"
      :ratio="host.disk?.value"
      :state="host.disk?.state"
    />
  </div>
  <TemperatureRow
    v-else-if="part === 'temperature' && host.temperature && isShown('temperature')"
    :temperature="host.temperature"
  />
</template>
