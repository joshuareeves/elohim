<script setup lang="ts">
import {
  computed,
  nextTick,
  onBeforeUnmount,
  onMounted,
  ref,
  useId,
  useTemplateRef,
  watch,
} from "vue";

import {
  AgentDistributionSettings,
  asPlatform,
  enrollmentBannerOf,
  followMachine,
  isBundleShown,
  type KeptBundle,
  timeLeftText,
} from "../../hosts/enrollment";
import { useTokenIssue } from "../../hosts/tokenIssue";
import { type Platform, PanelLoadError } from "../../screens/dataSources";
import { resolvePointer } from "../../screens/pointer";
import { asFiniteNumber } from "../../screens/values";
import { useRoleReason } from "../../session/permissions";
import { useObjectEdit } from "../object/objectEdit";
import { registerPageHold } from "../object/pageHold";
import ActionButton from "../shared/ActionButton.vue";
import CodeBlock from "../shared/CodeBlock.vue";
import { StateTextClass, StateTintClass } from "../shared/healthState";
import IconGlyph from "../shared/IconGlyph.vue";

/**
 * A host's enrollment banner (internal): the bundle of a token that this page
 * issued, shown once with Copy and what to do with it, and the time left on the
 * token; or what became of the host's token, with Issue new token where that's
 * the fix (`enrollmentBannerOf`). In the banner that never asks first. It's
 * grey while nothing is wrong, and gone once the agent is up. `data` is the
 * API's machine.
 *
 * A screen reader says only its status line, when it changes, and never the
 * bundle with the token in it: the line is a live region from the start, and
 * names the banner, which takes the focus once it shows a new token's bundle.
 * When the banner changes while it has the focus, the focus goes to its button.
 * While a bundle shows, the page asks before it's left, and while a token is
 * being issued, its Save waits: the bundle has the port that the hub had.
 */
const properties = defineProps<{ data: unknown }>();

const tokenIssue = useTokenIssue();
const edit = useObjectEdit();

// Not while the hub is asked: its answer to another tab's read can have the
// new token before this tab has its bundle.
watch(
  [() => properties.data, tokenIssue.isIssuing],
  ([machine, isIssuing]) => {
    if (!isIssuing) followMachine(tokenIssue.machineId, machine);
  },
  { immediate: true },
);

const banner = computed(() => enrollmentBannerOf(properties.data, tokenIssue.kept.value));

const BundleQuestion = {
  title: "Leave without the bundle?",
  description:
    "The install bundle is shown only once. Once you leave, the agent needs a new token, with a new bundle.",
  confirmLabel: "Leave",
  cancelLabel: "Stay",
};
const BundleAndChangesQuestion = {
  title: "Leave without saving, and without the bundle?",
  description:
    "You have unsaved changes, and the install bundle is shown only once. If you leave now, the changes are lost, and the agent needs a new token, with a new bundle.",
  confirmLabel: "Discard changes and leave",
  cancelLabel: "Stay",
};
registerPageHold({
  leaveQuestion: (hasUnsavedChanges) => {
    if (!isBundleShown(properties.data, tokenIssue.kept.value)) return undefined;
    return hasUnsavedChanges ? BundleAndChangesQuestion : BundleQuestion;
  },
  saveBlockedReason: () =>
    tokenIssue.isIssuing.value
      ? "Wait until the new token is issued: its bundle has the host's port."
      : undefined,
});

// Whole minutes are enough: the clock needn't tick by the second.
const ClockMilliseconds = 5_000;
const now = ref(Date.now());
const clock = setInterval(() => {
  now.value = Date.now();
}, ClockMilliseconds);
onBeforeUnmount(() => {
  clearInterval(clock);
});
const timeLeft = computed(() => {
  const expiresAt = banner.value?.tokenExpiresAt;
  return expiresAt === undefined ? undefined : timeLeftText(expiresAt, now.value);
});

// The last word of the line, once the banner is gone: but only if there was one,
// and the agent is up with the token.
const hadBanner = ref(false);
watch(
  banner,
  (shown) => {
    if (shown !== undefined) hadBanner.value = true;
  },
  { immediate: true },
);
const statusLine = computed(() => {
  if (banner.value !== undefined) return banner.value.statusLine;
  const isUp = resolvePointer(properties.data, "/state") === "up";
  const isTokenUsed = resolvePointer(properties.data, "/tokenState") === "used";
  return hadBanner.value && isUp && isTokenUsed ? "Agent is up" : "";
});

