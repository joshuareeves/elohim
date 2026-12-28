<script setup lang="ts">
import { useQuery, useQueryClient } from "@tanstack/vue-query";
import { computed, ref, useTemplateRef, watch } from "vue";

import {
  AddedHostsText,
  type NoticedHost,
  type NoticedGroup,
  noticedHosts,
  type RestoreNotice,
  restoreNoticeTitle,
} from "../../hosts/restoreNotice";
import { NotFoundError, PanelLoadError, useScreenDataSources } from "../../screens/dataSources";
import { type OperationAnswer, operationKey } from "../../screens/operationQueries";
import { readShownAgain } from "../../screens/operationSaves";
import { resolvePointer } from "../../screens/pointer";
import { useRoleReason } from "../../session/permissions";
import ActionButton from "../shared/ActionButton.vue";
import BannerRegion from "../shared/BannerRegion.vue";
import { useFocusHandover } from "../shared/focusHandover";
import { StateTintClass } from "../shared/healthState";

/**
 * The notice after a restore of the hub (internal), until an Admin dismisses it for everybody:
 * to which time, which hosts need a new token, which haven't answered since, and that newer
 * ones have to be added again. The hosts come from the machine list that the screen shows, so
 * a host is in one as it is in the other. Without them it says nothing yet: a notice that names
 * no host would say that all are back.
 */
const properties = defineProps<{ notice?: RestoreNotice; screenId: string }>();

const sources = useScreenDataSources();
const queryClient = useQueryClient();

const ListRequest = { operation: "listMachines", parameters: {} };
// The host list's panel shares this answer, and has it read again.
const machinesQuery = useQuery({
  queryKey: operationKey(properties.screenId, ListRequest),
  queryFn: async ({ signal }): Promise<OperationAnswer> => ({
    data: await sources.fetchOperation(ListRequest, signal),
  }),
  enabled: () => properties.notice !== undefined,
  refetchOnMount: false,
});
const machines = computed(() => {
  const listed = resolvePointer(machinesQuery.data.value?.data, "/machines");
  return Array.isArray(listed) ? (listed as unknown[]) : undefined;
});
const shown = computed(() =>
  properties.notice === undefined || machines.value === undefined
    ? undefined
    : { title: restoreNoticeTitle(properties.notice), groups: noticedHosts(machines.value) },
);

const isDismissing = ref(false);
const failure = ref<string>();
const roleReason = useRoleReason("manageHub");
const blockedReason = computed(
  () => roleReason.value ?? (isDismissing.value ? "Dismissing it…" : undefined),
);
watch(
  () => properties.notice?.id,
  () => {
    failure.value = undefined;
  },
);

async function dismiss() {
  if (properties.notice === undefined) return;
  failure.value = undefined;
  isDismissing.value = true;
  try {
    await sources.dismissRestoreNotice(properties.notice.id);
  } catch (dismissError) {
    if (!(dismissError instanceof PanelLoadError)) console.error(dismissError);
    // The hub was restored again meanwhile: the notice about that comes with the next answer.
    if (!(dismissError instanceof NotFoundError)) {
      failure.value =
        dismissError instanceof PanelLoadError
          ? `Couldn't dismiss it. ${dismissError.message}`
          : "Something went wrong dismissing it.";
    }
  }
  await readShownAgain(queryClient);
  isDismissing.value = false;
}

const region = useTemplateRef("region");
function hasFocus(): boolean {
  const element: unknown = region.value?.$el;
  return element instanceof HTMLElement && element.contains(document.activeElement);
}
const dismissButton = useTemplateRef("dismissButton");
/** Tells a link from the others. A host whose group changes gets a new one. */
function linkKey(group: NoticedGroup, host: NoticedHost): string {
  return `${group.key} ${host.id ?? ""}`;
}
const linkKeys = computed(() => {
  const keys = new Set<string>();
  for (const group of shown.value?.groups ?? [])
    for (const host of group.hosts) keys.add(linkKey(group, host));
  return keys;
});
/** The link that has the focus. */
const focusedLinkKey = ref<string>();
useFocusHandover(
  () => focusedLinkKey.value === undefined || linkKeys.value.has(focusedLinkKey.value),
  hasFocus,
  () => dismissButton.value?.focus(),
);
useFocusHandover(
  () => shown.value !== undefined,
  hasFocus,
  () => document.querySelector<HTMLElement>("main h1")?.focus(),
);
</script>

<template>
  <!-- Not atomic, so that a host that comes or leaves doesn't have all of it read out again. -->
  <BannerRegion ref="region" aria-atomic="false">
    <!-- The margin and the grid's gap are the 24 px between sections (style guide §6). -->
    <div
      v-if="shown"
      data-banner
      class="mb-3 flex flex-wrap items-start justify-between gap-x-6 gap-y-3 rounded-card border px-4 py-3 text-body sm:flex-nowrap"
      :class="StateTintClass[shown.groups.length > 0 ? 'warning' : 'informational']"
    >
      <div class="flex min-w-0 flex-col gap-2 wrap-anywhere">
        <h2
          class="-mb-1 text-heading font-semibold"
          :class="shown.groups.length > 0 ? 'text-warning' : 'text-text'"
        >
          {{ shown.title }}
        </h2>
        <p
          v-for="group in shown.groups"
          :key="group.key"
          class="max-w-[820px] text-text-2"
          :data-noticed-hosts="group.key"
        >
          <b class="font-medium text-text">{{ group.lead }}:</b>{{ " " }}
          <template v-for="(host, hostIndex) in group.hosts" :key="host.id ?? hostIndex">
            <template v-if="hostIndex > 0">, </template>
            <RouterLink
              v-if="host.link !== undefined"
              :to="host.link"
              class="font-medium text-link hover:text-link-hover hover:underline"
              @focus="focusedLinkKey = linkKey(group, host)"
              @blur="focusedLinkKey = undefined"
              >{{ host.name }}</RouterLink
            >
            <template v-else>{{ host.name }}</template> </template
          >. {{ group.advice }}
        </p>
        <p class="max-w-[820px] text-text-2">{{ AddedHostsText }}</p>
        <p v-if="failure" class="text-warning">{{ failure }}</p>
      </div>
      <ActionButton
        ref="dismissButton"
        class="shrink-0"
        :disabled-reason="blockedReason"
        @click="dismiss"
        >Dismiss</ActionButton
      >
    </div>
  </BannerRegion>
</template>
