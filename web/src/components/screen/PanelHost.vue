<script setup lang="ts">
import { hashKey, type Query, type QueryKey, useQuery, useQueryClient } from "@tanstack/vue-query";
import { computed, onErrorCaptured, onScopeDispose, ref, watch } from "vue";
import { useRoute } from "vue-router";

import type { Topic } from "../../api/live.gen";
import type { Panel, PanelType } from "../../api/screen.gen";
import { readBackups } from "../../backups/backups";
import { readOverview } from "../../hosts/overview";
import { readRestoreNotice } from "../../hosts/restoreNotice";
import { useLiveChannel } from "../../live/liveChannel";
import { readMetricSamples, readModuleEvent } from "../../live/liveMessages";
import { type ResolvedBinding, resolveBinding, resolveParameters } from "../../screens/bindings";
import {
  checkedMetricsHistory,
  PanelLoadError,
  useScreenDataSources,
} from "../../screens/dataSources";
import { appendSamples, type PanelLiveTopics, resolveLiveTopics } from "../../screens/liveUpdates";
import {
  type MetricsHistory,
  type MetricsRange,
  PointsPerSeries,
  RangeMilliseconds,
} from "../../screens/metrics";
import { operationKey, untilRefetch } from "../../screens/operationQueries";
import { useOperationSave } from "../../screens/operationSaves";
import { moduleIdOf } from "../../screens/modulePanels";
import { isPanelOf, optionsOf } from "../../screens/panelOptions";
import { resolvePointer } from "../../screens/pointer";
import { hasGivenUp } from "../../screens/queryClient";
import { CurrentStateRange, LiveRange, RefetchMilliseconds } from "../../screens/ranges";
import { refetchSoon } from "../../screens/refetchSoon";
import type { TimeSpan } from "../chart/chartModel";
import { provideShownRange, useChartSection } from "../chart/chartSection";
import BannerPanel from "../panels/BannerPanel.vue";
import ChartPanel from "../panels/ChartPanel.vue";
import CodePanel from "../panels/CodePanel.vue";
import DeveloperModePanel from "../panels/DeveloperModePanel.vue";
import type { UsageHistory } from "../panels/diskUsage";
import DiskUsagePanel from "../panels/DiskUsagePanel.vue";
import FormPanel from "../panels/FormPanel.vue";
import GroupedTemperaturesPanel from "../panels/GroupedTemperaturesPanel.vue";
import HeaderActionPanel from "../panels/HeaderActionPanel.vue";
import HostBannersPanel from "../panels/HostBannersPanel.vue";
import HostEnrollmentPanel from "../panels/HostEnrollmentPanel.vue";
import HostHeaderPanel from "../panels/HostHeaderPanel.vue";
import HostListPanel from "../panels/HostListPanel.vue";
import HostModulesPanel from "../panels/HostModulesPanel.vue";
import HostTokenPanel from "../panels/HostTokenPanel.vue";
import HubBackupPanel from "../panels/HubBackupPanel.vue";
import HubRestorePanel from "../panels/HubRestorePanel.vue";
import ModuleOriginPanel from "../panels/ModuleOriginPanel.vue";
import OverviewPanel from "../panels/OverviewPanel.vue";
import ReleaseStatusPanel from "../panels/ReleaseStatusPanel.vue";
import RestoreNoticePanel from "../panels/RestoreNoticePanel.vue";
import StatPanel from "../panels/StatPanel.vue";
import StoredFormPanel from "../panels/StoredFormPanel.vue";
import SummaryStripPanel from "../panels/SummaryStripPanel.vue";
import TablePanel from "../panels/TablePanel.vue";
import ZoneChipPanel from "../panels/ZoneChipPanel.vue";
import ZoneHeaderPanel from "../panels/ZoneHeaderPanel.vue";
import ZoneListPanel from "../panels/ZoneListPanel.vue";
import PanelCard, { type PanelStatus } from "./PanelCard.vue";
import PanelDetails from "./PanelDetails.vue";
import { useIsObjectQuery, usePageObject } from "./screenObject";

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
 * A panel bound to metrics shows the range picked for its section, if the
 * section has a picker. It refetches by itself, every minute or every 5
 * (`RefetchMilliseconds`), and follows its samples only at 1 h. After another
 * range is picked it stays as it was, with the time axis it had, until the new
 * data is there. One that the hub gave up says so and waits for Retry. A panel
 * that the declaration wants left out without data isn't there at all then,
 * but goes on fetching and following, so it comes back with its data.
 *
 * A panel with a `live` field follows its topics on the tab's live channel
 * while it's mounted, and updates in place: metric samples are appended to
 * a metrics-bound panel's series (within its range); any other event
 * refetches the panel's binding, keeping what it shows meanwhile. It also
 * refetches once the hub acknowledges its topic's subscription, so a change
 * between its first fetch and the subscription isn't missed. Refetches are
 * coalesced (`refetchSoon`). A capability-bound panel ignores events and
 * acknowledgments: only Retry and the reconnect refetch run a capability
 * again. Every panel that loads on mount refetches once the live channel is
 * back after a drop, to catch up with what it missed; a form's or header
 * action's capability never runs that way.
 *
 * A form for stored values saves through here, so that what the hub then has
 * reaches every panel (`useOperationSave`).
 *
 * The panels of a screen bound to the same operation with the same parameters
 * share one query: one request, whose answer they all show the same moment of,
 * each its own part. An API binding can also say how often to refetch while
 * the page is shown. On an object's page, what is bound to the object neither
 * reads it again as it mounts nor says that it couldn't be refreshed: the page
 * does both for all. `isDetail` is for a chart in another panel's card
 * (`PanelDetails`).
 *
 * A module's panel (`moduleIdOf`) is drawn within its card, whatever its text,
 * and runs nothing while the page's host isn't up: its buttons say so. One
 * outside its module's section has the module's ID on its card
 * (`shownModuleId`). A host's header gets the module's header actions in its
 * `actions` slot.
 *
 * It emits whether its card is left out, and whether its details are open,
 * which decide how the cards beside it are laid out.
 */
