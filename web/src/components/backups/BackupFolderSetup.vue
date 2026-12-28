<script setup lang="ts">
import { useQuery } from "@tanstack/vue-query";
import { computed } from "vue";

import type { Backups } from "../../backups/backups";
import { ComposeLine, folderCommand, guideUrl } from "../../backups/backupTexts";
import { useScreenDataSources } from "../../screens/dataSources";
import { type OperationAnswer, operationKey } from "../../screens/operationQueries";
import { resolvePointer } from "../../screens/pointer";
import { asText } from "../../screens/values";
import CodeBlock from "../shared/CodeBlock.vue";

/**
 * How to give the hub a folder for its backups: the line for compose.yaml while none is set
 * up, and the command that makes the folder while it's missing. Nothing in any other state.
 */
const properties = defineProps<{ backups: Backups; screenId: string }>();

const state = computed(() => properties.backups.folder.state);

const VersionRequest = { operation: "getVersion", parameters: {} };
const sources = useScreenDataSources();
const versionQuery = useQuery({
  queryKey: operationKey(properties.screenId, VersionRequest),
  queryFn: async ({ signal }): Promise<OperationAnswer> => ({
    data: await sources.fetchOperation(VersionRequest, signal),
  }),
  enabled: () =>
    properties.backups.isHubInContainer &&
    (state.value === "notSetUp" || state.value === "missing"),
});
/** "Backing up the hub", as it is in the hub's own version. */
const guideAddress = computed(() =>
  guideUrl(asText(resolvePointer(versionQuery.data.value?.data, "/version"))),
);
</script>

<template>
  <div v-if="state === 'notSetUp' && backups.isHubInContainer" class="flex flex-col gap-3">
    <p class="max-w-2xl text-text-2">
      The hub has no backup folder yet. Add this line to the volumes of the hub's service in
      <strong class="font-semibold text-text">compose.yaml</strong>, then run docker compose up -d:
    </p>
    <CodeBlock :text="ComposeLine" label="line for compose.yaml" />
    <p class="max-w-2xl text-secondary text-text-secondary">
      Backups go into the folder /mnt/elohim/backups on the hub's machine. That can be a network
      share, another disk or an ordinary folder.
      <a
        :href="guideAddress"
        target="_blank"
        rel="noopener noreferrer"
        class="text-link underline hover:text-link-hover"
        >Backing up the hub</a
      >
      says how to set it up.
    </p>
  </div>
  <p v-else-if="state === 'notSetUp'" class="max-w-2xl text-text-2">
    The hub has no backup folder yet. Name one with --backup-dir or ELOHIM_BACKUP_DIR, and start the
    hub again.
  </p>
  <div v-else-if="state === 'missing' && backups.isHubInContainer" class="flex flex-col gap-3">
    <p class="max-w-2xl text-text-2">
      For an ordinary folder on the hub's machine, run this there as root:
    </p>
    <CodeBlock :text="folderCommand(backups.hubUserId)" label="command for the folder" />
    <p class="max-w-2xl text-secondary text-text-secondary">
      For another disk or a network share, don't run it: mount the disk or the share at
      /mnt/elohim/backups instead.
      <a
        :href="guideAddress"
        target="_blank"
        rel="noopener noreferrer"
        class="text-link underline hover:text-link-hover"
        >Backing up the hub</a
      >
      says how.
    </p>
  </div>
</template>
