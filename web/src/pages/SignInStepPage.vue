<script setup lang="ts">
import { ref } from "vue";

import CodeForm from "../components/account/CodeForm.vue";
import EntryFrame from "../components/account/EntryFrame.vue";
import SignInSetupStep from "../components/account/SignInSetupStep.vue";
import IconGlyph from "../components/shared/IconGlyph.vue";
import TextButton from "../components/shared/TextButton.vue";
import { type SignInStep, useSession } from "../session/session";

/**
 * The step after the password, in place of the sign-in page: a code from the
 * authenticator app or a recovery code, or setting up the second factor. "Start over" ends the sign-in at the hub too
 * and goes back to the password, as the session does by itself when the time is over.
 */
defineProps<{ step: SignInStep }>();

const session = useSession();

const Titles: Record<SignInStep["name"], string> = {
  code: "Enter a code",
  setup: "Set up your second factor",
};

const isStartingOver = ref(false);
/** Why the step is still there, after starting over failed. */
const startOverFailure = ref<string>();

async function startOver() {
  if (isStartingOver.value) return;
  isStartingOver.value = true;
  startOverFailure.value = undefined;
  startOverFailure.value = await session.startOver();
  isStartingOver.value = false;
}
</script>

<template>
  <EntryFrame :title="Titles[step.name]" :title-takes-focus="step.name === 'setup'">
    <div class="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-1">
      <p class="min-w-0 wrap-anywhere">
        Signing in as <span class="font-medium text-text">{{ step.username }}</span>
      </p>
      <TextButton @click="startOver">Start over</TextButton>
    </div>
    <!-- Always there, so that a screen reader says a failure when it comes. -->
    <p
      role="status"
      class="flex items-start gap-1.5 text-secondary text-warning empty:sr-only"
      data-start-over-failure
    >
      <template v-if="startOverFailure !== undefined">
        <IconGlyph name="alert" class="mt-0.5" />
        <span class="min-w-0 wrap-anywhere">Couldn't start over. {{ startOverFailure }}</span>
      </template>
    </p>
    <SignInSetupStep v-if="step.name === 'setup'" :step="step" />
    <CodeForm
      v-else
      submit-label="Sign in"
      sending-label="Signing in…"
      :send="(entry) => session.enterCode(entry)"
      :last-answer="step"
    />
  </EntryFrame>
</template>