const properties = defineProps<{
  screenId: string;
  panel: Panel;
  isDetail?: boolean;
  /** The module whose ID the card shows, for a module's card outside the module's section. */
  shownModuleId?: string;
}>();
const emit = defineEmits<{ omit: [isOmitted: boolean]; toggleDetails: [areOpen: boolean] }>();

const route = useRoute();
const sources = useScreenDataSources();

const section = useChartSection();

const resolved = computed(() =>
  resolveBinding(properties.panel, route.params, section?.range.value),
);

const ActionTypes = new Set<PanelType>(["form", "headerAction"]);
const runsOnDemand = computed(
  () => resolved.value.kind === "capability" && ActionTypes.has(properties.panel.type),
);
const loadsOnMount = computed(
  () =>
    resolved.value.kind !== "none" && resolved.value.kind !== "unresolved" && !runsOnDemand.value,
);

interface PanelData {
  /** An operation's whole answer, or a capability's. */
  data?: unknown;
  /** A metrics binding's history, with the live samples since it was fetched. */
  history?: MetricsHistory;
  /** The same history as it was fetched. */
  fetched?: MetricsHistory;
  /** The range the history is of. */
  range?: MetricsRange;
  /** The last hour of a panel that also says how things are now, if its history is of another range. */
  lastHour?: UsageHistory;
}

type MetricsRequest = ResolvedBinding & { kind: "metrics" };

async function fetchHistory(
  { machineId, series, labels }: MetricsRequest,
  { from, to }: TimeSpan,
  signal: AbortSignal,
): Promise<MetricsHistory> {
  const panelId = properties.panel.id;
  const points = PointsPerSeries;
  return checkedMetricsHistory(
    await sources.fetchMetrics({ panelId, machineId, series, labels, from, to, points }, signal),
  );
}

async function loadHistories(binding: MetricsRequest, signal: AbortSignal): Promise<PanelData> {
  const to = Date.now();
  const { range } = binding;
  const loading = fetchHistory(binding, { from: to - RangeMilliseconds[range], to }, signal);
  if (properties.panel.type !== "diskUsage" || range === CurrentStateRange) {
    const history = await loading;
    return { history, fetched: history, range };
  }
  const timeSpan = { from: to - RangeMilliseconds[CurrentStateRange], to };
  const [history, currentHistory] = await Promise.all([
    loading,
    fetchHistory(binding, timeSpan, signal),
  ]);
  return { history, fetched: history, range, lastHour: { history: currentHistory, timeSpan } };
}

