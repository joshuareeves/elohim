<script setup lang="ts">
import { ref, shallowRef, watch } from "vue";

import type { AuthenticatorSetup } from "../../session/secondFactor";
import { type SignInStep, useSession } from "../../session/session";
import ActionButton from "../shared/ActionButton.vue";
import IconGlyph from "../shared/IconGlyph.vue";
import AuthenticatorSetupForm from "./AuthenticatorSetupForm.vue";

/**
 * Setting up the second factor that the user's role needs, as a step of signing in.
 * The secret is only here, and in the hub until the sign-in ends.
 */
const properties = defineProps<{ step: SignInStep }>();

const session = useSession();

const setup = shallowRef<AuthenticatorSetup>();
const loadFailure = ref<string>();
const isRetrying = ref(false);
/** Whether the button that had the focus went as the setup came. */
const hasRetried = ref(false);

/** Reads the setup. One that shows stays if that fails, since nothing says that it has changed. */
async function load() {
  const { step } = properties;
  const read = await session.readSignInSetup();
  // A newer step has a read of its own.
  if (step !== properties.step) return;
  if (read.isRead) setup.value = read.answer;
  loadFailure.value = read.isRead ? undefined : read.reason;
}
async function retry() {
  hasRetried.value = true;
  isRetrying.value = true;
  await load();
  isRetrying.value = false;
}
// Each answer of the hub gives another step, and may be about another sign-in of the user.
watch(() => properties.step, load, { immediate: true });
</script>

<template>
  <p>
    Your role needs a second factor. Scan the QR code with an authenticator app on your phone, then
    enter the first code that it shows.
  </p>
  <!-- Another form for another secret, so that no code of the old one stays in it. -->
  <AuthenticatorSetupForm
    v-if="setup !== undefined"
    :key="setup.key"
    :setup="setup"
    submit-label="Turn on and sign in"
    sending-label="Checking the code…"
    :send="(code) => session.confirmSignInSetup(code)"
    :last-answer="step"
    :takes-focus="hasRetried"
  />
  <!-- Always there, so that a screen reader says a failure when it comes. -->
  <p
    role="status"
    class="flex items-start gap-1.5 text-secondary text-warning empty:sr-only"
    data-setup-failure
  >
    <template v-if="setup === undefined && loadFailure !== undefined">
      <IconGlyph name="alert" class="mt-0.5" />
      <span class="min-w-0 wrap-anywhere">Couldn't load the QR code. {{ loadFailure }}</span>
    </template>
  </p>
  <div v-if="setup === undefined && loadFailure !== undefined" class="flex">
    <ActionButton
      variant="primary"
      :disabled-reason="isRetrying ? 'Trying again…' : undefined"
      @click="retry"
    >
      Retry
    </ActionButton>
  </div>
</template>
