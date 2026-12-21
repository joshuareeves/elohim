<script setup lang="ts">
import { computed } from "vue";

import type { ListColumn, ListRow } from "../../lists/listModel";
import { NewZoneAction, NoZonesMessage, readZone, type Zone } from "../../zones/zone";
import ListPage from "../list/ListPage.vue";
import ZoneChip from "../shared/ZoneChip.vue";

/**
 * The Zones list (internal): the zones in the list pattern, as a table, for
 * things without health (style guide §4), sorted by name. Each has its chip as
 * it looks on hosts. Its data is the API's zones, which it knows, so there is
 * nothing to declare but the binding.
 */
const properties = defineProps<{ data: unknown; screenId: string; panelId: string }>();

const ZoneColumns: ListColumn[] = [
  { key: "chip", label: "Chip" },
  { key: "exposed", label: "Exposed" },
  { key: "hosts", label: "Hosts" },
];

interface ZoneRow extends ListRow {
  zone: Zone;
}

const rows = computed(() => {
  const zones: unknown[] = Array.isArray(properties.data) ? properties.data : [];
  const zoneRows: ZoneRow[] = [];
  for (const answer of zones) {
    const zone = readZone(answer);
    if (zone === undefined) continue;
    zoneRows.push({
      id: zone.id,
      name: zone.name,
      link: zone.link,
      // Never shown: a zone has no health.
      state: "healthy",
      values: { exposed: zone.exposed ? "Yes" : "No", hosts: String(zone.machineCount) },
      sortValues: { chip: zone.name, exposed: zone.exposed ? 1 : 0, hosts: zone.machineCount },
      searchText: zone.name,
      zone,
    });
  }
  return zoneRows;
});
</script>

<template>
  <ListPage
    :list-id="`${screenId}.${panelId}`"
    item-name="zones"
    :columns="ZoneColumns"
    :rows="rows"
    :tiles-allowed="false"
    is-without-health
    :empty-message="NoZonesMessage"
    :create-action="NewZoneAction"
  >
    <template #cell="{ row, column }">
      <ZoneChip
        v-if="column.key === 'chip'"
        class="max-w-cell"
        :name="row.zone.name"
        :exposed="row.zone.exposed"
      />
      <template v-else>{{ row.values[column.key] }}</template>
    </template>
  </ListPage>
</template>
