<script setup lang="ts">
import { computed } from "vue";

import PageCover from "./components/shell/PageCover.vue";
import ConnectingPage from "./pages/ConnectingPage.vue";
import HubUnreachablePage from "./pages/HubUnreachablePage.vue";
import RecoveryCodesPage from "./pages/RecoveryCodesPage.vue";
import SetupPage from "./pages/SetupPage.vue";
import SignInPage from "./pages/SignInPage.vue";
import SignInStepPage from "./pages/SignInStepPage.vue";
import { formatMoment } from "./screens/values";
import {
  LostNewPasswordText,
  type RestoredData,
  type SignedOutCause,
  useSession,
} from "./session/session";
import SignedInApp from "./SignedInApp.vue";

/**
 * The app, or what shows in its place at the same address while nobody is
 * signed in. The address never changes for it, so there's none to go back to
 * that somebody could have made up.
 */
const session = useSession();
const { view } = session;

const cover = computed(() => (view.value.kind === "signedIn" ? view.value.cover : undefined));

const SignedOutNotes: Record<SignedOutCause, string> = {
  ended: "Your session has ended. Anything that wasn't saved is lost.",
  signedOut: "You're signed out.",
  alreadySetUp:
    "This hub is set up already. If that wasn't you, somebody else did it, with the setup token from its log.",
  codeTimeOver: "The time to enter a code is over. Sign in with your password again.",
  codeTimeOverWithTemporaryPassword:
    "The time to enter a code is over. Sign in with the temporary password again. It works for one hour after it was made.",
  newPasswordTimeOver:
    "The time to choose a new password is over. Sign in with the temporary password again. It works for one hour after it was made.",
  setupTimeOver: "The time to set up your second factor is over. Sign in with your password again.",
  setupTimeOverWithNewPassword:
    "The time to set up your second factor is over. Sign in with your new password.",
  stepEnded: "That sign-in has ended. Sign in with your password again.",
  firstCodeAnswerLost:
    "The hub's answer got lost, so your second factor may be on. Sign in with your password again. If you're asked for a code, make new recovery codes on your account page afterwards: the first ones can't be shown again.",
  newPasswordAnswerLost: LostNewPasswordText,
};

/** What the hub was restored to, and what to sign in with since then. */
function restoredNote({ dataFrom, isReplacedData }: RestoredData): string {
  const time = formatMoment(dataFrom);
  const source = isReplacedData ? `the data that it had until ${time}` : time;
  return `This hub was restored to ${source}. Sign in with the password and the authenticator that you had then.`;
}

/** Why the page shows that is there in place of the app, if there's a reason to say. */
const entryNote = computed(() => {
  if (view.value.kind === "signedOut") {
    const { cause, restoredData } = view.value;
    const notes: string[] = [];
    if (cause !== undefined) notes.push(SignedOutNotes[cause]);
    if (restoredData !== undefined) notes.push(restoredNote(restoredData));
    return notes.length === 0 ? undefined : notes.join(" ");
  }
  return view.value.kind === "signInStep" && view.value.step.name === "newPassword"
    ? "You signed in with a temporary password. Choose a new one to go on."
    : undefined;
});
</script>

<template>
  <RecoveryCodesPage
    v-if="view.kind === 'signedIn' && view.recoveryCodes !== undefined"
    :codes="view.recoveryCodes"
    :username="view.user.username"
    @continue="session.dropRecoveryCodes()"
  />
  <SignedInApp
    v-else-if="view.kind === 'signedIn'"
    :key="view.entry"
    :user="view.user"
    :replaces-page="view.replacesPage"
    :recovery-codes-left="view.recoveryCodesLeft"
    :has-lost-recovery-codes="view.hasLostRecoveryCodes"
  />
  <SetupPage v-else-if="view.kind === 'needsSetup'" />
  <!-- Another one for another user or step, so that nothing typed for one is sent for the other. -->
  <SignInStepPage
    v-else-if="view.kind === 'signInStep'"
    :key="`${view.step.name} ${view.step.username}`"
    :step="view.step"
    :note="entryNote"
  />
  <SignInPage v-else-if="view.kind === 'signedOut'" :note="entryNote" />
  <HubUnreachablePage v-else-if="view.kind === 'unreachable'" :reason="view.reason" />
  <ConnectingPage v-else />
  <PageCover v-if="cover">
    <HubUnreachablePage v-if="cover.kind === 'unreachable'" :reason="cover.reason" />
    <ConnectingPage v-else-if="cover.kind === 'connecting'" />
  </PageCover>
  <!-- There before any note, or a screen reader might not say one that comes with its page. -->
  <p role="status" class="sr-only">{{ entryNote }}</p>
</template>
