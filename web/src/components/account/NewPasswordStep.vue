<script setup lang="ts">
import { useSession } from "../../session/session";
import AccountForm from "./AccountForm.vue";
import { newPasswordFields } from "./newPasswordFields";

/**
 * Choosing a password in place of a temporary one, as a step of signing in. The first
 * field takes the focus.
 */
defineProps<{ username: string }>();

const session = useSession();
</script>

<template>
  <AccountForm
    :fields="newPasswordFields"
    submit-label="Save new password"
    sending-label="Saving the new password…"
    :send="({ newPassword }) => session.chooseNewPassword(newPassword)"
    takes-focus
  >
    <!-- Says to a password manager whose password it is. -->
    <input type="text" name="username" autocomplete="username" :value="username" readonly hidden />
  </AccountForm>
</template>
