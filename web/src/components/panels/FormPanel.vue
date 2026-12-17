<script setup lang="ts">
import { computed, nextTick, reactive, ref, useTemplateRef } from "vue";

import type { Panel } from "../../api/screen.gen";
import { PanelLoadError } from "../../screens/dataSources";
import {
  fieldError,
  formFields,
  formPayload,
  initialValues,
  type FormFieldModel,
} from "../../screens/formModel";
import { optionsOf } from "../../screens/panelOptions";
import { resolvePointer } from "../../screens/pointer";
import ActionButton from "../shared/ActionButton.vue";
import CodeBlock from "../shared/CodeBlock.vue";
import IconGlyph from "../shared/IconGlyph.vue";
import SelectField from "../shared/SelectField.vue";
import TextField from "../shared/TextField.vue";

/**
 * The form panel, a one-shot input form in M1: fields rendered from the
 * declared JSON Schema (text, numbers, a choice from a list, a checkbox),
 * validated inline as the user types and again on submit, with the message
 * under the field in Down red (style guide §2). Submitting a valid form
 * calls `run` with its values (a capability binding) and shows the result;
 * without `run` the submit button is disabled with the reason. Settings
 * forms, with the Save/Discard bar, come with m1/host-screens.
 */
const properties = defineProps<{
  panel: Panel & { type: "form" };
  data: unknown;
  run?: (input: Record<string, unknown>) => Promise<unknown>;
}>();

const options = computed(() => optionsOf(properties.panel));
const fields = computed(() => formFields(options.value.schema));
const values = reactive(
  initialValues(fields.value, resolvePointer(properties.data, options.value.valuePointer ?? "")),
);
const touched = reactive(new Set<string>());
const submitted = ref(false);
const running = ref(false);
const result = ref<string>();
const runError = ref<string>();
const form = useTemplateRef<HTMLFormElement>("form");

/** Each field's problem with its current value, checked once per change. */
const problems = computed(() => {
  const byName = new Map<string, string | undefined>();
  for (const field of fields.value)
    byName.set(field.name, fieldError(field, values[field.name] ?? ""));
  return byName;
});

/** The problems shown: a field's only once it's been touched or the form submitted. */
const shownErrors = computed(() => {
  const byName = new Map<string, string | undefined>();
  for (const [name, problem] of problems.value)
    byName.set(name, submitted.value || touched.has(name) ? problem : undefined);
  return byName;
});

function update(field: FormFieldModel, value: string | boolean) {
  values[field.name] = value;
  touched.add(field.name);
}

const submitBlockedReason = computed(() => {
  if (properties.run === undefined) return "This form has nowhere to send its values.";
  if (running.value) return "Running…";
  return undefined;
});

async function submit() {
  submitted.value = true;
  let valid = true;
  for (const problem of problems.value.values()) if (problem !== undefined) valid = false;

  if (!valid || properties.run === undefined) {
    // The errors show from this submit on: wait for them to render before focusing the first.
    await nextTick();
    form.value?.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus();
    return;
  }
  running.value = true;
  runError.value = undefined;
  result.value = undefined;
  try {
    const output = await properties.run(formPayload(fields.value, values));
    result.value = typeof output === "string" ? output : JSON.stringify(output, undefined, 2);
  } catch (runFailure) {
    if (runFailure instanceof PanelLoadError) runError.value = runFailure.message;
    else {
      // Not the hub's answer: a bug, for the console.
      console.error(runFailure);
      runError.value = "Something went wrong running it.";
    }
  } finally {
    running.value = false;
  }
}
</script>

<template>
  <form ref="form" class="flex max-w-lg flex-col gap-4" novalidate @submit.prevent="submit">
    <template v-for="field in fields" :key="field.name">
      <label
        v-if="field.schema.type === 'boolean'"
        class="flex items-center gap-2 text-body text-text-2"
      >
        <input
          type="checkbox"
          :checked="values[field.name] === true"
          @change="update(field, ($event.target as HTMLInputElement).checked)"
        />
        {{ field.schema.title }}
      </label>
      <SelectField
        v-else-if="field.schema.enum"
        :model-value="String(values[field.name] ?? '')"
        :label="field.schema.title"
        :choices="field.schema.enum"
        :hint="field.schema.description"
        :error="shownErrors.get(field.name)"
        :none-label="field.required ? undefined : 'None'"
        @update:model-value="update(field, $event)"
      />
      <TextField
        v-else
        :model-value="String(values[field.name] ?? '')"
        :label="field.schema.title"
        :hint="field.schema.description"
        :error="shownErrors.get(field.name)"
        @update:model-value="update(field, $event)"
      />
    </template>
    <div class="flex items-center gap-3">
      <ActionButton type="submit" variant="primary" :disabled-reason="submitBlockedReason">
        {{ options.submitLabel ?? "Run" }}
      </ActionButton>
      <p v-if="runError" role="alert" class="flex items-start gap-1.5 text-secondary text-warning">
        <IconGlyph name="alert" class="mt-0.5" />
        <span>Couldn't run it. {{ runError }}</span>
      </p>
    </div>
    <CodeBlock v-if="result !== undefined" :text="result" label="result" />
  </form>
</template>
