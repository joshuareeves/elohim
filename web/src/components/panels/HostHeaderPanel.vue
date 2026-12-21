<script setup lang="ts">
import { computed, onBeforeUnmount, useTemplateRef, watch } from "vue";

import { offeredVersion, updateStartedAt, useAgentUpdate } from "../../hosts/agentUpdate";
import { readHost, unbroken } from "../../hosts/host";
import { reasonBesideState } from "../../hosts/hostConditions";
import { resolvePointer } from "../../screens/pointer";
import { asFiniteNumber, formatMoment, formatValue } from "../../screens/values";
import UpdateChip from "../host/UpdateChip.vue";
import ObjectHeader from "../object/ObjectHeader.vue";
import ActionButton from "../shared/ActionButton.vue";
import AppTooltip from "../shared/AppTooltip.vue";
import ConfirmDialog from "../shared/ConfirmDialog.vue";
import { isProblem, StateTextClass } from "../shared/healthState";
import StateLabel from "../shared/StateLabel.vue";
import ZoneChip from "../shared/ZoneChip.vue";

/**
 * The header of a host's page (internal): what it is, how it is, and the update
 * of its agent, with the one dialog that asks before it. A fact that isn't
 * known is left out. `data` is the API's machine, and `loadedAt` when the hub
 * gave it (Unix milliseconds), which "last seen" counts back from. The
 * `actions` slot is for the header actions of the host's modules, before its own.
 */
const properties = defineProps<{ data: unknown; loadedAt: number }>();

const host = computed(() => readHost(properties.data));
const isUp = computed(() => resolvePointer(properties.data, "/state") === "up");
const stateReason = computed(() => reasonBesideState(properties.data, host.value));

const addressWithPort = computed(() => {
  const { address } = host.value;
  const port = asFiniteNumber(resolvePointer(properties.data, "/port"));
  if (address === "" || port === undefined) return address;
  return address.includes(":") ? `[${address}]:${String(port)}` : `${address}:${String(port)}`;
});

const facts = computed(() => {
  const { hardware, os, agentVersion, uptimeSeconds } = host.value;
  const known: string[] = [];
  if (hardware !== undefined) known.push(hardware);
  if (os !== undefined) known.push(os);
  if (addressWithPort.value !== "") known.push(addressWithPort.value);
  if (agentVersion !== undefined) known.push(`Agent ${agentVersion}`);
  if (isUp.value && uptimeSeconds !== undefined)
    known.push(unbroken(`Up ${formatValue(uptimeSeconds, "seconds")}`));
  return known;
});

// A host that's up was seen a moment ago. A browser whose clock is behind the
// hub's would have it seen in the future.
const lastSeen = computed(() => {
  const { lastSeenAt } = host.value;
  if (isUp.value || lastSeenAt === undefined) return undefined;
  const secondsSince = Math.max(0, properties.loadedAt - lastSeenAt) / 1000;
  return { time: lastSeenAt, text: unbroken(`${formatValue(secondsSince, "seconds")} ago`) };
});

const update = useAgentUpdate(
  () => properties.data,
  () => host.value,
);
const { blockedReason, refusal, isConfirming, button } = update;

const runningUpdate = computed(() => {
  if (host.value.update?.state !== "updating") return undefined;
  const startedAt = updateStartedAt(properties.data);
  return {
    update: host.value.update,
    since: startedAt === undefined ? "" : `since ${formatMoment(startedAt)}`,
  };
});

// An update that can't be started any more isn't asked about: another tab was first, say.
watch(blockedReason, (reason) => {
  if (reason !== undefined) update.cancel();
});

const updateButton = useTemplateRef("updateButton");
watch(
  updateButton,
  (shownButton) => {
    button.value = shownButton;
  },
  { immediate: true },
);
onBeforeUnmount(() => {
  button.value = null;
});

// The dialog gives the focus back to what opened it: to the banner's Retry,
// which can be gone by then.
let opener: Element | null = null;
watch(isConfirming, (isOpen) => {
  if (isOpen) opener = document.activeElement;
});
function returnFocus(event: Event) {
  if (opener?.isConnected === true) return;
  event.preventDefault();
  updateButton.value?.focus();
}

const question = computed(
  () =>
    `The agent goes from ${host.value.agentVersion ?? "its version"} to ${offeredVersion(properties.data) ?? "the hub's"}, ` +
    "the release that this hub runs. It restarts for that, so the host may show as down for a moment. " +
    "Nothing else on the host restarts.",
);
</script>

<template>
  <ObjectHeader :title="host.name" :icon="host.kind.icon" :icon-label="host.kind.name">
    <template #state>
      <span class="inline-flex flex-wrap items-baseline gap-x-2 wrap-anywhere">
        <StateLabel :state="host.state" :word="host.stateWord" />
        <span v-if="stateReason" :class="isProblem(host.state) ? StateTextClass[host.state] : ''">{{
          stateReason
        }}</span>
      </span>
      <ZoneChip
        v-if="host.zone"
        class="max-w-full"
        :name="host.zone.name"
        :exposed="host.zone.exposed"
      />
      <UpdateChip v-if="host.update?.state === 'available'" :update="host.update" />
      <!-- Always there and never hidden, or a screen reader could miss that an update starts. While
           it's empty, the margin takes back the gap before it. -->
      <span role="status" class="inline-flex flex-wrap items-center gap-2 empty:-ml-3">
        <template v-if="runningUpdate">
          <UpdateChip :update="runningUpdate.update" />
          <span class="text-secondary text-text-secondary">{{ runningUpdate.since }}</span>
        </template>
      </span>
    </template>
    <template #facts>
      <p>
        <template v-for="(fact, factIndex) in facts" :key="factIndex"
          ><template v-if="factIndex > 0"> · </template>{{ fact }}</template
        ><template v-if="lastSeen"
          ><template v-if="facts.length > 0"> · </template>Last&nbsp;seen&nbsp;<AppTooltip
            :text="formatMoment(lastSeen.time)"
            ><time
              tabindex="0"
              :datetime="new Date(lastSeen.time).toISOString()"
              :aria-label="`${lastSeen.text}, ${formatMoment(lastSeen.time)}`"
              class="underline decoration-dotted underline-offset-2"
              >{{ lastSeen.text }}</time
            ></AppTooltip
          ></template
        >
      </p>
    </template>
    <template #actions>
      <slot name="actions" />
      <!-- Always there, so that a screen reader says a refusal when it comes. Empty, it's out of
           the layout. -->
      <p role="status" class="max-w-dialog text-right wrap-anywhere text-warning empty:sr-only">
        <template v-if="refusal">{{ refusal }}</template>
      </p>
      <ActionButton ref="updateButton" :disabled-reason="blockedReason" @click="update.ask()"
        >Update agent</ActionButton
      >
    </template>
  </ObjectHeader>
  <ConfirmDialog
    :open="isConfirming"
    :title="`Update the agent on ${host.name}?`"
    :description="question"
    confirm-label="Update agent"
    @confirm="update.request()"
    @cancel="update.cancel()"
    @return-focus="returnFocus"
  />
</template>
