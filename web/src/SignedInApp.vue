<script setup lang="ts">
import { VUE_QUERY_CLIENT } from "@tanstack/vue-query";
import { onMounted, onUnmounted, provide, watch } from "vue";

import AppShell from "./components/shell/AppShell.vue";
import { focusHeading } from "./components/shell/headingFocus";
import { dropKeptBundles } from "./hosts/enrollment";
import { createLiveChannel, liveChannelKey, liveChannelUrl } from "./live/liveChannel";
import { createAppQueryClient } from "./screens/queryClient";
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
}>();

const session = useSession();

const queryClient = createAppQueryClient();
provide(VUE_QUERY_CLIENT, queryClient);
queryClient.mount();

const live = createLiveChannel(liveChannelUrl(window.location));
provide(liveChannelKey, live);
// A drop may be the end of the session: the browser doesn't say why.
watch(live.state, (state) => {
  if (state === "reconnecting") void session.check();
});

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
  <AppShell :user="user">
    <RouterView />
  </AppShell>
</template>
