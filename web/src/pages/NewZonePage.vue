<script setup lang="ts">
import { onBeforeUnmount, ref, useTemplateRef } from "vue";
import { useRouter } from "vue-router";

import { provideObjectEdit } from "../components/object/objectEdit";
import ObjectHeader from "../components/object/ObjectHeader.vue";
import ObjectPage from "../components/object/ObjectPage.vue";
import StoredFormPanel from "../components/panels/StoredFormPanel.vue";
import ZoneChipPanel from "../components/panels/ZoneChipPanel.vue";
import PanelCard from "../components/screen/PanelCard.vue";
import { useDocumentTitle } from "../components/shell/documentTitle";
import { useRoleReason } from "../session/permissions";
import { NewZoneForm } from "../zones/newZone";
import { NewZoneAction, zoneLink, ZonesPath } from "../zones/zone";
import { useZoneWrites } from "../zones/zoneWrites";

/**
 * New zone: the page of a zone that doesn't exist yet (style guide §5, the
 * create pattern), with the Save bar from the start and the chip as it will
 * look. Save makes the zone, and its page takes this one's place in the
 * browser's history. An answer after the page was left moves nobody, and one
 * that comes while the question before leaving is open leaves as asked:
 * nothing is lost then. Discard goes back to Zones. For a user whose role
 * doesn't allow it, the page says so in place of the form.
 */
const router = useRouter();
const writes = useZoneWrites();
useDocumentTitle(() => "New zone");

const roleReason = useRoleReason(NewZoneAction.permission);
const edit = provideObjectEdit();
/** Once the zone is made, nothing here is unsaved any more. */
const isCreated = ref(false);
let isPageLeft = false;
onBeforeUnmount(() => {
  isPageLeft = true;
});

const page = useTemplateRef("page");

const StartingValues = { name: "", exposed: false };

async function create(changes: Record<string, unknown>) {
  const { name, exposed } = changes;
  const zoneId = await writes.create({
    name: typeof name === "string" ? name : "",
    exposed: exposed === true,
  });
  if (isPageLeft) return;
  // The question before leaving goes, as nothing is unsaved, and the page is left as asked.
  const isLeaving = page.value?.isAskingToLeave() === true;
  isCreated.value = true;
  if (isLeaving) return;
  await router.replace(zoneLink(zoneId) ?? ZonesPath);
}

async function discard() {
  edit.value?.discard();
  await router.push(ZonesPath);
}

const Breadcrumbs = [
  { label: "Settings", to: "/settings" },
  { label: "Zones", to: ZonesPath },
  { label: "New zone" },
];
</script>

<template>
  <ObjectPage
    ref="page"
    title="New zone"
    :breadcrumbs="Breadcrumbs"
    :is-creating="roleReason === undefined"
    :dirty="!isCreated && (edit?.isDirty() ?? false)"
    :save-blocked-reason="edit ? edit.saveBlockedReason() : 'Loading…'"
    :save-failure="edit?.saveFailure()"
    @save="edit?.save()"
    @discard="discard"
  >
    <template #header>
      <ObjectHeader title="New zone" icon="tag" />
    </template>
    <p v-if="roleReason !== undefined">{{ roleReason }}</p>
    <div v-else class="flex flex-col gap-4">
      <PanelCard :title="NewZoneForm.title" status="ready" framed :data-panel="NewZoneForm.id">
        <StoredFormPanel :panel="NewZoneForm" :data="StartingValues" :store="create" />
      </PanelCard>
      <PanelCard title="Chip" status="ready" framed data-panel="chip">
        <ZoneChipPanel />
      </PanelCard>
    </div>
  </ObjectPage>
</template>
