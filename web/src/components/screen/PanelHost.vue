<script setup lang="ts">
import { useQuery, useQueryClient } from "@tanstack/vue-query";
import { computed, onErrorCaptured, onScopeDispose, ref, watch } from "vue";
import { useRoute } from "vue-router";

import type { Topic } from "../../api/live.gen";
import type { Panel, PanelType } from "../../api/screen.gen";
import { useLiveChannel } from "../../live/liveChannel";
import { readMetricSamples, readModuleEvent } from "../../live/liveMessages";
import { type ResolvedBinding, resolveBinding } from "../../screens/bindings";
import {
  checkedMetricsHistory,
  PanelLoadError,
  useScreenDataSources,
} from "../../screens/dataSources";
import { appendSamples, type PanelLiveTopics, resolveLiveTopics } from "../../screens/liveUpdates";
import { type MetricsHistory, PointsPerSeries, RangeMilliseconds } from "../../screens/metrics";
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
 * but never retries or refetches on focus or reconnect by itself.
 *
 * A panel with a `live` field follows its topics on the tab's live channel
 * while it's mounted, and updates in place: metric samples are appended to
 * a metrics-bound panel's series (within its range); any other event
 * refetches the panel's binding, keeping what it shows meanwhile. It also
 * refetches once the hub acknowledges its topic's subscription, so a change
 * between its first fetch and the subscription isn't missed. Refetches are
 * coalesced: one in flight, at most one more after it. A capability-bound
 * panel ignores events and acknowledgments: only Retry and the reconnect
 * refetch run a capability again. Every panel that loads on mount refetches
 * once the live channel is back after a drop, to catch up with what it
 * missed; a form's or header action's capability never runs that way.
 */
const properties = defineProps<{ screenId: string; panel: Panel }>();

const route = useRoute();
const sources = useScreenDataSources();

const resolved = computed(() => resolveBinding(properties.panel, route.params));

const ActionTypes = new Set<PanelType>(["form", "headerAction"]);
const runsOnDemand = computed(
  () => resolved.value.kind === "capability" && ActionTypes.has(properties.panel.type),
);
const loadsOnMount = computed(
  () =>
    resolved.value.kind !== "none" && resolved.value.kind !== "unresolved" && !runsOnDemand.value,
);

interface PanelData {
  data?: unknown;
  /** A metrics binding's history, with the live samples since it was fetched. */
  history?: MetricsHistory;
  /** The same history as it was fetched. */
  fetched?: MetricsHistory;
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
          from: to - RangeMilliseconds[binding.range],
          to,
          points: PointsPerSeries,
        },
        signal,
      );
      const history = checkedMetricsHistory(answer);
      return { history, fetched: history };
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

const queryKey = computed(() => [
  "panel",
  properties.screenId,
  properties.panel.id,
  resolved.value,
]);

