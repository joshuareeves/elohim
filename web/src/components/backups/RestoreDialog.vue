<script setup lang="ts">
import { useQueryClient } from "@tanstack/vue-query";
import {
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogOverlay,
  AlertDialogPortal,
  AlertDialogRoot,
  AlertDialogTitle,
} from "reka-ui";
import { ref } from "vue";

import type { RestoreChoice } from "../../backups/backupTexts";
import { readShownAgain } from "../../screens/operationSaves";
import type { AttemptFailure } from "../../session/attempts";
import { useSession } from "../../session/session";
import AccountForm, { type AccountField } from "../account/AccountForm.vue";
import { authenticatorCodeField, withoutSpaces } from "../account/codeFields";
import ActionButton from "../shared/ActionButton.vue";

/**
 * Asks for a code from the authenticator app before the hub is restored to `choice`, and
 * has the hub begin. It's open for as long as it's there: take it away on `close`. `start`
 * says that the restore has begun, or may have: if the hub's answer got lost, the dialog
 * stays and says so. With `blockedReason` it stays too, with the code that was typed, and
 * says why restoring isn't possible now.
 */
const properties = defineProps<{ choice: RestoreChoice; blockedReason?: string }>();

const emit = defineEmits<{ start: []; close: [] }>();

const session = useSession();
const queryClient = useQueryClient();

const CodeOnlyText =
  "Enter the 6 digits from your authenticator app. A recovery code doesn't work here.";
const codeField: AccountField<"code"> = {
  ...authenticatorCodeField("6 digits. A recovery code doesn't work here."),
  label: "Code from your authenticator app",
  // The hub refuses it too. It needn't get to see a recovery code for that.
  check: (code) => (/^[0-9]{6}$/.test(withoutSpaces(code)) ? undefined : CodeOnlyText),
};

const isSending = ref(false);

async function restore({
  code,
}: Readonly<Record<"code", string>>): Promise<AttemptFailure | undefined> {
  isSending.value = true;
  const outcome = await session.startRestore(properties.choice.name, withoutSpaces(code));
  isSending.value = false;
  if (outcome.kind === "started" || outcome.kind === "unanswered") emit("start");
  // Also after a refusal: the page isn't as the hub has it.
  void readShownAgain(queryClient);
  if (outcome.kind === "unanswered") return { kind: "text", text: outcome.text };
  if (outcome.kind !== "started") return outcome;
  emit("close");
  return undefined;
}

/** Not while the code is on its way: what comes of it shows here. */
function close() {
  if (!isSending.value) emit("close");
}
</script>

<template>
  <AlertDialogRoot open @update:open="close">
    <AlertDialogPortal>
      <AlertDialogOverlay class="fixed inset-0 z-40 bg-rail/80" />
      <AlertDialogContent
        class="fixed top-1/2 left-1/2 z-50 flex max-h-[90vh] w-dialog max-w-[90vw] -translate-x-1/2 -translate-y-1/2 flex-col gap-3 overflow-y-auto rounded-card border border-border bg-card p-4 shadow-floating"
      >
        <AlertDialogTitle class="text-heading font-semibold wrap-anywhere text-text"
          >Restore {{ choice.subject }}?</AlertDialogTitle
        >
        <AlertDialogDescription as="div" class="flex flex-col gap-3 text-body text-text-2">
          <p>
            All settings, users, hosts and the audit log go back to that time, and so do the
            charts{{ choice.isReplacedData ? "" : " if the backup has them" }}. The hub restarts,
            and everybody has to sign in again.
          </p>
          <p>Sign in with the password and the authenticator that you had then.</p>
          <p>Hosts whose agent got a new certificate since then need a new token afterwards.</p>
        </AlertDialogDescription>
        <AccountForm
          :fields="[codeField]"
          submit-label="Restore"
          sending-label="Checking the code…"
          :blocked-reason="blockedReason"
          :send="restore"
          is-in-dialog
          takes-focus
        >
          <template v-if="blockedReason !== undefined" #after>
            <p class="text-secondary text-warning">{{ blockedReason }}</p>
          </template>
          <template #actions>
            <ActionButton
              :disabled-reason="isSending ? 'Checking the code…' : undefined"
              @click="close"
              >Cancel</ActionButton
            >
          </template>
        </AccountForm>
      </AlertDialogContent>
    </AlertDialogPortal>
  </AlertDialogRoot>
</template>
