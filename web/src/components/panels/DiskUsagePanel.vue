<script setup lang="ts">
import { computed } from "vue";

import type { Panel } from "../../api/screen.gen";
import { stateOf, useMeterThresholds } from "../../screens/meterThresholds";
import type { MetricsHistory } from "../../screens/metrics";
import { formatValue } from "../../screens/values";
import type { ChartLine } from "../chart/chartModel";
import { timeFormatOf } from "../chart/chartReading";
import { useChartTimeSpan } from "../chart/chartSection";
import ChartView from "../chart/ChartView.vue";
import AppTooltip from "../shared/AppTooltip.vue";
import MeterBar from "../shared/MeterBar.vue";
import { mountUsages, type UsageHistory } from "./diskUsage";
import MissingThresholdsNotice from "./MissingThresholdsNotice.vue";
import { NoDataText } from "./noData";

/**
 * The disk usage panel (internal): a row for each mount, in the order of
 * their paths, with a meter in the state that the hub's thresholds give it,
 * the space used of the total, and a small line of its history on the
 * section's time axis. What each says about now comes from `lastHour`, which is
 * the shown `history` itself if it isn't given. A mount without a current value
 * has no meter, and says when it was last seen.
 */
const properties = defineProps<{
  panel: Panel & { type: "diskUsage" };
  history?: MetricsHistory;
  lastHour?: UsageHistory;
}>();

const timeSpan = useChartTimeSpan(() => properties.history);
const { thresholds, isLoading, failureReason, retry } = useMeterThresholds(() => "disk");

const DayMilliseconds = 86_400_000;
const timeFormat = computed(() => {
  const { from, to } = timeSpan.value ?? { from: 0, to: 0 };
  return timeFormatOf(to - from >= DayMilliseconds);
});

const rows = computed(() => {
  const shown = [];
  if (properties.history === undefined) return [];
  const shownHistory = { history: properties.history, timeSpan: timeSpan.value };
  for (const { mount, points, newest, isCurrent } of mountUsages(
    shownHistory,
    properties.lastHour ?? shownHistory,
  )) {
    const history: ChartLine = {
      key: mount,
      name: mount,
      color: "text-2",
      mirrored: false,
      stacked: false,
      hasThresholds: true,
      points,
    };
    shown.push({
      mount,
      isCurrent,
      ratio: newest.average,
      state: stateOf(newest.average, thresholds.value),
      amounts: `${formatValue(newest.share?.amount ?? 0, "bytes")} of ${formatValue(newest.share?.total ?? 0, "bytes")}`,
      lastSeen: timeFormat.value.format(newest.time),
      lines: [history],
    });
  }
  return shown;
});
</script>

<template>
  <p v-if="rows.length === 0" class="text-text-secondary">{{ NoDataText }}</p>
  <!-- Without their states for a moment, full disks would look like the others. -->
  <p v-else-if="isLoading" role="status" class="text-text-secondary">Loading…</p>
  <template v-else>
    <MissingThresholdsNotice v-if="failureReason" :reason="failureReason" @retry="retry" />
    <ul class="@container flex flex-col divide-y divide-divider">
      <li
        v-for="row in rows"
        :key="row.mount"
        class="grid grid-cols-1 items-center gap-x-6 gap-y-2 py-3 first:pt-0 last:pb-0 @md:grid-cols-2"
        data-mount
      >
        <div class="flex min-w-0 flex-col gap-1">
          <template v-if="row.isCurrent">
            <MeterBar :label="row.mount" :ratio="row.ratio" :state="row.state" />
            <p class="text-secondary text-text-secondary">{{ row.amounts }}</p>
          </template>
          <template v-else>
            <AppTooltip :text="row.mount" only-when-cut>
              <p class="truncate text-secondary text-text-secondary">{{ row.mount }}</p>
            </AppTooltip>
            <p class="text-secondary text-text-2">
              No current value. Last seen {{ row.lastSeen }}.
            </p>
          </template>
        </div>
        <ChartView
          :lines="row.lines"
          unit="ratio"
          share-unit="bytes"
          :thresholds="[]"
          :highest="1"
          :label="`${panel.title ?? 'Disk usage'} of ${row.mount}`"
          is-compact
        />
      </li>
    </ul>
  </template>
</template>