// Capabilities run on the agent: only the user's Retry (and the reconnect
// refetch, AC 13) runs one again. Options follow the current binding, so a
// panel whose binding changes gets the options of its new one.
const query = useQuery(
  computed(() => ({
    queryKey: queryKey.value,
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

const queryClient = useQueryClient();
const live = useLiveChannel();

// The refetch refetchInPlace started, while it runs, and whether another
// was asked for meanwhile.
let refetchInFlight: Promise<void> | undefined;
let isRefetchQueued = false;

// Refetches what loads on mount, in place: TanStack keeps the data shown
// until the answer is in. A disabled query (an action's capability) isn't
// run by invalidation. Refetches are coalesced, however many events ask for
// them: a fetch in flight is never aborted, and at most one more follows it,
// started once it's done, so it has every change asked about.
function refetchInPlace() {
  if (!loadsOnMount.value) return;
  if (refetchInFlight !== undefined) {
    isRefetchQueued = true;
    return;
  }
  // A fetch already running (the first load, say) may have been answered
  // before this change: let it finish, then fetch again.
  isRefetchQueued = queryClient.isFetching({ queryKey: queryKey.value, exact: true }) > 0;
  refetchInFlight = queryClient
    .invalidateQueries({ queryKey: queryKey.value, exact: true }, { cancelRefetch: false })
    .finally(() => {
      refetchInFlight = undefined;
      if (!isRefetchQueued) return;
      isRefetchQueued = false;
      refetchInPlace();
    });
}

// What a panel does once a topic's subscribe is acknowledged: refetch, so
// it has whatever changed before (task 10d ruling). A capability runs again
// only on Retry and reconnect.
function refetchUnlessCapability() {
  if (resolved.value.kind !== "capability") refetchInPlace();
}

function isNarrowedAway(following: PanelLiveTopics, data: Record<string, unknown>): boolean {
  if (following.module === undefined && following.event === undefined) return false;
  const emitted = readModuleEvent(data);
  return (
    emitted === undefined ||
    (following.module !== undefined && emitted.module !== following.module) ||
    (following.event !== undefined && emitted.event !== following.event)
  );
}

// Samples dated outside the range (a browser clock behind the hub's makes
// every one "in the future") are dropped silently but for one warning per
// panel, so a slow clock can't flood the console.
let hasWarnedOfSampleDates = false;

function applyLiveEvent(topic: Topic, data: Record<string, unknown>, following: PanelLiveTopics) {
  const binding = resolved.value;
  if (!loadsOnMount.value || binding.kind === "capability") return;
  if (topic.kind === "moduleEvents" && isNarrowedAway(following, data)) return;
  if (topic.kind !== "metricSamples" || binding.kind !== "metrics") {
    refetchInPlace();
    return;
  }
  // A series the binding doesn't show: what it shows may still depend on it.
  if (!binding.series.includes(topic.series)) {
    refetchInPlace();
    return;
  }
  const samples = readMetricSamples(data);
  if (samples === undefined) {
    console.warn(`The hub sent samples of ${topic.series} the UI can't read; they were dropped.`);
    return;
  }
  const current = queryClient.getQueryData<PanelData>(queryKey.value);
  if (current?.history === undefined) return;
  const appended = appendSamples(
    current.history.series,
    topic.series,
    samples,
    binding.labels,
    RangeMilliseconds[binding.range],
    Date.now(),
  );
  queryClient.setQueryData<PanelData>(queryKey.value, {
    ...current,
    history: { ...current.history, series: appended.series },
  });
  if (appended.samplesOutOfRange > 0 && !hasWarnedOfSampleDates) {
    hasWarnedOfSampleDates = true;
    console.warn(
      `The hub sent samples of ${topic.series} dated outside the panel's range, so they were dropped; ` +
        "if the panel stops moving, check this computer's clock against the hub's. " +
        "(Said once per panel.)",
    );
  }
}

const liveTopics = computed(() => resolveLiveTopics(properties.panel, route.params));
// The route's params object changes on every navigation; follow again only
// when the topics do.
const liveTopicsKey = computed(() => JSON.stringify(liveTopics.value));
watch(
  liveTopicsKey,
  (topicsKey, previousTopicsKey, onCleanup) => {
    const following = liveTopics.value;
    const stops: (() => void)[] = [];
    for (const topic of following.topics) {
      stops.push(
        live.follow(
          topic,
          (data) => {
            applyLiveEvent(topic, data, following);
          },
          refetchUnlessCapability,
        ),
      );
    }
    onCleanup(() => {
      for (const stop of stops) stop();
    });
  },
  { immediate: true },
);
onScopeDispose(live.onResubscribed(refetchInPlace));

const ListTypes = new Set<PanelType>(["table", "hostTiles", "needsAttention"]);
const shapeProblem = computed(() => {
  const data = query.data.value?.data;
  return ListTypes.has(properties.panel.type) && data !== undefined && !Array.isArray(data)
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

const FramedTypes = new Set<PanelType>([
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
    :framed="FramedTypes.has(panel.type)"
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
      :series="query.data.value?.history?.series"
    />
    <ChartPanel
      v-else-if="isPanelOf(panel, 'chart')"
      :panel="panel"
      :history="query.data.value?.history"
      :fetched="query.data.value?.fetched"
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
      :history="query.data.value?.history"
      :fetched="query.data.value?.fetched"
    />
  </PanelCard>
</template>
