<script setup lang="ts">
import { useQuery } from "@tanstack/vue-query";
import { computed, ref } from "vue";

import { historyLengthText } from "../../backups/backupTexts";
import { PanelLoadError, useScreenDataSources } from "../../screens/dataSources";
import { type OperationAnswer, operationKey } from "../../screens/operationQueries";
import { useOperationSave } from "../../screens/operationSaves";
import { resolvePointer } from "../../screens/pointer";
import { asFiniteNumber, formatValue } from "../../screens/values";
import { useRoleReason } from "../../session/permissions";
import PanelCard from "../screen/PanelCard.vue";
import ToggleSwitch from "../shared/ToggleSwitch.vue";

/**
 * Whether backups include the metric history: a switch that acts at once. It reads the
 * setting itself, since the state of the backups doesn't have it, and is only there once
 * that is known. A backup that runs keeps the value that it began with.
 */
const properties = defineProps<{
  metricHistorySize: number;
  hasFolder: boolean;
  screenId: string;
}>();

const Label = "Include metric history";
const ReadRequest = { operation: "getSettings", parameters: {} };
const ChangeRequest = { operation: "updateSettings", parameters: {} };

const sources = useScreenDataSources();
const saveOperation = useOperationSave(properties.screenId);
const query = useQuery({
  queryKey: operationKey(properties.screenId, ReadRequest),
  queryFn: async ({ signal }): Promise<OperationAnswer> => ({
    data: await sources.fetchOperation(ReadRequest, signal),
  }),
});

/** What the hub has stored, or undefined for as long as that isn't known. */
const setting = computed(() => {
  const answer = query.data.value?.data;
  const isOn = resolvePointer(answer, "/backupIncludesMetricHistory");
  const retentionHours = asFiniteNumber(resolvePointer(answer, "/metricsTenMinuteRetentionHours"));
  return typeof isOn === "boolean" && retentionHours !== undefined
    ? { isOn, retentionHours }
    : undefined;
});
/** Whether the hub was asked to turn it on (or else off), until it has answered. */
const isAskedToBeOn = ref<boolean>();
const failure = ref<string>();

/** Why it isn't known how the setting stands, once it was read without a result. */
const readFailure = computed(() => {
  if (setting.value !== undefined) return undefined;
  if (query.data.value !== undefined) return "The hub sent it in a shape the UI can't read.";
  if (!query.isError.value) return undefined;
  return query.error.value instanceof PanelLoadError
    ? query.error.value.message
    : "Something went wrong loading it.";
});
const hint = computed(() => {
  if (setting.value === undefined) return undefined;
  const length = historyLengthText(setting.value.retentionHours);
  const size = formatValue(properties.metricHistorySize, "bytes");
  return `The charts' last ${length}, now ${size}. Without it, a restored hub starts with empty charts.`;
});

const roleReason = useRoleReason("manageHub");
const disabledReason = computed(() => {
  if (roleReason.value !== undefined) return roleReason.value;
  if (isAskedToBeOn.value !== undefined) return "Saving…";
  return properties.hasFolder ? undefined : "The hub has no backup folder yet.";
});

async function change(isOn: boolean) {
  failure.value = undefined;
  isAskedToBeOn.value = isOn;
  try {
    await saveOperation({
      request: ChangeRequest,
      changes: { backupIncludesMetricHistory: isOn },
      shown: ReadRequest,
    });
  } catch (saveError) {
    if (!(saveError instanceof PanelLoadError)) console.error(saveError);
    const reason =
      saveError instanceof PanelLoadError ? saveError.message : "Something went wrong.";
    failure.value = `Couldn't turn it ${isOn ? "on" : "off"}. ${reason}`;
  } finally {
    isAskedToBeOn.value = undefined;
  }
}
</script>

<template>
  <ToggleSwitch
    v-if="setting"
    :is-on="isAskedToBeOn ?? setting.isOn"
    :label="Label"
    :hint="hint"
    :disabled-reason="disabledReason"
    :failure="failure"
    @switch="change"
  />
  <PanelCard
    v-if="readFailure"
    :title="Label"
    status="error"
    :error-reason="readFailure"
    :framed="false"
    is-detail
    @retry="query.refetch()"
  />
</template>
