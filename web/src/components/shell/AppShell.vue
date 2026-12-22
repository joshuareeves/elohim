<script setup lang="ts">
import { ref, watch } from "vue";
import { isNavigationFailure, NavigationFailureType, useRouter } from "vue-router";

import { type SignedInUser, useSession } from "../../session/session";
import BannerRegion from "../shared/BannerRegion.vue";
import PageBanner from "../shared/PageBanner.vue";
import AccountMenu from "./AccountMenu.vue";
import LiveIndicator from "./LiveIndicator.vue";
import NavigationRail, { type NavigationItem } from "./NavigationRail.vue";

/**
 * The frame around every page: skip link, nav rail with the user's menu, the page
 * itself, and the note that live updates have paused. Signing out goes to the
 * Overview first, so that a page with something to lose asks as it always does.
 */
defineProps<{ user: SignedInUser }>();

const NavigationItems: NavigationItem[] = [
  { label: "Overview", to: "/", icon: "overview" },
  { label: "Hosts", to: "/hosts", icon: "hosts" },
  { label: "Settings", to: "/settings", icon: "settings" },
];

const router = useRouter();
const session = useSession();

const isSigningOut = ref(false);
/** Why the user is still signed in, after signing out failed. */
const signOutFailure = ref<string>();

async function signOut() {
  if (isSigningOut.value) return;
  isSigningOut.value = true;
  signOutFailure.value = undefined;
  try {
    const failure = await router.push("/");
    // Anything else means that the user stays on the page.
    const isAtOverview =
      failure === undefined || isNavigationFailure(failure, NavigationFailureType.duplicated);
    if (isAtOverview) signOutFailure.value = await session.signOut();
  } finally {
    isSigningOut.value = false;
  }
}

watch(
  () => router.currentRoute.value.path,
  () => {
    signOutFailure.value = undefined;
  },
);
</script>

<template>
  <div class="flex h-full">
    <a
      href="#main"
      class="sr-only focus:not-sr-only focus:absolute focus:left-2 focus:top-2 focus:z-50 focus:rounded-control focus:bg-card focus:px-3 focus:py-2 focus:text-text"
    >
      Skip to content
    </a>
    <NavigationRail v-slot="{ expanded }" :items="NavigationItems">
      <AccountMenu :user="user" :expanded="expanded" @sign-out="signOut" />
    </NavigationRail>
    <main id="main" class="min-w-0 flex-1 overflow-y-auto" tabindex="-1">
      <BannerRegion class="px-6 pt-6">
        <PageBanner
          v-if="signOutFailure !== undefined"
          severity="warning"
          message="You're still signed in."
          :detail="signOutFailure"
          action-label="Sign out"
          @action="signOut"
        />
      </BannerRegion>
      <slot />
    </main>
    <LiveIndicator />
  </div>
</template>
