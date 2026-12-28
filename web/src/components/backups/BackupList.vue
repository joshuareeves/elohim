<script setup lang="ts">
import { computed, ref } from "vue";

import type { Backups } from "../../backups/backups";
import { backupProblemText, historyText } from "../../backups/backupTexts";
import { formatMoment, formatValue } from "../../screens/values";
import TextButton from "../shared/TextButton.vue";

/**
 * The backups in the folder, the newest first, with why one can't be restored here under
 * it, and the files that the hub can't read. Of a long list only the newest show at first.
 */
const properties = defineProps<{ backups: Backups }>();

const FirstCount = 10;
const MostListed = 1000;

const showsAll = ref(false);
const shownCount = computed(() => (showsAll.value ? undefined : FirstCount));
const shownBackups = computed(() => properties.backups.backups.slice(0, shownCount.value));
const shownFiles = computed(() => properties.backups.unreadableFiles.slice(0, shownCount.value));
const isLong = computed(() => {
  const { backups, unreadableFiles } = properties.backups;
  return backups.length > FirstCount || unreadableFiles.length > FirstCount;
});
</script>

<template>
  <div class="flex flex-col gap-3 empty:hidden">
    <!-- Focusable, so that the keys can scroll it too. -->
    <div
      v-if="backups.backups.length > 0"
      role="region"
      aria-label="Backups"
      tabindex="0"
      class="@container overflow-x-auto"
    >
      <table class="w-full border-collapse text-left text-body">
        <thead class="bg-inset text-secondary font-medium text-text-secondary">
          <tr>
            <th scope="col" class="px-3 py-2 font-medium">Backup</th>
            <th scope="col" class="px-3 py-2 font-medium">Version</th>
            <th scope="col" class="px-3 py-2 font-medium">Size</th>
            <th scope="col" class="px-3 py-2 font-medium">Metric history</th>
          </tr>
        </thead>
        <tbody
          v-for="backup in shownBackups"
          :key="backup.name"
          class="border-t border-divider text-text-2"
        >
          <tr>
            <th scope="row" class="px-3 py-3 text-left font-medium whitespace-nowrap text-text">
              {{ formatMoment(backup.createdAt) }}
            </th>
            <td class="px-3 py-3">
              <p class="max-w-cell wrap-anywhere">{{ backup.hubVersion }}</p>
            </td>
            <td class="px-3 py-3 whitespace-nowrap">{{ formatValue(backup.size, "bytes") }}</td>
            <td class="px-3 py-3 whitespace-nowrap">{{ historyText(backup) }}</td>
          </tr>
          <tr v-if="backup.problem !== undefined">
            <td colspan="4" class="px-3 pb-3">
              <!-- Stays in view while the table scrolls sideways, and wraps where that ends. -->
              <p
                class="sticky left-3 w-fit max-w-[calc(100cqw-24px)] text-secondary wrap-anywhere text-warning"
              >
                {{ backupProblemText(backup) }}
              </p>
            </td>
          </tr>
        </tbody>
      </table>
    </div>
    <div v-if="shownFiles.length > 0" class="flex flex-col gap-1 text-secondary">
      <p class="text-warning">The hub can't read these files in the backup folder:</p>
      <ul class="flex flex-col gap-1 text-text-2">
        <li v-for="file in shownFiles" :key="file.name" class="wrap-anywhere">
          {{ file.name }}: {{ file.reason }}
        </li>
      </ul>
    </div>
    <div v-if="isLong">
      <TextButton @click="showsAll = !showsAll">{{
        showsAll ? "Show only the newest" : "Show all"
      }}</TextButton>
    </div>
    <p v-if="backups.hasMoreBackups" class="text-secondary text-text-secondary">
      The list ends at the newest {{ MostListed }} files. Older backups can be restored by their
      names, with the command elohim-hub restore.
    </p>
  </div>
</template>
