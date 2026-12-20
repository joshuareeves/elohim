<script setup lang="ts">
import { computed, ref } from "vue";
import { useRoute } from "vue-router";

import ObjectHeader from "../components/object/ObjectHeader.vue";
import ObjectPage from "../components/object/ObjectPage.vue";
import ActionButton from "../components/shared/ActionButton.vue";
import ConfirmDialog from "../components/shared/ConfirmDialog.vue";
import { isProblem } from "../components/shared/healthState";
import BannerRegion from "../components/shared/BannerRegion.vue";
import PageBanner from "../components/shared/PageBanner.vue";
import StateLabel from "../components/shared/StateLabel.vue";
import TextField from "../components/shared/TextField.vue";
import PageFrame from "../components/shell/PageFrame.vue";
import { exampleRows } from "../fixtures/exampleRows";

/** Exercises the object page pattern with a made-up object (end-to-end tests and axe run against it). */
const route = useRoute();

const example = computed(() => {
  for (const row of exampleRows) if (row.id === route.params.id) return row;

  return undefined;
});

const savedName = ref(example.value?.name ?? "");
const savedRetention = ref("30");
const name = ref(savedName.value);
const retention = ref(savedRetention.value);
const bannerVisible = ref(true);
const confirmingRestart = ref(false);

const nameError = computed(() => (name.value.trim() === "" ? "Enter a name." : undefined));
const retentionError = computed(() => {
  const days = Number(retention.value);
  return Number.isInteger(days) && days >= 1 && days <= 365
    ? undefined
    : "Enter a whole number of days from 1 to 365.";
});
const dirty = computed(
  () => name.value !== savedName.value || retention.value !== savedRetention.value,
);
const saveBlockedReason = computed(() =>
  nameError.value || retentionError.value ? "Fix the highlighted fields first." : undefined,
);

function save() {
  savedName.value = name.value;
  savedRetention.value = retention.value;
}

function discard() {
  name.value = savedName.value;
  retention.value = savedRetention.value;
}
</script>

<template>
  <ObjectPage
    v-if="example"
    :title="savedName"
    :breadcrumbs="[
      { label: 'Fixtures' },
      { label: 'List', to: '/fixtures/list' },
      { label: savedName },
    ]"
    :dirty="dirty"
    :save-blocked-reason="saveBlockedReason"
    @save="save"
    @discard="discard"
  >
    <template #banners>
      <BannerRegion :is-assertive="example.state === 'down'">
        <PageBanner
          v-if="bannerVisible && example.reason && isProblem(example.state)"
          :severity="example.state"
          :message="example.reason"
          action-label="Retry now"
          @action="bannerVisible = false"
        />
      </BannerRegion>
    </template>
    <template #header>
      <ObjectHeader :title="savedName" icon="host">
        <template #state><StateLabel :state="example.state" /></template>
        <template #facts> {{ example.values.kind }} · Uptime {{ example.values.uptime }} </template>
        <template #actions>
          <ActionButton @click="confirmingRestart = true">Restart</ActionButton>
          <ActionButton
            variant="destructive"
            disabled-reason="Deleting is not available in this fixture."
          >
            Delete
          </ActionButton>
        </template>
      </ObjectHeader>
    </template>
    <section class="flex max-w-lg flex-col gap-4 rounded-card border border-border bg-card p-4">
      <h2 class="text-heading font-semibold text-text">Settings</h2>
      <p>
        ID <code class="font-mono">{{ example.id }}</code>
      </p>
      <TextField v-model="name" label="Name" :error="nameError" />
      <TextField
        v-model="retention"
        label="Retention (days)"
        hint="How long to keep metrics."
        :error="retentionError"
      />
    </section>
    <ConfirmDialog
      :open="confirmingRestart"
      title="Restart example?"
      description="The example restarts and is briefly unavailable."
      confirm-label="Restart"
      @confirm="confirmingRestart = false"
      @cancel="confirmingRestart = false"
    />
  </ObjectPage>
  <PageFrame v-else title="Example not found">
    <p>There is no example with this ID.</p>
  </PageFrame>
</template>
