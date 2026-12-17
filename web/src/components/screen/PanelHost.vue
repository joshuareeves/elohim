<script setup lang="ts">
import { useQuery } from "@tanstack/vue-query";
import { computed, onErrorCaptured, ref, watch } from "vue";
import { useRoute } from "vue-router";

import type { Panel, PanelType } from "../../api/screen.gen";
import { type ResolvedBinding, resolveBinding } from "../../screens/bindings";
import {
  checkedMetricsSeries,
  PanelLoadError,
  useScreenDataSources,
} from "../../screens/dataSources";
import { type MetricsSeries, pointsPerSeries, rangeMilliseconds } from "../../screens/metrics";
import { isPanelOf } from "../../screens/panelOptions";
import { resolvePointer } from "../../screens/pointer";
import BannerPanel from "../panels/BannerPanel.vue";
import ChartPanel from "../panels/ChartPanel.vue";
import CodePanel from "../panels/CodePanel.vue";
import FormPanel from "../panels/FormPanel.vue";
import GroupedTemperaturesPanel from "../panels/GroupedTemperaturesPanel.vue";
import HeaderActionPanel from "../panels/HeaderActionPanel.vue";
import HostTilesPanel from "../panels/HostTilesPanel.vue";
import HotSpotsPanel from "../panels/HotSpotsPanel.vue";
import NeedsAttentionPanel from "../panels/NeedsAttentionPanel.vue";
import StatPanel from "../panels/StatPanel.vue";
import SummaryStripPanel from "../panels/SummaryStripPanel.vue";
import TablePanel from "../panels/TablePanel.vue";
import PanelCard, { type PanelStatus } from "./PanelCard.vue";

/**
 * One declared panel: resolves its binding against the page's route, fetches
 * it through TanStack Query, and shows the panel's type with its own
 * loading, empty and error states. Each panel loads and fails on its own, so
 * one failing panel never breaks the screen, even one that fails to render.
 * A panel that fails to refetch keeps what it loaded, with a quiet notice.
 * A form or header action bound to a capability runs it on demand instead
 * of on load; a data panel bound to a (read-only) capability runs it on load
 * but never retries or refetches on focus or reconnect by itself. The
 * `live` topic isn't followed yet (the live client is task 10d).
 */
const properties = defineProps<{ screenId: string; panel: Panel }>();

const route = useRoute();
const sources = useScreenDataSources();

const resolved = computed(() => resolveBinding(properties.panel, route.params));

const actionTypes = new Set<PanelType>(["form", "headerAction"]);
const runsOnDemand = computed(
  () => resolved.value.kind === "capability" && actionTypes.has(properties.panel.type),
);
const loadsOnMount = computed(
  () =>
    resolved.value.kind !== "none" && resolved.value.kind !== "unresolved" && !runsOnDemand.value,
);

interface PanelData {
  data?: unknown;
  series?: MetricsSeries[];
}

async function load(binding: ResolvedBinding, signal: AbortSignal): Promise<PanelData> {
  switch (binding.kind) {
    case "api": {
      const response = await sources.fetchOperation(binding.request, signal);
      return { data: resolvePointer(response, binding.pointer) };
    }
    case "metrics": {
      const to = Date.now();
      const answer = await sources.fetchMetrics(
        {
          panelId: properties.panel.id,
          machineId: binding.machineId,
          series: binding.series,
          labels: binding.labels,
          from: to - rangeMilliseconds[binding.range],
          to,
          points: pointsPerSeries,
        },
        signal,
      );
      return { series: checkedMetricsSeries(answer) };
    }
    case "capability":
      // Belt and braces: a form or header action runs its capability only
      // with what the user entered, when clicked, never as a load.
      if (runsOnDemand.value) throw new Error("an action's capability never loads as data");
      // A data panel bound to a (read-only) capability shows what it returns for no input.
      return { data: await sources.runCapability({ ...binding.request, input: {} }) };
    case "none":
    case "unresolved":
      return {};
  }
}

// Capabilities run on the agent: only the user's Retry (and the reconnect
// refetch, AC 13) runs one again. Options follow the current binding, so a
// panel whose binding changes gets the options of its new one.
const query = useQuery(
  computed(() => ({
    queryKey: ["panel", properties.screenId, properties.panel.id, resolved.value],
    queryFn: ({ signal }: { signal: AbortSignal }) => load(resolved.value, signal),
    enabled: loadsOnMount.value,
    ...(resolved.value.kind === "capability"
      ? { retry: false, refetchOnWindowFocus: false, refetchOnReconnect: false }
      : {}),
  })),
);

// A failure that isn't a PanelLoadError is a bug, not the hub's answer: the
// panel shows a plain reason, and the error goes to the console for whoever
// debugs it.
watch(query.error, (failure) => {
  if (failure !== null && !(failure instanceof PanelLoadError)) console.error(failure);
});

