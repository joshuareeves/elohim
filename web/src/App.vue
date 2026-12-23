<script setup lang="ts">
import { computed } from "vue";

import PageCover from "./components/shell/PageCover.vue";
import ConnectingPage from "./pages/ConnectingPage.vue";
import HubUnreachablePage from "./pages/HubUnreachablePage.vue";
import SetupPage from "./pages/SetupPage.vue";
import SignInPage from "./pages/SignInPage.vue";
import SignInStepPage from "./pages/SignInStepPage.vue";
import { type SignedOutCause, useSession } from "./session/session";
import SignedInApp from "./SignedInApp.vue";

/**
 * The app, or what shows in its place at the same address while nobody is
 * signed in. The address never changes for it, so there's none to go back to
 * that somebody could have made up.
 */
const { view } = useSession();

const cover = computed(() => (view.value.kind === "signedIn" ? view.value.cover : undefined));

const SignedOutNotes: Record<SignedOutCause, string> = {
  ended: "Your session has ended. Anything that wasn't saved is lost.",
  signedOut: "You're signed out.",
  alreadySetUp:
    "This hub is set up already. If that wasn't you, somebody else did it, with the setup token from its log.",
  stepTimeOver: "The time to enter a code is over. Sign in with your password again.",
  stepEnded: "That sign-in has ended. Sign in with your password again.",
};
const signedOutNote = computed(() =>
  view.value.kind === "signedOut" && view.value.cause !== undefined
    ? SignedOutNotes[view.value.cause]
    : undefined,
);
</script>

<template>
  <SignedInApp
    v-if="view.kind === 'signedIn'"
    :key="view.entry"
    :user="view.user"
    :replaces-page="view.replacesPage"
    :recovery-codes-left="view.recoveryCodesLeft"
  />
  <SetupPage v-else-if="view.kind === 'needsSetup'" />
  <!-- Another one for another user, so that nothing typed for one is sent for the other. -->
  <SignInStepPage
    v-else-if="view.kind === 'signInStep'"
    :key="view.step.username"
    :step="view.step"
  />
  <SignInPage v-else-if="view.kind === 'signedOut'" :note="signedOutNote" />
  <HubUnreachablePage v-else-if="view.kind === 'unreachable'" :reason="view.reason" />
  <ConnectingPage v-else />
  <PageCover v-if="cover">
    <HubUnreachablePage v-if="cover.kind === 'unreachable'" :reason="cover.reason" />
    <ConnectingPage v-else-if="cover.kind === 'connecting'" />
  </PageCover>
  <!-- There before any note, or a screen reader might not say one that comes with its page. -->
  <p role="status" class="sr-only">{{ signedOutNote }}</p>
</template>
