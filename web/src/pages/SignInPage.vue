<script setup lang="ts">
import AccountForm, { type AccountField } from "../components/account/AccountForm.vue";
import EntryFrame from "../components/account/EntryFrame.vue";
import { useSession } from "../session/session";

/**
 * Signing in, in place of whatever the address leads to, which shows once the
 * user is in. `note` says why the page shows, if there's a reason to; the app
 * also announces it.
 */
defineProps<{ note?: string }>();

const session = useSession();

const Fields: AccountField<"username" | "password">[] = [
  {
    name: "username",
    label: "Username",
    autocomplete: "username",
    emptyError: "Enter your username.",
  },
  {
    name: "password",
    label: "Password",
    type: "password",
    autocomplete: "current-password",
    emptyError: "Enter your password.",
  },
];
</script>

<template>
  <EntryFrame title="Sign in">
    <p v-if="note" data-entry-note>{{ note }}</p>
    <AccountForm
      :fields="Fields"
      submit-label="Sign in"
      sending-label="Signing in…"
      :send="({ username, password }) => session.signIn(username, password)"
      takes-focus
    />
  </EntryFrame>
</template>
