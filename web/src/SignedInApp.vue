<script setup lang="ts">
import { VUE_QUERY_CLIENT } from "@tanstack/vue-query";
import { onMounted, onUnmounted, provide, toRef } from "vue";

import AppShell from "./components/shell/AppShell.vue";
import { focusHeading } from "./components/shell/headingFocus";
import { dropKeptBundles } from "./hosts/enrollment";
import { createLiveChannel, liveChannelKey, liveChannelUrl } from "./live/liveChannel";
import { createAppQueryClient } from "./screens/queryClient";
import { signedInUserKey } from "./session/permissions";
import { type SignedInUser, useSession } from "./session/session";

/**
 * The app as one user has it, from signing in to the end of their session. All
 * that it knows from the hub is made here and goes with it: what was read, the
 * live channel, and any install bundle. Give it another key for each entry.
 */
const properties = defineProps<{
  user: SignedInUser;
  /** Whether it takes the place of a page outside the shell, and the focus with it. */
  replacesPage: boolean;
  /** How many recovery codes the user had left after signing in here with one. */
  recoveryCodesLeft?: number;
  /** Whether they set their second factor up while signing in here, and never saw the recovery codes. */
  hasLostRecoveryCodes?: boolean;
}>();

const session = useSession();
provide(signedInUserKey, toRef(properties, "user"));

const queryClient = createAppQueryClient();
provide(VUE_QUERY_CLIENT, queryClient);
queryClient.mount();

const live = createLiveChannel(liveChannelUrl(window.location), () => session.check());
provide(liveChannelKey, live);

let stopFocusing: (() => void) | undefined;
onMounted(() => {
  const main = document.getElementById("main");
  if (properties.replacesPage && main !== null) stopFocusing = focusHeading(main);
});

onUnmounted(() => {
  stopFocusing?.();
  live.close();
  queryClient.unmount();
  queryClient.clear();
  dropKeptBundles();
});
</script>

<template>
  <AppShell
    :user="user"
    :recovery-codes-left="recoveryCodesLeft"
    :has-lost-recovery-codes="hasLostRecoveryCodes"
  >
    <RouterView />
  </AppShell>
</template>