async function load(binding: ResolvedBinding, signal: AbortSignal): Promise<PanelData> {
  switch (binding.kind) {
    case "api":
      return { data: await sources.fetchOperation(binding.request, signal) };
    case "metrics":
      return loadHistories(binding, signal);
    case "capability":
      // Belt and braces: a form or header action runs its capability only
      // with what the user entered, when clicked, never as a load.
      if (runsOnDemand.value) throw new Error("an action's capability never loads as data");
      // A data panel bound to a (read-only) capability shows what it returns for no input.
      return { data: (await sources.runCapability({ ...binding.request, input: {} })).result };
    case "none":
    case "unresolved":
      return {};
  }
}

const queryKey = computed<QueryKey>(() => {
  const binding = resolved.value;
  // Not the panel, its pointer or its interval: those that ask the same share the answer.
  if (binding.kind === "api") return operationKey(properties.screenId, binding.request);
  if (binding.kind === "metrics") {
    const { range, ...asked } = binding;
    return ["metrics", properties.screenId, properties.panel.id, asked, range];
  }
  return ["panel", properties.screenId, properties.panel.id, binding];
});

const isObjectQuery = useIsObjectQuery();
const showsObject = computed(() => isObjectQuery(queryKey.value));

/** Whether two keys ask for the same, but for the range of a metrics binding. */
function differInRangeOnly(first: QueryKey, second: QueryKey): boolean {
  return (
    first[0] === "metrics" &&
    second[0] === "metrics" &&
    hashKey(first.slice(0, -1)) === hashKey(second.slice(0, -1))
  );
}

const refetchInterval = computed(() => {
  const binding = resolved.value;
  if (binding.kind === "api") return binding.refetchIntervalMilliseconds;
  return binding.kind === "metrics" ? RefetchMilliseconds[binding.range] : undefined;
});

// Capabilities run on the agent: only the user's Retry (and the reconnect
// refetch, AC 13) runs one again. Options follow the current binding, so a
// panel whose binding changes gets the options of its new one.
// The interval counts for every panel that shows the query at once, so panels
// that share a query share its refetches. TanStack skips them while the page is
// hidden, and refetches once it's shown again.
const query = useQuery(
  computed(() => ({
    queryKey: queryKey.value,
    queryFn: ({ signal }: { signal: AbortSignal }) => load(resolved.value, signal),
    enabled: loadsOnMount.value,
    refetchInterval: (shown: Query<PanelData>) => untilRefetch(shown, refetchInterval.value),
    refetchOnMount: !showsObject.value,
    refetchOnWindowFocus: ({ state }: Query<PanelData>) => !hasGivenUp(state),
    // The same chart over the range before, and never another host's.
    placeholderData: (shown: PanelData | undefined, shownQuery?: Query<PanelData>) =>
      shownQuery !== undefined && differInRangeOnly(shownQuery.queryKey, queryKey.value)
        ? shown
        : undefined,
    ...(resolved.value.kind === "capability"
      ? { retry: false, refetchOnWindowFocus: false, refetchOnReconnect: false }
      : {}),
  })),
);

provideShownRange(() => query.data.value?.range);

/** What the panel shows of a data answer: its own part of it. */
const panelData = computed(() => {
  const binding = resolved.value;
  const answer = query.data.value?.data;
  return binding.kind === "api" ? resolvePointer(answer, binding.pointer) : answer;
});

// A failure that isn't a PanelLoadError is a bug, not the hub's answer: the
// panel shows a plain reason, and the error goes to the console for whoever
// debugs it.
watch(query.error, (failure) => {
  if (failure !== null && !(failure instanceof PanelLoadError)) console.error(failure);
});

const queryClient = useQueryClient();
const live = useLiveChannel();

// Refetches what loads on mount, and never an action's capability.
function refetchInPlace() {
  if (loadsOnMount.value) refetchSoon(queryClient, queryKey.value);
}

// Refetches for something that happened on one of the panel's topics, but not
// a query that the hub gave up.
function refetchForChange() {
  if (!hasGivenUp(queryClient.getQueryState<PanelData>(queryKey.value))) refetchInPlace();
}