const platform = computed<Platform | undefined>(() => {
  const kept = tokenIssue.kept.value;
  return kept?.kind === "shown"
    ? kept.platform
    : asPlatform(resolvePointer(properties.data, "/platform"));
});
const port = computed(() => asFiniteNumber(resolvePointer(properties.data, "/port")));

const roleReason = useRoleReason("manageMachines");
const blockedReason = computed(() => {
  if (roleReason.value !== undefined) return roleReason.value;
  if (tokenIssue.isIssuing.value) return "Issuing a new token…";
  if (edit?.value?.isDirty() === true)
    return "Save or discard the changes in Settings first: the bundle has the host's port.";
  if (platform.value === undefined || port.value === undefined)
    return "Issue it in Settings, where you pick the platform: the hub doesn't say this host's.";
  return undefined;
});

const failure = ref<string>();
async function issueNew() {
  if (platform.value === undefined || port.value === undefined) return;
  failure.value = undefined;
  try {
    await tokenIssue.issue(platform.value, port.value);
  } catch (issueError) {
    if (!(issueError instanceof PanelLoadError)) console.error(issueError);
    failure.value =
      issueError instanceof PanelLoadError
        ? issueError.message
        : "Something went wrong asking the hub.";
  }
}
// A failure is about the banner it was shown in.
watch(
  () => banner.value?.form,
  () => {
    if (!tokenIssue.isIssuing.value) failure.value = undefined;
  },
);

const section = useTemplateRef("section");
const actionButton = useTemplateRef("actionButton");
const statusId = useId();

async function focusNewBundle(kept: KeptBundle | undefined) {
  if (kept?.kind !== "shown" || !kept.wantsFocus) return;
  kept.wantsFocus = false;
  await nextTick();
  section.value?.focus();
}
onMounted(() => void focusNewBundle(tokenIssue.kept.value));
watch(tokenIssue.kept, (kept) => void focusNewBundle(kept));

// Asked before the page shows the change, while what had the focus is still there.
watch(
  () => banner.value?.form,
  async (form, earlierForm) => {
    const element = section.value;
    if (form === earlierForm || element?.contains(document.activeElement) !== true) return;
    await nextTick();
    if (form === undefined) element.closest("main")?.querySelector("h1")?.focus();
    else if (actionButton.value !== null) actionButton.value.focus();
    else element.focus();
  },
);
</script>

<template>
  <section
    ref="section"
    tabindex="-1"
    :aria-labelledby="statusId"
    :class="
      banner
        ? [
            'flex flex-col gap-3 rounded-card border px-4 py-3 text-body',
            StateTintClass[banner.severity],
          ]
        : 'sr-only'
    "
  >
    <div class="flex flex-wrap items-start gap-3">
      <IconGlyph
        v-if="banner && banner.severity !== 'informational'"
        name="alert"
        class="mt-0.5"
        :class="StateTextClass[banner.severity]"
      />
      <div class="flex min-w-0 flex-1 basis-menu flex-col gap-0.5 wrap-anywhere">
        <p :id="statusId" role="status" class="font-medium text-text">{{ statusLine }}</p>
        <template v-if="banner">
          <p v-if="banner.message" class="text-text">{{ banner.message }}</p>
          <p v-if="banner.detail" class="text-text-2">{{ banner.detail }}</p>
          <p v-if="banner.missingSettings.length > 0">
            <RouterLink
              :to="AgentDistributionSettings"
              class="text-link hover:text-link-hover hover:underline"
              >Go to the agent distribution settings</RouterLink
            >
          </p>
          <p v-if="timeLeft" class="text-text-secondary">{{ timeLeft }}</p>
        </template>
      </div>
      <ActionButton
        v-if="banner?.offersNewToken"
        ref="actionButton"
        :disabled-reason="blockedReason"
        @click="issueNew"
        >Issue new token</ActionButton
      >
    </div>
    <template v-if="banner?.bundle">
      <p class="text-text-2">
        <template v-for="(part, partIndex) in banner.bundle.instructions" :key="partIndex"
          ><code v-if="part.isCode" class="font-mono text-secondary text-text">{{ part.text }}</code
          ><template v-else>{{ part.text }}</template></template
        >
      </p>
      <CodeBlock :text="banner.bundle.text" label="install bundle" />
    </template>
    <!-- Always there, so that a screen reader says a failure when it comes. -->
    <p role="status" class="text-warning empty:sr-only">
      <template v-if="failure">Couldn't issue a new token. {{ failure }}</template>
    </p>
  </section>
</template>
