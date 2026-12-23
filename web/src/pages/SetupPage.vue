<script setup lang="ts">
import AccountForm, { type AccountField } from "../components/account/AccountForm.vue";
import EntryFrame from "../components/account/EntryFrame.vue";
import { newPasswordError, newPasswordHint } from "../session/newPassword";
import { useSession } from "../session/session";

/**
 * Creating the hub's first user, an admin, who goes on to setting up their second
 * factor. It shows in place of everything else while the hub has no users.
 */
const session = useSession();

const fields: AccountField<"token" | "username" | "password" | "repeatPassword">[] = [
  {
    name: "token",
    label: "Setup token",
    autocomplete: "off",
    hint: "It's in the hub's log, and valid for an hour. Restarting the hub gives a new one.",
    emptyError: "Enter the setup token from the hub's log.",
  },
  {
    name: "username",
    label: "Username",
    autocomplete: "username",
    hint: "Letters, digits, dots, underscores and hyphens.",
    emptyError: "Enter a username.",
  },
  {
    name: "password",
    label: "Password",
    type: "password",
    autocomplete: "new-password",
    hint: newPasswordHint,
    emptyError: "Enter a password.",
    check: newPasswordError,
  },
  {
    name: "repeatPassword",
    label: "Repeat password",
    type: "password",
    autocomplete: "new-password",
    emptyError: "Enter the password again.",
    check: (repeatedPassword, { password }) =>
      repeatedPassword === password ? undefined : "This isn't the same password.",
  },
];
</script>

<template>
  <EntryFrame title="Set up this hub">
    <p>Create the first user, who is an admin.</p>
    <AccountForm
      :fields="fields"
      submit-label="Create admin"
      sending-label="Creating the admin…"
      :send="({ token, username, password }) => session.completeSetup(token, username, password)"
      takes-focus
    />
  </EntryFrame>
</template>
