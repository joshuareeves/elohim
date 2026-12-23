<script setup lang="ts">
import { computed, ref } from "vue";

import type { AttemptFailure } from "../../session/attempts";
import type { CodeEntry } from "../../session/secondFactor";
import TextButton from "../shared/TextButton.vue";
import AccountForm, { type AccountField } from "./AccountForm.vue";
import { authenticatorCodeField, withoutSpaces } from "./codeFields";
import { type StepAnswer, useKnownWait } from "./knownWait";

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
  /** What the hub said last, while signing in. */
  lastAnswer?: StepAnswer;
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
/** For both kinds of code, so that it still shows after changing between them. */
const knownWait = useKnownWait(() => properties.lastAnswer);

function swap() {
  knownWait.dropIfOver();
  usesRecoveryCode.value = !usesRecoveryCode.value;
}

async function sendCode({ code, recoveryCode }: Readonly<Record<CodeFieldName, string>>) {
  const failure = await properties.send(
    usesRecoveryCode.value
      ? { recoveryCode: withoutSpaces(recoveryCode) }
      : { code: withoutSpaces(code) },
  );
  knownWait.followAttempt(failure);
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
    :known-wait="knownWait.wait.value"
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