// What a panel does once a topic's subscribe is acknowledged: refetch, so
// it has whatever changed before (task 10d ruling). A capability runs again
// only on Retry and reconnect.
function refetchUnlessCapability() {
  if (resolved.value.kind !== "capability") refetchForChange();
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
    refetchForChange();
    return;
  }
  // A series the binding doesn't show: what it shows may still depend on it.
  if (!binding.series.includes(topic.series)) {
    refetchForChange();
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
  queryClient.setQueryData<PanelData>(
    queryKey.value,
    { ...current, history: { ...current.history, series: appended.series } },
    // Still the time of the fetch, which the next one is counted from.
    { updatedAt: queryClient.getQueryState(queryKey.value)?.dataUpdatedAt },
  );
  if (appended.samplesOutOfRange > 0 && !hasWarnedOfSampleDates) {
    hasWarnedOfSampleDates = true;
    console.warn(
      `The hub sent samples of ${topic.series} dated outside the panel's range, so they were dropped; ` +
        "if the panel stops moving, check this computer's clock against the hub's. " +
        "(Said once per panel.)",
    );
  }
}

const liveTopics = computed<PanelLiveTopics>(() => {
  const binding = resolved.value;
  const followsSamples = properties.panel.live?.topic === "metricSamples";
  if (binding.kind === "metrics" && followsSamples && binding.range !== LiveRange)
    return { topics: [] };
  return resolveLiveTopics(properties.panel, route.params);
});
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

const hasData = computed(() => query.data.value !== undefined);