const listTypes = new Set<PanelType>(["table", "hostTiles", "needsAttention"]);
const shapeProblem = computed(() => {
  const data = query.data.value?.data;
  return listTypes.has(properties.panel.type) && data !== undefined && !Array.isArray(data)
    ? "The hub sent something other than a list."
    : undefined;
});

// A panel that throws while rendering shows its error state instead of
// breaking the page around it; the error is a bug, so it's logged.
const renderError = ref<unknown>();
onErrorCaptured((failure) => {
  console.error(failure);
  renderError.value = failure;
  return false;
});

function loadReason(failure: Error | null): string {
  return failure instanceof PanelLoadError ? failure.message : "Something went wrong loading it.";
}

const hasData = computed(() => query.data.value !== undefined);

const status = computed<PanelStatus>(() => {
  if (resolved.value.kind === "unresolved" || renderError.value !== undefined) return "error";
  if (!loadsOnMount.value) return "ready";
  if ((query.isError.value && !hasData.value) || shapeProblem.value !== undefined) return "error";
  return query.isPending.value ? "loading" : "ready";
});

const errorReason = computed(() => {
  if (resolved.value.kind === "unresolved") return resolved.value.reason;
  if (renderError.value !== undefined) return "Something went wrong in this panel.";
  return shapeProblem.value ?? loadReason(query.error.value);
});

// A refetch that failed after a load: the panel keeps its data and says so.
const staleReason = computed(() =>
  query.isError.value && hasData.value ? loadReason(query.error.value) : undefined,
);

const run = computed(() => {
  const binding = resolved.value;
  if (!runsOnDemand.value || binding.kind !== "capability") return undefined;
  return (input: Record<string, unknown>) => sources.runCapability({ ...binding.request, input });
});

const framedTypes = new Set<PanelType>([
  "stat",
  "chart",
  "form",
  "code",
  "needsAttention",
  "hotSpots",
  "groupedTemperatures",
]);

// A banner says what's wrong in its own words; it has no heading of its own.
const shownTitle = computed(() =>
  properties.panel.type === "banner" && status.value !== "error"
    ? undefined
    : properties.panel.title,
);

// Trying again can't fix an address that lacks what the panel needs.
const retryDisabledReason = computed(() =>
  resolved.value.kind === "unresolved"
    ? "Trying again won't help: the page's address lacks what this panel needs."
    : undefined,
);

// Retry loads again only what loads on mount: TanStack's refetch would also
// run a disabled query, which for a form or header action means running its
// capability without the user's input.
function retry() {
  renderError.value = undefined;
  if (loadsOnMount.value) void query.refetch();
}
</script>

<template>
  <HeaderActionPanel
    v-if="isPanelOf(panel, 'headerAction')"
    :panel="panel"
    :data="query.data.value?.data"
    :status="status"
    :error-reason="errorReason"
    :run="run"
    :retry-disabled-reason="retryDisabledReason"
    :data-panel="panel.id"
    @retry="retry"
  />
  <PanelCard
    v-else
    :title="shownTitle"
    :status="status"
    :error-reason="errorReason"
    :framed="framedTypes.has(panel.type)"
    :quiet-while-loading="panel.type === 'banner'"
    :retry-disabled-reason="retryDisabledReason"
    :stale-reason="staleReason"
    :data-panel="panel.id"
    @retry="retry"
  >
    <SummaryStripPanel
      v-if="isPanelOf(panel, 'summaryStrip')"
      :panel="panel"
      :data="query.data.value?.data"
    />
    <TablePanel
      v-else-if="isPanelOf(panel, 'table')"
      :panel="panel"
      :data="query.data.value?.data"
      :screen-id="screenId"
    />
    <StatPanel
      v-else-if="isPanelOf(panel, 'stat')"
      :panel="panel"
      :data="query.data.value?.data"
      :series="query.data.value?.series"
    />
    <ChartPanel
      v-else-if="isPanelOf(panel, 'chart')"
      :panel="panel"
      :series="query.data.value?.series"
    />
    <FormPanel
      v-else-if="isPanelOf(panel, 'form')"
      :panel="panel"
      :data="query.data.value?.data"
      :run="run"
    />
    <BannerPanel
      v-else-if="isPanelOf(panel, 'banner')"
      :panel="panel"
      :data="query.data.value?.data"
    />
    <CodePanel v-else-if="isPanelOf(panel, 'code')" :panel="panel" :data="query.data.value?.data" />
    <HostTilesPanel
      v-else-if="isPanelOf(panel, 'hostTiles')"
      :panel="panel"
      :data="query.data.value?.data"
    />
    <NeedsAttentionPanel
      v-else-if="isPanelOf(panel, 'needsAttention')"
      :panel="panel"
      :data="query.data.value?.data"
    />
    <HotSpotsPanel
      v-else-if="isPanelOf(panel, 'hotSpots')"
      :panel="panel"
      :data="query.data.value?.data"
    />
    <GroupedTemperaturesPanel
      v-else-if="isPanelOf(panel, 'groupedTemperatures')"
      :panel="panel"
      :series="query.data.value?.series"
    />
  </PanelCard>
</template>
