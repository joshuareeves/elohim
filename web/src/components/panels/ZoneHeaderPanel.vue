<script setup lang="ts">
import { computed, ref, watch } from "vue";
import { useRouter } from "vue-router";

import { NotFoundError, PanelLoadError } from "../../screens/dataSources";
import { useRoleReason } from "../../session/permissions";
import { hostCount, readZone, ZonesPath } from "../../zones/zone";
import { useZoneWrites } from "../../zones/zoneWrites";
import { useObjectEdit } from "../object/objectEdit";
import ObjectHeader from "../object/ObjectHeader.vue";
import { registerPageHold } from "../object/pageHold";
import ActionButton from "../shared/ActionButton.vue";
import ConfirmDialog from "../shared/ConfirmDialog.vue";

/**
 * The header of a zone's page (internal): its name, how many hosts are in it,
 * which links to Hosts filtered to it, and Delete zone, which always asks
 * first, with that number as the hub has it while the dialog is open. Deleting
 * is one request however often it's asked for, isn't offered while the zone's
 * changes are saved, and holds Save while it's under way. Once the zone is
 * deleted, or was already, Zones takes the page's place, also with unsaved
 * changes, which are moot, and also once a read found the zone gone and the
 * page says so in place of this header. Leaving meanwhile doesn't ask about
 * those changes either, and the answer then moves nobody. Another failure
 * says why, beside the button, and the zone is read again. `data` is the API's
 * zone.
 */
const properties = defineProps<{ data: unknown }>();

const router = useRouter();
const writes = useZoneWrites();
const edit = useObjectEdit();

const zone = computed(() => readZone(properties.data));
const name = computed(() => zone.value?.name ?? "This zone");
const hostsLink = computed(() =>
  zone.value?.link === undefined ? undefined : `/hosts?zone=${zone.value.id}`,
);

const isConfirming = ref(false);
/** Whether the hub was asked to delete the zone; it stays so once it's done. */
const isDeleting = ref(false);
const failure = ref<string>();

const DeletingReason = "Deleting the zone…";

registerPageHold({
  leaveQuestion: () => (isDeleting.value ? false : undefined),
  saveBlockedReason: () => (isDeleting.value ? DeletingReason : undefined),
});

const roleReason = useRoleReason("manageHub");
watch(roleReason, (reason) => {
  if (reason !== undefined) isConfirming.value = false;
});
const deleteBlockedReason = computed(() => {
  if (roleReason.value !== undefined) return roleReason.value;
  if (isDeleting.value) return DeletingReason;
  if (edit?.value?.isSaving() === true) return "Wait until the changes are saved.";
  return undefined;
});

const question = computed(() => {
  const count = zone.value?.machineCount ?? 0;
  if (count === 0) return "No host is in it. This can't be undone.";
  const verb = count === 1 ? "is" : "are";
  return `${hostCount(count)} ${verb} in it, and will be in no zone. This can't be undone.`;
});

function ask() {
  if (deleteBlockedReason.value !== undefined) return;
  failure.value = undefined;
  isConfirming.value = true;
}

async function deleteZone() {
  isConfirming.value = false;
  const id = zone.value?.id;
  if (id === undefined || deleteBlockedReason.value !== undefined) return;
  isDeleting.value = true;
  // Only going to another path leaves the page; a hash or a query stays on it.
  // This header also goes when the page shows that the zone is gone in its
  // place, and the answer still goes to Zones then.
  const pagePath = router.currentRoute.value.path;
  let isGone = true;
  try {
    await writes.delete(id);
  } catch (deleteError) {
    if (!(deleteError instanceof NotFoundError)) {
      isGone = false;
      if (!(deleteError instanceof PanelLoadError)) console.error(deleteError);
      failure.value =
        deleteError instanceof PanelLoadError
          ? `Couldn't delete the zone. ${deleteError.message}`
          : "Something went wrong deleting the zone.";
      isDeleting.value = false;
    }
  }
  if (isGone && router.currentRoute.value.path === pagePath) await router.replace(ZonesPath);
  writes.follow();
}
</script>

<template>
  <ObjectHeader :title="name" icon="tag" icon-label="Zone">
    <template #facts>
      <p v-if="zone">
        <RouterLink
          v-if="hostsLink && zone.machineCount > 0"
          :to="hostsLink"
          class="text-link hover:text-link-hover hover:underline"
          >{{ hostCount(zone.machineCount) }}</RouterLink
        >
        <template v-else>No hosts</template>
      </p>
    </template>
    <template #actions>
      <!-- Always there, so that a screen reader says a failure when it comes. Empty, it's out of
           the layout. -->
      <p role="status" class="max-w-dialog text-right wrap-anywhere text-warning empty:sr-only">
        <template v-if="failure">{{ failure }}</template>
      </p>
      <ActionButton variant="destructive" :disabled-reason="deleteBlockedReason" @click="ask"
        >Delete zone</ActionButton
      >
    </template>
  </ObjectHeader>
  <ConfirmDialog
    :open="isConfirming"
    :title="`Delete ${name}?`"
    :description="question"
    confirm-label="Delete zone"
    destructive
    @confirm="deleteZone"
    @cancel="isConfirming = false"
  />
</template>
