<script setup lang="ts">
import { computed } from "vue";

import type { AttemptFailure } from "../../session/attempts";
import type { AuthenticatorSetup } from "../../session/secondFactor";
import AccountForm from "./AccountForm.vue";
import { authenticatorCodeField, withoutSpaces } from "./codeFields";
import { type StepAnswer, useKnownWait } from "./knownWait";
import QrCode from "./QrCode.vue";

/**
 * What an authenticator app needs to make the user's codes, and the field for the
 * first one: the QR code, and the key as text for an app that can't read it. It
 * depends on nothing around it, on the account page or while signing in; the heading
 * is the page's. The slot is for what else can be done, beside the button.
 */
const properties = defineProps<{
  setup: AuthenticatorSetup;
  submitLabel: string;
  sendingLabel: string;
  send: (code: string) => Promise<AttemptFailure | undefined>;
  /** What the hub said last, while signing in. */
  lastAnswer?: StepAnswer;
  /** Whether the field gets the focus as the form comes, although the QR code is above it. */
  takesFocus?: boolean;
}>();

const fields = [authenticatorCodeField("The 6 digits that the app shows for the new entry.")];

const KeyGroupLength = 4;
const keyGroups = computed(() => {
  const groups: string[] = [];
  const { key } = properties.setup;
  for (let start = 0; start < key.length; start += KeyGroupLength)
    groups.push(key.slice(start, start + KeyGroupLength));
  return groups;
});

const knownWait = useKnownWait(() => properties.lastAnswer);

async function sendCode({ code }: Readonly<Record<"code", string>>) {
  const failure = await properties.send(withoutSpaces(code));
  knownWait.followAttempt(failure);
  return failure;
}
</script>

<template>
  <div class="flex flex-col gap-4">
    <QrCode :rows="setup.qrCode" label="QR code for your authenticator app" />
    <div class="flex flex-col gap-1">
      <p>If the app can't scan it, type in this key:</p>
      <!-- Without spaces in the text, so that the key is copied as it is. -->
      <p class="font-mono text-text select-all" data-authenticator-key>
        <span
          v-for="(group, groupIndex) in keyGroups"
          :key="groupIndex"
          class="mr-2 inline-block"
          >{{ group }}</span
        >
      </p>
      <p class="text-secondary wrap-anywhere text-text-secondary">
        The entry in the app is called Elohim, {{ setup.accountName }}.
      </p>
    </div>
    <AccountForm
      :fields="fields"
      :submit-label="submitLabel"
      :sending-label="sendingLabel"
      :send="sendCode"
      :known-wait="knownWait.wait.value"
      :takes-focus="takesFocus"
    >
      <template #actions><slot /></template>
    </AccountForm>
  </div>
</template>
