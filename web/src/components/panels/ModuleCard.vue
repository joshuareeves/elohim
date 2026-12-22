<script setup lang="ts">
import { computed, useId, useTemplateRef } from "vue";

import type { ModuleCardModel } from "../../hosts/moduleDrafts";
import { shownModuleState } from "../../hosts/moduleSettings";
import { moduleStateReasonText } from "../../hosts/moduleTexts";
import type { FormFieldModel } from "../../screens/formModel";
import ActionButton from "../shared/ActionButton.vue";
import { useFocusHandover } from "../shared/focusHandover";
import { StateTextClass, StateTintClass } from "../shared/healthState";
import IconGlyph from "../shared/IconGlyph.vue";
import ModuleChip from "../shared/ModuleChip.vue";
import ToggleSwitch from "../shared/ToggleSwitch.vue";
import FormFields from "./FormFields.vue";

/**
 * One module of a host on Host → Modules (docs/specs/m1/settings-screens.md,
 * AC 8): its title, version and ID, its state in words with the reason, whether
 * it can run on the host and why, the switch that enables it, Retry while it's
 * failed, and the form of its settings. It shows what `HostModulesPanel` has of
 * it, and asks it for every change: the switch and Retry act at once, the form
 * waits for the page's Save bar. All its text but Elohim's own is the module's,
 * isolated so that it can't reorder what's around it.
 */
const properties = defineProps<{
  card: ModuleCardModel;
  isHostUp: boolean;
  /** Why its fields can't be changed at all, by the user's role. */
  fieldsDisabledReason?: string;
  /** Why its fields wait, while another card has unsaved changes. */
  fieldsWaitReason?: string;
  /** The switch's position: what's stored, or what the hub was asked for. */
  isSwitchOn: boolean;
  switchDisabledReason?: string;
  switchFailure?: string;
  retryDisabledReason?: string;
  retryFailure?: string;
}>();

const emit = defineEmits<{
  update: [field: FormFieldModel, value: string | boolean];
  switch: [isOn: boolean];
  retry: [];
}>();

const entry = computed(() => properties.card.entry);
const state = computed(() => shownModuleState(entry.value, properties.isHostUp));
const reason = computed(() =>
  entry.value.stateReason === undefined
    ? undefined
    : moduleStateReasonText(entry.value.stateReason),
);
const showsRetry = computed(() => entry.value.state === "failed");

/** Whether it can run on the host, and the module's own words why, if it gave any. */
const availability = computed(() => {
  if (entry.value.configSchema === undefined)
    return { text: "The host's agent doesn't report this module now." };
  const text = entry.value.available ? "Can run on this host" : "Can't run on this host";
  const { availabilityReason } = entry.value;
  return availabilityReason
    ? { text, reason: availabilityReason }
    : { text: `${text}.`, reason: undefined };
});

/** Why the card stays though the hub has nothing of it now. */
const keptNote = computed(() => {
  if (properties.card.isUnlisted) return "The hub doesn't list this module now.";
  return properties.card.isSchemaGone
    ? "The hub doesn't list this module's settings now."
    : undefined;
});

const waitId = useId();
const fieldList = useTemplateRef("fieldList");
const heading = useTemplateRef("heading");
const retryArea = useTemplateRef("retryArea");

defineExpose({
  /** Moves the focus to the first field with an error, once that shows. */
  focusFirstError: () => fieldList.value?.focusFirstError(),
});

// Retry goes once the module isn't failed any more, also while it has the focus.
useFocusHandover(
  () => showsRetry.value,
  () => retryArea.value?.contains(document.activeElement) === true,
  () => heading.value?.focus(),
);
</script>

<template>
  <section
    class="flex flex-col gap-3 rounded-card border p-4 contain-paint wrap-anywhere"
    :class="StateTintClass[state.health]"
    :data-module="entry.id"
  >
    <div class="flex flex-wrap items-start justify-between gap-3">
      <div class="flex min-w-0 flex-col gap-1">
        <h2
          ref="heading"
          tabindex="-1"
          class="flex flex-wrap items-center gap-x-2 gap-y-1 text-heading font-semibold text-text"
        >
          <bdi>{{ entry.title }}</bdi>
          <ModuleChip :module-id="entry.id" class="font-normal" />
        </h2>
        <p v-if="entry.version" class="text-secondary text-text-secondary">
          Version <bdi>{{ entry.version }}</bdi>
        </p>
      </div>
      <ToggleSwitch
        :is-on="isSwitchOn"
        label="Enabled"
        :disabled-reason="switchDisabledReason"
        :failure="switchFailure"
        @switch="emit('switch', $event)"
      />
    </div>
    <div class="flex flex-col gap-1">
      <p class="flex items-center gap-2" data-module-state>
        <span
          v-if="
            state.health === 'healthy' || state.health === 'informational' || state.health === 'off'
          "
          aria-hidden="true"
          class="size-2 shrink-0 rounded-full"
          :class="state.health === 'healthy' ? 'bg-healthy' : 'bg-text-secondary'"
        />
        <span
          class="font-medium"
          :class="state.health === 'healthy' ? 'text-text-2' : StateTextClass[state.health]"
          >{{ state.word }}</span
        >
      </p>
      <p v-if="reason" class="text-text-2">{{ reason }}</p>
      <details v-if="entry.declarationProblem" class="text-text-2">
        <summary class="cursor-pointer text-secondary text-text-secondary">
          What's wrong with its panels, for the module's author
        </summary>
        <pre
          class="mt-1 font-mono text-secondary whitespace-pre-wrap"
        ><bdi>{{ entry.declarationProblem }}</bdi></pre>
      </details>
    </div>
    <div v-if="showsRetry" ref="retryArea" class="flex flex-wrap items-center gap-3">
      <ActionButton :disabled-reason="retryDisabledReason" @click="emit('retry')"
        >Retry</ActionButton
      >
      <p
        role="status"
        class="flex min-w-0 items-start gap-1.5 text-body text-warning empty:sr-only"
      >
        <template v-if="retryFailure">
          <IconGlyph name="alert" class="mt-0.5" />
          <span class="min-w-0">{{ retryFailure }}</span>
        </template>
      </p>
    </div>
    <p class="text-text-2" data-module-availability>
      {{ availability.text
      }}<template v-if="availability.reason"
        >: <bdi>{{ availability.reason }}</bdi></template
      >
    </p>
    <p v-if="keptNote" class="flex items-start gap-1.5 text-text-2">
      <IconGlyph name="alert" class="mt-0.5 text-warning" />
      <span>{{ keptNote }} What you typed stays until it's saved or discarded.</span>
    </p>
    <fieldset
      v-if="card.form?.kind === 'fields'"
      class="flex max-w-lg flex-col gap-3 disabled:opacity-60"
      :disabled="fieldsWaitReason !== undefined"
      :aria-describedby="fieldsWaitReason === undefined ? undefined : waitId"
    >
      <legend class="sr-only">Settings of the module {{ entry.id }}</legend>
      <p v-if="fieldsWaitReason" :id="waitId" class="text-secondary text-text-secondary">
        {{ fieldsWaitReason }}
      </p>
      <FormFields
        ref="fieldList"
        :fields="card.fields"
        :values="card.shownValues"
        :errors="card.shownErrors"
        :disabled-reason="fieldsDisabledReason"
        @update="(field, value) => emit('update', field, value)"
      />
    </fieldset>
    <p v-else-if="card.form?.kind === 'unrenderable'" class="text-text-2" data-module-form-missing>
      Elohim can't show these settings as a form.
    </p>
  </section>
</template>
