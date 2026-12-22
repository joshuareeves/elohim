<script setup lang="ts">
import { useQuery } from "@tanstack/vue-query";
import { computed, nextTick, onBeforeUnmount, ref } from "vue";
import { useRouter } from "vue-router";

import { provideObjectEdit } from "../components/object/objectEdit";
import ObjectHeader from "../components/object/ObjectHeader.vue";
import ObjectPage from "../components/object/ObjectPage.vue";
import StoredFormPanel from "../components/panels/StoredFormPanel.vue";
import PanelCard, { type PanelStatus } from "../components/screen/PanelCard.vue";
import { asIdentityColor, IdentityColors } from "../components/shared/identity";
import { useDocumentTitle } from "../components/shell/documentTitle";
import { AddHostAction, AddHostForm, DefaultAgentPort, DefaultPlatform } from "../hosts/addHost";
import { asPlatform, keepBundle } from "../hosts/enrollment";
import {
  type MachineRegistration,
  PanelLoadError,
  useScreenDataSources,
} from "../screens/dataSources";
import { type OperationAnswer, operationKey } from "../screens/operationQueries";
import { resolvePointer } from "../screens/pointer";
import { useRoleReason } from "../session/permissions";

/**
 * Add host: the page of a host that doesn't exist yet (style guide §5, the
 * create pattern), with the Save bar from the start. Save registers the host,
 * and its page takes this one's place in the browser's history, with the
 * bundle of its first token in the enrollment banner, which has the focus,
 * also when the user asked to leave while the hub was at it. Discard goes back
 * to Hosts. The chip color starts as the one that the hub
 * would pick, and is sent only if it was changed, so that two hosts added at
 * once don't get the same. For a user whose role doesn't allow it, the page
 * says so in place of the form.
 */
const sources = useScreenDataSources();
const router = useRouter();
useDocumentTitle(() => "Add host");

const ListRequest = { operation: "listMachines", parameters: {} };
const list = useQuery({
  queryKey: operationKey("addHost", ListRequest),
  queryFn: async ({ signal }): Promise<OperationAnswer> => ({
    data: await sources.fetchOperation(ListRequest, signal),
  }),
});

const startingValues = computed(() => ({
  displayName: "",
  address: "",
  port: DefaultAgentPort,
  platform: DefaultPlatform,
  chipColor:
    asIdentityColor(resolvePointer(list.data.value?.data, "/nextChipColor")) ?? IdentityColors[0],
}));

const listStatus = computed<PanelStatus>(() => {
  if (list.data.value !== undefined) return "ready";
  return list.isError.value ? "error" : "loading";
});
const listFailure = computed(() =>
  list.error.value instanceof PanelLoadError
    ? list.error.value.message
    : "Something went wrong loading it.",
);

const roleReason = useRoleReason(AddHostAction.permission);
const edit = provideObjectEdit();
/** Once the host is registered, nothing here is unsaved any more, and the page goes to the host's. */
const isRegistered = ref(false);
// A registration that's answered after the page was left keeps no bundle and
// moves nobody: the host's page says the bundle was shown once.
let isPageLeft = false;
onBeforeUnmount(() => {
  isPageLeft = true;
});

// Without the form, Save says why: still loading, or the hosts couldn't be read.
const saveBlockedReason = computed(() => {
  if (edit.value !== undefined) return edit.value.saveBlockedReason();
  return listStatus.value === "error" ? `The form couldn't load. ${listFailure.value}` : "Loading…";
});

async function register(changes: Record<string, unknown>) {
  const { displayName, address, port, platform, chipColor, zoneId } = changes;
  const registration: MachineRegistration = {
    displayName: typeof displayName === "string" ? displayName : "",
    address: typeof address === "string" ? address : "",
    port: typeof port === "number" ? port : DefaultAgentPort,
    platform: asPlatform(platform) ?? DefaultPlatform,
  };
  const color = asIdentityColor(chipColor);
  if (color !== undefined) registration.chipColor = color;
  if (typeof zoneId === "string") registration.zoneId = zoneId;

  const issued = await sources.registerMachine(registration);
  if (isPageLeft) return;
  keepBundle(issued, registration.port, registration.platform, false);
  isRegistered.value = true;
  await nextTick();
  await router.replace(`/hosts/${issued.machineId}`);
}

async function discard() {
  edit.value?.discard();
  await nextTick();
  await router.push("/hosts");
}

const Breadcrumbs = [{ label: "Hosts", to: "/hosts" }, { label: "Add host" }];
</script>

<template>
  <ObjectPage
    title="Add host"
    :breadcrumbs="Breadcrumbs"
    :is-creating="roleReason === undefined"
    :is-replacing-itself="isRegistered"
    :dirty="!isRegistered && (edit?.isDirty() ?? false)"
    :save-blocked-reason="saveBlockedReason"
    :save-failure="edit?.saveFailure()"
    @save="edit?.save()"
    @discard="discard"
  >
    <template #header>
      <ObjectHeader title="Add host" icon="host" />
    </template>
    <p v-if="roleReason !== undefined">{{ roleReason }}</p>
    <PanelCard
      v-else
      :title="AddHostForm.title"
      :status="listStatus"
      :error-reason="listFailure"
      framed
      :data-panel="AddHostForm.id"
      @retry="list.refetch()"
    >
      <StoredFormPanel :panel="AddHostForm" :data="startingValues" :store="register" />
    </PanelCard>
  </ObjectPage>
</template>
