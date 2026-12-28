<script setup lang="ts">
import { useQueryClient } from "@tanstack/vue-query";
import { computed, ref, watch } from "vue";

import type { ReplacedData } from "../../backups/backups";
import {
  LastWorkingWarning,
  replacedDataRefusal,
  replacedDataTitle,
} from "../../backups/backupTexts";
import { NotFoundError, PanelLoadError, useScreenDataSources } from "../../screens/dataSources";
import { readShownAgain } from "../../screens/operationSaves";
import { formatValue } from "../../screens/values";
import { useRoleReason } from "../../session/permissions";
import ActionButton from "../shared/ActionButton.vue";
import ConfirmDialog from "../shared/ConfirmDialog.vue";

/**
 * The data that the last restore replaced: its size, why it can't be restored here if so,
 * and Delete, which asks first. `runningReason` says that a backup or restore keeps it from
 * being deleted now.
 */
const properties = defineProps<{ replacedData: ReplacedData; runningReason?: string }>();

const sources = useScreenDataSources();
const queryClient = useQueryClient();

const title = computed(() => replacedDataTitle(properties.replacedData));
const refusal = computed(() => replacedDataRefusal(properties.replacedData));

const isConfirming = ref(false);
const isDeleting = ref(false);
const failure = ref<string>();

const roleReason = useRoleReason("manageHub");
const blockedReason = computed(
  () =>
    roleReason.value ?? properties.runningReason ?? (isDeleting.value ? "Deleting it…" : undefined),
);
watch(blockedReason, (reason) => {
  if (reason !== undefined) isConfirming.value = false;
});

const question = computed(() => {
  const warning = properties.replacedData.isLastWorking ? `${LastWorkingWarning} ` : "";
  return `${warning}The hub can't go back to it then. This can't be undone.`;
});

function ask() {
  failure.value = undefined;
  isConfirming.value = true;
}

async function deleteData() {
  isConfirming.value = false;
  isDeleting.value = true;
  try {
    await sources.deleteReplacedData();
  } catch (deleteError) {
    if (!(deleteError instanceof PanelLoadError)) console.error(deleteError);
    // If there is none any more, somebody else has deleted it.
    if (!(deleteError instanceof NotFoundError)) {
      const reason =
        deleteError instanceof PanelLoadError ? deleteError.message : "Something went wrong.";
      failure.value = `Couldn't delete it. ${reason}`;
    }
  }
  await readShownAgain(queryClient);
  isDeleting.value = false;
}
</script>

<template>
  <div
    class="flex flex-wrap items-center justify-between gap-3 border-t border-divider pt-4"
    data-replaced-data
  >
    <div class="flex min-w-0 max-w-2xl flex-col gap-1 wrap-anywhere">
      <h3 class="text-text">{{ title }}</h3>
      <p class="text-secondary text-text-secondary">
        Kept on the hub's disk, {{ formatValue(replacedData.size, "bytes") }}. The next restore
        replaces it.
      </p>
      <p v-if="refusal" class="text-secondary text-warning">{{ refusal }}</p>
      <p v-if="replacedData.isLastWorking" class="text-secondary text-warning">
        {{ LastWorkingWarning }}
      </p>
      <!-- Always there, so that a screen reader says a failure when it comes. -->
      <p role="status" class="text-warning empty:sr-only">
        <template v-if="failure">{{ failure }}</template>
      </p>
    </div>
    <ActionButton variant="destructive" :disabled-reason="blockedReason" @click="ask"
      >Delete</ActionButton
    >
    <ConfirmDialog
      :open="isConfirming"
      title="Delete the data from before the restore?"
      :description="question"
      confirm-label="Delete"
      destructive
      @confirm="deleteData"
      @cancel="isConfirming = false"
    />
  </div>
</template>
