<script setup lang="ts">
import { computed, ref, useId, useTemplateRef, watch } from "vue";

import { asPlatform, PlatformChoices } from "../../hosts/enrollment";
import { useTokenIssue } from "../../hosts/tokenIssue";
import { PanelLoadError, type Platform } from "../../screens/dataSources";
import { resolvePointer } from "../../screens/pointer";
import { asFiniteNumber, asText } from "../../screens/values";
import { useRoleReason } from "../../session/permissions";
import { useObjectEdit } from "../object/objectEdit";
import ActionButton from "../shared/ActionButton.vue";
import ChoiceField from "../shared/ChoiceField.vue";
import ConfirmDialog from "../shared/ConfirmDialog.vue";

/**
 * Issue new token in a host's Settings (internal), with the platform it's for
 * beside it: that belongs to this action, not to the form's Save, so that a
 * host added for the wrong platform can be put right. The platform follows the
 * hub's until another is picked. It always asks first, since the token before
 * stops working, and waits while the page has unsaved changes, or the bundle
 * could have the old port. The bundle then shows once in the enrollment banner,
 * which takes the focus. `data` is the API's machine.
 */
const properties = defineProps<{ data: unknown }>();

const tokenIssue = useTokenIssue();
const edit = useObjectEdit();

const pickedPlatform = ref<Platform>();
const platform = computed(
  () => pickedPlatform.value ?? asPlatform(resolvePointer(properties.data, "/platform")),
);
function pick(value: string) {
  pickedPlatform.value = asPlatform(value);
}

const port = computed(() => asFiniteNumber(resolvePointer(properties.data, "/port")));
const name = computed(() => asText(resolvePointer(properties.data, "/displayName")) ?? "this host");

const roleReason = useRoleReason("manageMachines");
const roleReasonId = useId();
const blockedReason = computed(() => {
  if (roleReason.value !== undefined) return roleReason.value;
  if (tokenIssue.isIssuing.value) return "Issuing a new token…";
  if (edit?.value?.isDirty() === true)
    return "Save or discard your changes first: the bundle has the host's port.";
  if (platform.value === undefined) return "Pick the platform first.";
  if (port.value === undefined) return "The hub doesn't say this host's port.";
  return undefined;
});

const isConfirming = ref(false);
watch(roleReason, (reason) => {
  if (reason !== undefined) isConfirming.value = false;
});
const failure = ref<string>();
const button = useTemplateRef("button");
// Once a new token is asked for, the focus goes to its bundle in the banner, not back here.
let isAsking = false;

async function issue() {
  isConfirming.value = false;
  if (platform.value === undefined || port.value === undefined) return;
  isAsking = true;
  failure.value = undefined;
  try {
    await tokenIssue.issue(platform.value, port.value);
    pickedPlatform.value = undefined;
  } catch (issueError) {
    if (!(issueError instanceof PanelLoadError)) console.error(issueError);
    failure.value =
      issueError instanceof PanelLoadError
        ? issueError.message
        : "Something went wrong asking the hub.";
    button.value?.focus();
  } finally {
    isAsking = false;
  }
}

function returnFocus(event: Event) {
  if (isAsking) event.preventDefault();
}
</script>

<template>
  <div class="flex max-w-lg flex-col gap-4">
    <p class="text-text-2">
      Issue a new token to install the agent again, on the same platform or another. Its install
      bundle shows once, at the top of this page.
    </p>
    <div
      class="flex flex-col gap-4"
      :role="roleReason === undefined ? undefined : 'group'"
      :aria-describedby="roleReason === undefined ? undefined : roleReasonId"
    >
      <p
        v-if="roleReason !== undefined"
        :id="roleReasonId"
        class="text-secondary text-text-secondary"
      >
        {{ roleReason }}
      </p>
      <ChoiceField
        :model-value="platform ?? ''"
        label="Platform"
        hint="What the agent is installed on. It decides the form of the bundle."
        :choices="PlatformChoices"
        :is-disabled="roleReason !== undefined"
        @update:model-value="pick"
      />
    </div>
    <div class="flex flex-wrap items-center gap-3">
      <ActionButton ref="button" :disabled-reason="blockedReason" @click="isConfirming = true"
        >Issue new token</ActionButton
      >
      <!-- Always there, so that a screen reader says a failure when it comes. -->
      <p role="status" class="min-w-0 wrap-anywhere text-warning empty:sr-only">
        <template v-if="failure">Couldn't issue a new token. {{ failure }}</template>
      </p>
    </div>
  </div>
  <ConfirmDialog
    :open="isConfirming"
    :title="`Issue a new token for ${name}?`"
    description="An agent that runs now keeps working until an agent enrolls with the new token. A token that wasn't used yet stops working, and so does its bundle."
    confirm-label="Issue new token"
    @confirm="issue"
    @cancel="isConfirming = false"
    @return-focus="returnFocus"
  />
</template>
