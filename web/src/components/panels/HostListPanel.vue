<script setup lang="ts">
import { computed } from "vue";

import type { Panel } from "../../api/screen.gen";
import { AddHostAction, NoHostsMessage } from "../../hosts/addHost";
import { readHost } from "../../hosts/host";
import {
  HostColumns,
  hostRow,
  type HostRow,
  HostStates,
  HostTileParts,
  platformFilter,
} from "../../hosts/hostRows";
import { MetricsUnavailableMessage } from "../../hosts/metricsUnavailable";
import { optionsOf } from "../../screens/panelOptions";
import HostCell from "../host/HostCell.vue";
import HostTileBody from "../host/HostTileBody.vue";
import ListPage from "../list/ListPage.vue";
import BannerRegion from "../shared/BannerRegion.vue";
import PageBanner from "../shared/PageBanner.vue";

/**
 * The host list panel (internal): the hosts in the list pattern, as tiles
 * with their vital signs or as a table. Its data is the API's machines, which
 * it knows, so there is nothing to declare but the binding, and whether the
 * chosen filters are in the page's address (`?status=down&platform=linux`),
 * where a count of hosts can link to them.
 */
const properties = defineProps<{
  panel: Panel & { type: "hostList" };
  data: unknown;
  screenId: string;
  /** When the hub gave the data, in Unix milliseconds. */
  loadedAt: number;
}>();

const rows = computed(() => {
  const machines: unknown[] = Array.isArray(properties.data) ? properties.data : [];
  const hostRows: HostRow[] = [];
  for (const [machineIndex, machine] of machines.entries())
    hostRows.push(hostRow(readHost(machine), machineIndex));
  return hostRows;
});

const isMetricsUnavailable = computed(() => {
  for (const { host } of rows.value) if (host.isMetricsUnavailable) return true;
  return false;
});

const options = computed(() => optionsOf(properties.panel));
</script>

<template>
  <BannerRegion>
    <PageBanner
      v-if="isMetricsUnavailable"
      severity="warning"
      :message="MetricsUnavailableMessage"
    />
  </BannerRegion>
  <ListPage
    :keeps-filters-in-address="options.keepsFiltersInAddress"
    :list-id="`${screenId}.${panel.id}`"
    item-name="hosts"
    :columns="HostColumns"
    :rows="rows"
    :states="HostStates"
    :filters="[platformFilter]"
    default-layout="tiles"
    :tile-parts="HostTileParts"
    :empty-message="NoHostsMessage"
    :create-action="AddHostAction"
  >
    <template #tile="{ row, columns, part }">
      <HostTileBody :host="row.host" :columns="columns" :part="part" />
    </template>
    <template #cell="{ row, column, textWrapped }">
      <HostCell
        :host="row.host"
        :column-key="column.key"
        :loaded-at="loadedAt"
        :text-wrapped="textWrapped"
      />
    </template>
  </ListPage>
</template>
