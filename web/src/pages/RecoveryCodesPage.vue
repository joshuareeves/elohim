<script setup lang="ts">
import EntryFrame from "../components/account/EntryFrame.vue";
import RecoveryCodeList from "../components/account/RecoveryCodeList.vue";

/**
 * The recovery codes of a second factor that was set up while signing in, in place of
 * the app until the user chooses Continue. The user is signed in by then.
 */
defineProps<{ codes: readonly string[]; username: string }>();

defineEmits<{ continue: [] }>();
</script>

<template>
  <EntryFrame title="Save your recovery codes" title-takes-focus>
    <p>Your second factor is on, and you're signed in.</p>
    <RecoveryCodeList :codes="codes" :username="username" @continue="$emit('continue')" />
  </EntryFrame>
</template>
