<script setup lang="ts">
import { computed, ref, watch } from "vue";
import { useQueryClient } from "@tanstack/vue-query";

import type { Backups } from "../../backups/backups";
import {
  backupBlockedReason,
  failureText,
  fileSystemText,
  folderProblem,
  runningReason,
  SameDiskWarning,
  StuckText,
} from "../../backups/backupTexts";
import { PanelLoadError, useScreenDataSources } from "../../screens/dataSources";
import { readShownAgain } from "../../screens/operationSaves";
import { formatMoment, formatValue } from "../../screens/values";
import { useRoleReason } from "../../session/permissions";
import BackupFolderSetup from "../backups/BackupFolderSetup.vue";
import BackupList from "../backups/BackupList.vue";
import MetricHistorySwitch from "../backups/MetricHistorySwitch.vue";
import ActionButton from "../shared/ActionButton.vue";
import BannerRegion from "../shared/BannerRegion.vue";
import NoValue from "../shared/NoValue.vue";
import PageBanner from "../shared/PageBanner.vue";

/**
 * Backing the hub up (internal): what the hub sees of its backup folder, or how to give it
 * one, the switch for the metric history, Back up now, and the backups that are there. A
 * backup goes on in the hub, whichever tab began it: what becomes of it shows in `backups`,
 * the state of the backups as last read at `loadedAt`.
 */
const properties = defineProps<{ backups: Backups; loadedAt: number; screenId: string }>();

const sources = useScreenDataSources();
const queryClient = useQueryClient();

const folder = computed(() => properties.backups.folder);
const folderProblemText = computed(() => folderProblem(properties.backups));
const lastFailureText = computed(() => {
  const { lastFailure: failure } = properties.backups;
  return failure?.kind === "backup" ? failureText(failure) : undefined;
});

const hasBackups = computed(() => properties.backups.backups.length > 0);
const isFolderUsable = computed(
  () =>
    folder.value.state === "writable" || (folder.value.state === "readOnly" && hasBackups.value),
);
/** What shows in place of a list that has nothing. */
const emptyText = computed(() => {
  const { unreadableFiles, isListOld } = properties.backups;
  if (hasBackups.value || unreadableFiles.length > 0) return undefined;
  if (isListOld) return "The list of the backups is still being read.";
  return folder.value.state === "writable" ? "No backups yet." : undefined;
});

/** When the hub was asked for a backup, in Unix milliseconds: until it's read again, `backups` can't have that. */
const askedAt = ref(0);
const isAsking = ref(false);
const askFailure = ref<string>();
const isBackingUp = computed(
  () =>
    isAsking.value ||
    properties.backups.current?.kind === "backup" ||
    askedAt.value >= properties.loadedAt,
);

const isDone = ref(false);
// A backup can also be running when the page opens.
let lastBackupBefore = properties.backups.lastBackupAt;
watch(isBackingUp, (isRunning) => {
  const { lastBackupAt } = properties.backups;
  if (isRunning) lastBackupBefore = lastBackupAt;
  // The hub may also have ended meanwhile, and the backup with it.
  isDone.value = !isRunning && lastBackupAt !== undefined && lastBackupAt !== lastBackupBefore;
});

const roleReason = useRoleReason("manageHub");
const blockedReason = computed(
  () =>
    roleReason.value ??
    runningReason(isBackingUp.value ? "backup" : properties.backups.current?.kind) ??
    backupBlockedReason(properties.backups),
);

async function backUp() {
  askFailure.value = undefined;
  isAsking.value = true;
  try {
    await sources.createBackup();
    askedAt.value = Date.now();
  } catch (askError) {
    if (!(askError instanceof PanelLoadError)) console.error(askError);
    const reason = askError instanceof PanelLoadError ? askError.message : "Something went wrong.";
    askFailure.value = `Couldn't start the backup. ${reason}`;
  } finally {
    isAsking.value = false;
    void readShownAgain(queryClient);
  }
}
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
      v-if="folderProblemText"
      severity="warning"
      :message="folderProblemText.message"
      :detail="folderProblemText.detail"
    />
    <PageBanner v-if="folder.isStuck" severity="warning" :message="StuckText" />
    <PageBanner
      v-if="folder.isOnDataDisk"
      severity="warning"
      :message="SameDiskWarning.message"
      :detail="SameDiskWarning.detail"
    />
  </BannerRegion>
  <BackupFolderSetup :backups="backups" :screen-id="screenId" />
  <dl v-if="isFolderUsable" class="flex flex-wrap gap-x-8 gap-y-3">
    <div class="min-w-0">
      <dt class="text-secondary font-medium text-text-secondary">Backup folder</dt>
      <dd class="wrap-anywhere text-text">
        <template v-if="folder.fileSystem">{{ fileSystemText(folder.fileSystem) }}</template>
        <NoValue v-else />
      </dd>
    </div>
    <div class="min-w-0">
      <dt class="text-secondary font-medium text-text-secondary">Free</dt>
      <dd class="text-text">
        <template v-if="folder.freeSize !== undefined">{{
          formatValue(folder.freeSize, "bytes")
        }}</template>
        <NoValue v-else />
      </dd>
    </div>
    <div class="min-w-0">
      <dt class="text-secondary font-medium text-text-secondary">Last backup</dt>
      <dd class="text-text">
        <template v-if="backups.lastBackupAt !== undefined">{{
          formatMoment(backups.lastBackupAt)
        }}</template>
        <NoValue v-else />
      </dd>
    </div>
  </dl>
  <MetricHistorySwitch
    :metric-history-size="backups.metricHistorySize"
    :has-folder="folder.state !== 'notSetUp'"
    :screen-id="screenId"
  />
  <div class="flex flex-wrap items-center gap-3">
    <ActionButton variant="primary" :disabled-reason="blockedReason" @click="backUp"
      >Back up now</ActionButton
    >
    <!-- Always there, so that a screen reader says what becomes of a backup. -->
    <p
      role="status"
      class="min-w-0 wrap-anywhere empty:sr-only"
      :class="askFailure ? 'text-warning' : 'text-text-2'"
    >
      <template v-if="askFailure">{{ askFailure }}</template>
      <template v-else-if="isBackingUp">Backing up…</template>
      <template v-else-if="isDone">The backup is done.</template>
    </p>
  </div>
  <p v-if="emptyText" class="text-text-secondary">{{ emptyText }}</p>
  <template v-else>
    <p v-if="backups.isListOld" class="text-secondary text-text-secondary">
      The list of the backups is still being read. Until then, this is the one from before.
    </p>
    <BackupList :backups="backups" />
  </template>
</template>
