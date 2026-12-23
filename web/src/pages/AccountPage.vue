<script setup lang="ts">
import { computed, ref } from "vue";

import AccountForm, { type AccountField } from "../components/account/AccountForm.vue";
import SecondFactorCard from "../components/account/SecondFactorCard.vue";
import PanelCard from "../components/screen/PanelCard.vue";
import { useDocumentTitle } from "../components/shell/documentTitle";
import PageFrame from "../components/shell/PageFrame.vue";
import { newPasswordError, newPasswordHint } from "../session/newPassword";
import { useSession } from "../session/session";

/**
 * The account of the user who is signed in. Changing the password is a form with
 * its own button, not the Save bar: it's one act, and nothing of it is stored to show.
 * The second factor has a card of its own.
 */
const session = useSession();
useDocumentTitle(() => "Your account");

const username = computed(() =>
  session.view.value.kind === "signedIn" ? session.view.value.user.username : "",
);

const fields: AccountField<"currentPassword" | "newPassword" | "repeatPassword">[] = [
  {
    name: "currentPassword",
    label: "Current password",
    type: "password",
    autocomplete: "current-password",
    emptyError: "Enter your current password.",
  },
  {
    name: "newPassword",
    label: "New password",
    type: "password",
    autocomplete: "new-password",
    hint: newPasswordHint,
    emptyError: "Enter a new password.",
    check: newPasswordError,
  },
  {
    name: "repeatPassword",
    label: "Repeat password",
    type: "password",
    autocomplete: "new-password",
    emptyError: "Enter the new password again.",
    check: (repeatedPassword, { newPassword }) =>
      repeatedPassword === newPassword ? undefined : "This isn't the same password.",
  },
];

const isChanged = ref(false);

async function change({
  currentPassword,
  newPassword,
}: Readonly<Record<"currentPassword" | "newPassword", string>>) {
  isChanged.value = false;
  const failure = await session.changePassword(currentPassword, newPassword);
  isChanged.value = failure === undefined;
  return failure;
}
</script>

<template>
  <PageFrame title="Your account">
    <PanelCard title="Change password" status="ready" framed>
      <AccountForm
        class="max-w-lg"
        :fields="fields"
        submit-label="Change password"
        sending-label="Changing the password…"
        :send="change"
        @change="isChanged = false"
      >
        <!-- Says to a password manager whose password it is. -->
        <input
          type="text"
          name="username"
          autocomplete="username"
          :value="username"
          readonly
          hidden
        />
        <template #after>
          <p role="status" class="empty:sr-only">
            <template v-if="isChanged"
              >Your password was changed, and your other sessions were signed out.</template
            >
          </p>
        </template>
      </AccountForm>
    </PanelCard>
    <SecondFactorCard :username="username" />
  </PageFrame>
</template>