const ListTypes = new Set<PanelType>(["table", "hostList", "zoneList"]);
const overview = computed(() =>
  properties.panel.type === "overview" ? readOverview(panelData.value) : undefined,
);
const BackupsTypes = new Set<PanelType>(["hubBackup", "hubRestore"]);
const backups = computed(() =>
  BackupsTypes.has(properties.panel.type) ? readBackups(panelData.value) : undefined,
);
const restoreNotice = computed(() =>
  properties.panel.type === "restoreNotice" ? readRestoreNotice(panelData.value) : undefined,
);
const shapeProblem = computed(() => {
  if (
    ListTypes.has(properties.panel.type) &&
    panelData.value !== undefined &&
    !Array.isArray(panelData.value)
  )
    return "The hub sent something other than a list.";
  // Also for no answer at all: a fleet that can't be read isn't a calm one.
  if (properties.panel.type === "overview" && hasData.value && overview.value === undefined)
    return "The hub sent an overview the UI can't read.";
  if (BackupsTypes.has(properties.panel.type) && hasData.value && backups.value === undefined)
    return "The hub sent the state of the backups in a shape the UI can't read.";
  // No notice at all is the usual answer.
  if (
    properties.panel.type === "restoreNotice" &&
    panelData.value !== undefined &&
    restoreNotice.value === undefined
  )
    return "The hub sent the notice about its last restore in a shape the UI can't read.";
  return undefined;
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

const status = computed<PanelStatus>(() => {
  if (resolved.value.kind === "unresolved" || renderError.value !== undefined) return "error";
  if (!loadsOnMount.value) return "ready";
  if ((query.isError.value && !hasData.value) || shapeProblem.value !== undefined) return "error";
  return query.isPending.value ? "loading" : "ready";
});

/** Whether the card is left out, as the declaration wants it without data in the range. */
const isLeftOut = computed(() => {
  if (properties.panel.omittedWithoutData !== true || status.value !== "ready") return false;
  for (const { points } of query.data.value?.history?.series ?? [])
    if (points.length > 0) return false;

  return true;
});

watch(
  isLeftOut,
  (isOmitted) => {
    emit("omit", isOmitted);
  },
  { immediate: true },
);

const areDetailsOpen = ref(false);
watch(areDetailsOpen, (areOpen) => {
  emit("toggleDetails", areOpen);
});

const errorReason = computed(() => {
  if (resolved.value.kind === "unresolved") return resolved.value.reason;
  if (renderError.value !== undefined) return "Something went wrong in this panel.";
  return shapeProblem.value ?? loadReason(query.error.value);
});

// A refetch that failed after a load: the panel keeps its data and says so.
const staleReason = computed(() =>
  query.isError.value && hasData.value && !showsObject.value
    ? loadReason(query.error.value)
    : undefined,
);

const moduleId = computed(() => moduleIdOf(properties.panel.id));
const pageObject = usePageObject();
/** Whether the page's host is up, as last read; undefined on a page of no host, or before it's read. */
const isHostUp = computed(() => {
  const state = resolvePointer(pageObject(), "/state");
  return state === undefined ? undefined : state === "up";
});
// A module's buttons wait for its host, like Update agent; the hub's 409 stays
// for a change in the last moment.
const runBlockedReason = computed(() =>
  moduleId.value !== undefined && isHostUp.value === false ? "The host isn't up." : undefined,
);

const run = computed(() => {
  const binding = resolved.value;
  if (!runsOnDemand.value || binding.kind !== "capability") return undefined;
  return (input: Record<string, unknown>) => sources.runCapability({ ...binding.request, input });
});

const saveOperation = useOperationSave(properties.screenId);

/** Stores what a form for stored values sends, with what the form shows following (`useOperationSave`). */
async function store(changes: Record<string, unknown>) {
  const { panel } = properties;
  const binding = resolved.value;
  const stored = isPanelOf(panel, "form") ? optionsOf(panel).stored : undefined;
  if (stored === undefined || binding.kind !== "api")
    throw new Error(`panel ${panel.id} has nowhere to store its values`);
  const resolvedParameters = resolveParameters(stored.parameters ?? {}, route.params);
  if ("missing" in resolvedParameters)
    throw new Error(`the page's address has no ${resolvedParameters.missing} to save to`);

  const { parameters } = resolvedParameters;
  const request = { operation: stored.operation, parameters };
  await saveOperation({ request, changes, shown: binding.request });
}

const FramedTypes = new Set<PanelType>([
  "stat",
  "chart",
  "form",
  "code",
  "groupedTemperatures",
  "diskUsage",
  "hostToken",
  "developerMode",
  "hubBackup",
  "hubRestore",
  "zoneChip",
]);

// A banner says what's wrong in its own words, the host list is what its page
// is about, a host's header is the heading, the overview, the release status
// and a host's modules are made of cards with theirs, and developer mode's
// switch says what it is: none has a heading of its own. Nor have the zones,
// which are what their section is about, and a zone's header. The notice after
// a restore has one that says to which time.
const UntitledTypes = new Set<PanelType>([
  "banner",
  "hostList",
  "hostHeader",
  "hostBanners",
  "hostEnrollment",
  "overview",
  "releaseStatus",
  "developerMode",
  "zoneList",
  "zoneHeader",
  "hostModules",
  "restoreNotice",
]);
const shownTitle = computed(() =>
  UntitledTypes.has(properties.panel.type) && status.value !== "error"
    ? undefined
    : properties.panel.title,
);

// Those that are usually absent, so that nothing shows before it's known that they aren't.
const QuietTypes = new Set<PanelType>(["banner", "restoreNotice"]);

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
    :data="panelData"
    :status="status"
    :error-reason="errorReason"
    :run="run"
    :run-blocked-reason="runBlockedReason"
    :retry-disabled-reason="retryDisabledReason"
    :module-id="moduleId"
    :data-panel="panel.id"
    @retry="retry"
  />
  <ModuleOriginPanel
    v-else-if="isPanelOf(panel, 'moduleOrigin')"
    :module-id="optionsOf(panel).module"
    :data="panelData"
    :status="status"
    :error-reason="errorReason"
    :retry-disabled-reason="retryDisabledReason"
    :is-host-up="isHostUp"
    :data-panel="panel.id"
    @retry="retry"
  />
  <PanelCard
    v-else-if="!isLeftOut"
    :title="shownTitle"
    :status="status"
    :error-reason="errorReason"
    :framed="FramedTypes.has(panel.type) && !isDetail"
    :is-detail="isDetail"
    :quiet-while-loading="QuietTypes.has(panel.type)"
    :retry-disabled-reason="retryDisabledReason"
    :stale-reason="staleReason"
    :loaded-at="query.dataUpdatedAt.value"
    :module-id="shownModuleId"
    :class="moduleId === undefined ? '' : 'contain-paint wrap-anywhere'"
    :data-panel="panel.id"
    :aria-busy="query.isPlaceholderData.value ? 'true' : undefined"
    @retry="retry"
  >
    <SummaryStripPanel v-if="isPanelOf(panel, 'summaryStrip')" :panel="panel" :data="panelData" />
    <TablePanel
      v-else-if="isPanelOf(panel, 'table')"
      :panel="panel"
      :data="panelData"
      :screen-id="screenId"
    />
    <StatPanel
      v-else-if="isPanelOf(panel, 'stat')"
      :panel="panel"
      :data="panelData"
      :series="query.data.value?.history?.series"
    />
    <ChartPanel
      v-else-if="isPanelOf(panel, 'chart')"
      :panel="panel"
      :history="query.data.value?.history"
      :fetched="query.data.value?.fetched"
    />
    <StoredFormPanel
      v-else-if="isPanelOf(panel, 'form') && optionsOf(panel).stored"
      :panel="panel"
      :data="panelData"
      :store="store"
    />
    <FormPanel
      v-else-if="isPanelOf(panel, 'form')"
      :panel="panel"
      :data="panelData"
      :run="run"
      :run-blocked-reason="runBlockedReason"
    />
    <BannerPanel v-else-if="isPanelOf(panel, 'banner')" :panel="panel" :data="panelData" />
    <CodePanel v-else-if="isPanelOf(panel, 'code')" :panel="panel" :data="panelData" />
    <HostListPanel
      v-else-if="isPanelOf(panel, 'hostList')"
      :panel="panel"
      :data="panelData"
      :screen-id="screenId"
      :loaded-at="query.dataUpdatedAt.value"
    />
    <HostHeaderPanel
      v-else-if="isPanelOf(panel, 'hostHeader')"
      :data="panelData"
      :loaded-at="query.dataUpdatedAt.value"
      ><template #actions><slot name="actions" /></template
    ></HostHeaderPanel>
    <HostBannersPanel v-else-if="isPanelOf(panel, 'hostBanners')" :data="panelData" />
    <HostEnrollmentPanel v-else-if="isPanelOf(panel, 'hostEnrollment')" :data="panelData" />
    <HostTokenPanel v-else-if="isPanelOf(panel, 'hostToken')" :data="panelData" />
    <OverviewPanel v-else-if="overview !== undefined" :overview="overview" />
    <ReleaseStatusPanel
      v-else-if="isPanelOf(panel, 'releaseStatus')"
      :panel="panel"
      :data="panelData"
    />
    <DeveloperModePanel
      v-else-if="isPanelOf(panel, 'developerMode')"
      :data="panelData"
      :screen-id="screenId"
    />
    <HubBackupPanel
      v-else-if="isPanelOf(panel, 'hubBackup') && backups !== undefined"
      :backups="backups"
      :loaded-at="query.dataUpdatedAt.value"
      :screen-id="screenId"
    />
    <HubRestorePanel
      v-else-if="isPanelOf(panel, 'hubRestore') && backups !== undefined"
      :backups="backups"
      :loaded-at="query.dataUpdatedAt.value"
      :is-unanswered="query.failureCount.value > 0 || query.isError.value"
    />
    <RestoreNoticePanel
      v-else-if="isPanelOf(panel, 'restoreNotice')"
      :notice="restoreNotice"
      :screen-id="screenId"
    />
    <ZoneListPanel
      v-else-if="isPanelOf(panel, 'zoneList')"
      :data="panelData"
      :screen-id="screenId"
      :panel-id="panel.id"
    />
    <ZoneHeaderPanel v-else-if="isPanelOf(panel, 'zoneHeader')" :data="panelData" />
    <ZoneChipPanel v-else-if="isPanelOf(panel, 'zoneChip')" />
    <HostModulesPanel
      v-else-if="isPanelOf(panel, 'hostModules')"
      :panel="panel"
      :data="panelData"
      :screen-id="screenId"
    />
    <GroupedTemperaturesPanel
      v-else-if="isPanelOf(panel, 'groupedTemperatures')"
      v-model:is-expanded="areDetailsOpen"
      :panel="panel"
      :history="query.data.value?.history"
      :fetched="query.data.value?.fetched"
    />
    <DiskUsagePanel
      v-else-if="isPanelOf(panel, 'diskUsage')"
      :panel="panel"
      :history="query.data.value?.history"
      :last-hour="query.data.value?.lastHour"
    />
    <PanelDetails
      v-if="panel.details"
      v-model:is-open="areDetailsOpen"
      :screen-id="screenId"
      :panel-title="panel.title ?? 'this chart'"
      :details="panel.details"
    />
  </PanelCard>
</template>
