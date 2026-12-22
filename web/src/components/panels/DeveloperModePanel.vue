<script setup lang="ts">
import { computed, onScopeDispose, ref, watch } from "vue";

import { PanelLoadError, useScreenDataSources } from "../../screens/dataSources";
import { useOperationSave } from "../../screens/operationSaves";
import { resolvePointer } from "../../screens/pointer";
import { asFiniteNumber } from "../../screens/values";
import { useRoleReason } from "../../session/permissions";
import ConfirmDialog from "../shared/ConfirmDialog.vue";
import ToggleSwitch from "../shared/ToggleSwitch.vue";

/**
 * Developer mode (internal): a switch that acts at once. Turning it off
 * disables the `diagnostics` module on every host, so that asks first, with how
 * many hosts have it enabled. If the hub can't say, it asks all the same: that
 * mustn't make the setting impossible to turn off. Once the hub was asked, the
 * change goes through also if the page is left. `data` is the API's settings.
 */
const properties = defineProps<{ data: unknown; screenId: string }>();

const sources = useScreenDataSources();
const saveOperation = useOperationSave(properties.screenId);

const SettingsReadRequest = { operation: "getSettings", parameters: {} };
const SettingsChangeRequest = { operation: "updateSettings", parameters: {} };
const DiagnosticsReadRequest = { operation: "getModule", parameters: { module: "diagnostics" } };

const isStoredOn = computed(() => resolvePointer(properties.data, "/developerMode") === true);
/** Whether the hub was asked to turn it on (or else off), until it has answered. */
const isAskedToBeOn = ref<boolean>();
const failure = ref<{ isAskedToBeOn: boolean; text: string }>();

/** Gives up the read of the count, while turning it off waits for it. */
const countReadController = ref<AbortController>();
/** What the dialog says of the hosts, while it's open. */
const affectedHostsText = ref<string>();

// How long the dialog waits for the count, so that a hub that doesn't answer
// that can't keep developer mode on.
const CountTimeLimitMilliseconds = 5000;

function hostsText(count: number | undefined): string {
  if (count === undefined)
    return "The hub couldn't say how many hosts have the diagnostics module enabled. It will be disabled on all of them.";
  if (count === 0) return "No host has the diagnostics module enabled.";
  return count === 1
    ? "1 host has the diagnostics module enabled. It will be disabled there."
    : `${String(count)} hosts have the diagnostics module enabled. It will be disabled on them.`;
}

async function readCount(signal: AbortSignal): Promise<number | undefined> {
  try {
    const module = await sources.fetchOperation(DiagnosticsReadRequest, signal);
    const count = asFiniteNumber(resolvePointer(module, "/enabledMachineCount"));
    return count !== undefined && Number.isInteger(count) && count >= 0 ? count : undefined;
  } catch (readError) {
    // Not the hub's answer, nor given up: a bug, for the console.
    if (!(readError instanceof PanelLoadError) && !signal.aborted) console.error(readError);
    return undefined;
  }
}

/** Opens the dialog, unless the page is left or it's off before the count is in. */
async function askBeforeTurningOff() {
  const readController = new AbortController();
  countReadController.value = readController;
  const timeLimit = AbortSignal.timeout(CountTimeLimitMilliseconds);
  const count = await readCount(AbortSignal.any([readController.signal, timeLimit]));
  if (readController.signal.aborted) return;
  countReadController.value = undefined;
  affectedHostsText.value = hostsText(count);
}

function stopAsking() {
  countReadController.value?.abort();
  countReadController.value = undefined;
  affectedHostsText.value = undefined;
}
onScopeDispose(stopAsking);
// Another tab was first: there's nothing left to turn off.
watch(isStoredOn, (isOn) => {
  if (!isOn) stopAsking();
  if (failure.value?.isAskedToBeOn === isOn) failure.value = undefined;
});

async function change(isOn: boolean) {
  stopAsking();
  failure.value = undefined;
  isAskedToBeOn.value = isOn;
  try {
    await saveOperation({
      request: SettingsChangeRequest,
      changes: { developerMode: isOn },
      shown: SettingsReadRequest,
    });
  } catch (saveError) {
    if (!(saveError instanceof PanelLoadError)) console.error(saveError);
    const reason =
      saveError instanceof PanelLoadError ? saveError.message : "Something went wrong.";
    const text = `Couldn't turn ${isOn ? "on" : "off"} developer mode. ${reason}`;
    failure.value = { isAskedToBeOn: isOn, text };
  } finally {
    isAskedToBeOn.value = undefined;
  }
}

function move(isOn: boolean) {
  if (isOn) void change(true);
  else void askBeforeTurningOff();
}

const roleReason = useRoleReason("manageHub");
watch(roleReason, (reason) => {
  if (reason !== undefined) stopAsking();
});
const disabledReason = computed(() => {
  if (roleReason.value !== undefined) return roleReason.value;
  if (isAskedToBeOn.value !== undefined)
    return isAskedToBeOn.value ? "Turning on developer mode…" : "Turning off developer mode…";
  return countReadController.value === undefined
    ? undefined
    : "Asking the hub how many hosts have the diagnostics module enabled…";
});
</script>

<template>
  <ToggleSwitch
    class="max-w-lg"
    :is-on="isAskedToBeOn ?? isStoredOn"
    label="Developer mode"
    hint="Offers the diagnostics module on every host, for testing modules and the connection to the agent. Turning it on enables nothing: that's done for each host."
    :disabled-reason="disabledReason"
    :failure="failure?.text"
    @switch="move"
  />
  <ConfirmDialog
    :open="affectedHostsText !== undefined"
    title="Turn off developer mode?"
    :description="`${affectedHostsText ?? ''} Turning developer mode on again doesn't enable it.`"
    confirm-label="Turn off developer mode"
    @confirm="change(false)"
    @cancel="stopAsking"
  />
</template>
