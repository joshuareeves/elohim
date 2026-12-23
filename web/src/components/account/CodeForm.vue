<script setup lang="ts">
import { computed, ref, shallowRef, watch } from "vue";

import type { AttemptFailure, AttemptWait } from "../../session/attempts";
import type { CodeEntry } from "../../session/secondFactor";
import TextButton from "../shared/TextButton.vue";
import AccountForm, { type AccountField } from "./AccountForm.vue";
import { authenticatorCodeField, withoutSpaces } from "./codeFields";

/**
 * Asks for a code of the user's second factor, to sign in or to change it: from the
 * authenticator app, or after "Use a recovery code" one of those, in a field of its
 * own. The field takes the focus. The slot is for what else can be done, beside the
 * button.
 */
const properties = defineProps<{
  submitLabel: string;
  sendingLabel: string;
  send: (entry: CodeEntry) => Promise<AttemptFailure | undefined>;
  /**
   * What the hub said last, with the wait that a code would run into, if there is one:
   * another object for each answer, so that a wait that is over is noticed too.
   */
  lastAnswer?: { wait?: AttemptWait };
}>();

type CodeFieldName = "code" | "recoveryCode";

const authenticatorField = authenticatorCodeField(
  "The 6 digits that your authenticator app shows for Elohim.",
);
const RecoveryField: AccountField<"recoveryCode"> = {
  name: "recoveryCode",
  label: "Recovery code",
  autocomplete: "off",
  hint: "16 letters and digits. Each code works once.",
  emptyError: "Enter one of your recovery codes.",
};

const usesRecoveryCode = ref(false);
const fields = computed<AccountField<CodeFieldName>[]>(() => [
  usesRecoveryCode.value ? RecoveryField : authenticatorField,
]);
/** The wait for both kinds of code, so that it still shows after changing between them. */
const knownWait = shallowRef(properties.lastAnswer?.wait);

/** How far the ends of the same wait can be apart, which each answer has in whole seconds from its arrival. */
const SameWaitMilliseconds = 5000;

watch(
  () => properties.lastAnswer,
  (answer) => {
    const newWait = answer?.wait;
    const shownWait = knownWait.value;
    if (shownWait === undefined || shownWait.endsAt <= Date.now()) {
      if (newWait !== undefined) knownWait.value = newWait;
      return;
    }
    // The hub has forgotten it: the form says that trying again is possible now.
    if (newWait === undefined) knownWait.value = { ...shownWait, endsAt: Date.now() };
    // The same one stays, so that a screen reader doesn't say it again with each answer.
    else if (
      newWait.isForCodes !== shownWait.isForCodes ||
      Math.abs(newWait.endsAt - shownWait.endsAt) > SameWaitMilliseconds
    )
      knownWait.value = newWait;
  },
);

function swap() {
  if (knownWait.value !== undefined && knownWait.value.endsAt <= Date.now())
    knownWait.value = undefined;
  usesRecoveryCode.value = !usesRecoveryCode.value;
}

async function sendCode({ code, recoveryCode }: Readonly<Record<CodeFieldName, string>>) {
  const failure = await properties.send(
    usesRecoveryCode.value
      ? { recoveryCode: withoutSpaces(recoveryCode) }
      : { code: withoutSpaces(code) },
  );
  knownWait.value = failure?.kind === "wait" ? failure.wait : undefined;
  return failure;
}
</script>

<template>
  <!-- Another form for the other kind, so that nothing typed or said about one stays for it. -->
  <AccountForm
    :key="usesRecoveryCode ? 'recoveryCode' : 'code'"
    :fields="fields"
    :submit-label="submitLabel"
    :sending-label="sendingLabel"
    :send="sendCode"
    :known-wait="knownWait"
    takes-focus
  >
    <template #after>
      <div>
        <TextButton @click="swap">
          {{ usesRecoveryCode ? "Use a code from the app" : "Use a recovery code" }}
        </TextButton>
      </div>
    </template>
    <template #actions><slot /></template>
  </AccountForm>
</template>
