<script setup lang="ts">
import { computed, ref, useId, useTemplateRef, watch } from "vue";

import type { Backups } from "../../backups/backups";
import {
  failureText,
  replacedDataProblemText,
  type RestoreChoice,
  restoreChoices,
  restoredSubject,
  runningReason,
  StuckText,
} from "../../backups/backupTexts";
import { useRoleReason } from "../../session/permissions";
import ReplacedDataRow from "../backups/ReplacedDataRow.vue";
import RestartCover from "../backups/RestartCover.vue";
import RestoreDialog from "../backups/RestoreDialog.vue";
import ActionButton from "../shared/ActionButton.vue";
import BannerRegion from "../shared/BannerRegion.vue";
import { useFocusHandover } from "../shared/focusHandover";
import PageBanner from "../shared/PageBanner.vue";

/**
 * Restoring the hub (internal): a list to choose from, and Restore, which asks for a code.
 * Below, the data that the last restore replaced, which can be deleted. What was chosen
 * stays while `backups`, as last read at `loadedAt`, is read again and again, also if it's
 * missing in between, and can be restored only while it's there. Once a restore runs, a hub
 * that doesn't answer (`isUnanswered`) is restarting, and a page that says so covers the app.
 */
const properties = defineProps<{ backups: Backups; loadedAt: number; isUnanswered: boolean }>();

const choices = computed(() => restoreChoices(properties.backups));
const chosenName = ref("");
const chosen = computed(() => {
  for (const choice of choices.value)
    if (choice.name === chosenName.value && !choice.isRefused) return choice;
  return undefined;
});
const isChoiceGone = computed(() => chosenName.value !== "" && chosen.value === undefined);
const GoneText = "What you chose can't be restored any more.";

/** When the hub may have begun a restore asked for here, in Unix milliseconds: until it's read again, `backups` can't have that. */
const startedAt = ref(0);
/** The name that it was asked for with. */
const startedName = ref<string>();
const isRestoring = computed(
  () => properties.backups.current?.kind === "restore" || startedAt.value >= properties.loadedAt,
);
const busyReason = computed(() =>
  runningReason(isRestoring.value ? "restore" : properties.backups.current?.kind),
);
const restoringSubject = computed(() => {
  const { current } = properties.backups;
  return restoredSubject(
    properties.backups,
    current?.kind === "restore" ? current.restoredName : startedName.value,
  );
});
const lastFailureText = computed(() => {
  const { lastFailure: failure } = properties.backups;
  return failure?.kind === "restore" ? failureText(failure) : undefined;
});

const roleReason = useRoleReason("manageHub");
const roleReasonId = useId();
/** Why what is chosen can't be restored now, whoever asks. */
const choiceBlockedReason = computed(() => {
  if (busyReason.value !== undefined) return busyReason.value;
  if (isChoiceGone.value) return GoneText;
  return properties.backups.folder.isStuck && chosen.value?.isReplacedData === false
    ? StuckText
    : undefined;
});
const blockedReason = computed(() => {
  const reason = roleReason.value ?? choiceBlockedReason.value;
  if (reason !== undefined) return reason;
  if (choices.value.length === 0) return "There's nothing to restore.";
  return chosen.value === undefined ? "Choose a backup first." : undefined;
});

/** What the dialog asks about, while it's open. */
const askedAbout = ref<RestoreChoice>();
watch(roleReason, (reason) => {
  if (reason !== undefined) askedAbout.value = undefined;
});

function start() {
  startedAt.value = Date.now();
  startedName.value = askedAbout.value?.name;
}

const restoreButton = useTemplateRef("restoreButton");
const replacedDataRow = useTemplateRef("replacedDataRow");
useFocusHandover(
  () => properties.backups.replacedData !== undefined,
  () => replacedDataRow.value?.contains(document.activeElement) === true,
  () => restoreButton.value?.focus(),
);
</script>

<template>
  <BannerRegion>
    <PageBanner
      v-if="lastFailureText"
      severity="warning"
      :message="lastFailureText.message"
      :detail="lastFailureText.detail"
    />
    <PageBanner
      v-if="backups.replacedDataProblem"
      severity="warning"
      :message="replacedDataProblemText(backups.replacedDataProblem)"
    />
  </BannerRegion>
  <p class="max-w-2xl text-text-2">
    Puts the hub back to the time of a backup. Everything since then is replaced, and everybody has
    to sign in again.
  </p>
  <p v-if="roleReason" :id="roleReasonId" class="text-secondary text-text-secondary">
    {{ roleReason }}
  </p>
  <div class="flex flex-wrap items-center gap-2">
    <select
      v-model="chosenName"
      aria-label="Backup to restore"
      class="h-control min-w-0 max-w-lg flex-1 rounded-control border border-border bg-card px-3 text-body max-md:basis-full"
      :class="
        roleReason || choices.length === 0 ? 'cursor-not-allowed text-text-secondary' : 'text-text'
      "
      :disabled="roleReason !== undefined || choices.length === 0"
      :aria-describedby="roleReason ? roleReasonId : undefined"
    >
      <option value="">Choose a backup</option>
      <option
        v-for="choice in choices"
        :key="choice.name"
        :value="choice.name"
        :disabled="choice.isRefused"
      >
        {{ choice.label }}
      </option>
    </select>
    <ActionButton
      ref="restoreButton"
      variant="destructive"
      :disabled-reason="blockedReason"
      @click="askedAbout = chosen"
      >Restore</ActionButton
    >
  </div>
  <!-- Always there, so that a screen reader says what comes. -->
  <p role="status" class="text-text-2 wrap-anywhere empty:sr-only">
    <template v-if="isRestoring"
      >Restoring {{ restoringSubject }}. The hub restarts by itself then.</template
    >
    <template v-else-if="isChoiceGone">{{ GoneText }} Choose again.</template>
  </p>
  <div v-if="backups.replacedData" ref="replacedDataRow">
    <ReplacedDataRow :replaced-data="backups.replacedData" :running-reason="busyReason" />
  </div>
  <RestoreDialog
    v-if="askedAbout"
    :choice="askedAbout"
    :blocked-reason="choiceBlockedReason"
    @start="start"
    @close="askedAbout = undefined"
  />
  <RestartCover v-if="isRestoring && isUnanswered" />
</template>
