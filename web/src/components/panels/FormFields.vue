<script setup lang="ts">
import { useId, useTemplateRef } from "vue";

import type { FetchedChoices } from "../../api/screen.gen";
import type { FormFieldModel, FormValues } from "../../screens/formModel";
import ChoiceField, { type Choice } from "../shared/ChoiceField.vue";
import CheckboxField from "../shared/CheckboxField.vue";
import ListField from "../shared/ListField.vue";
import SelectField from "../shared/SelectField.vue";
import TextField from "../shared/TextField.vue";
import FetchedChoiceField from "./FetchedChoiceField.vue";

/** The choices of a field that are read from the hub, with what the form's data has of the stored one. */
export interface FetchedFieldChoices {
  choices: FetchedChoices;
  storedValue: string;
  storedItem: unknown;
}

/**
 * The fields of a form panel, in the schema's order, each as the control for
 * its kind. A field in `choicesByName` is picked from those, and one in
 * `fetchedChoicesByName` from what the hub has. One that holds a list has a
 * line for each entry. The panel owns the values and the messages in `errors`.
 * With `disabledReason`, which shows in one line above them, none can be changed.
 */
const properties = defineProps<{
  fields: FormFieldModel[];
  values: FormValues;
  errors: ReadonlyMap<string, string | undefined>;
  choicesByName?: ReadonlyMap<string, Choice[]>;
  fetchedChoicesByName?: ReadonlyMap<string, FetchedFieldChoices>;
  disabledReason?: string;
}>();

const reasonId = useId();

/** The read choices of a field that has them, which only such a field asks for. */
function fetchedChoicesOf(name: string): FetchedFieldChoices {
  const fetched = properties.fetchedChoicesByName?.get(name);
  if (fetched === undefined) throw new Error(`the field ${name} has no choices to read`);
  return fetched;
}

defineEmits<{ update: [field: FormFieldModel, value: string | boolean] }>();

const container = useTemplateRef<HTMLElement>("container");
defineExpose({
  /** Moves the focus to the first field with an error, once that shows. */
  focusFirstError: () => {
    const invalidField = container.value?.querySelector<HTMLElement>('[aria-invalid="true"]');
    // A group of radio buttons has the focus in the one that's chosen.
    const chosen = invalidField?.querySelector<HTMLElement>("input:checked");
    (chosen ?? invalidField?.querySelector<HTMLElement>("input") ?? invalidField)?.focus();
  },
});
</script>

<template>
  <div
    ref="container"
    class="flex flex-col gap-4"
    :role="disabledReason === undefined ? undefined : 'group'"
    :aria-describedby="disabledReason === undefined ? undefined : reasonId"
  >
    <p
      v-if="disabledReason !== undefined"
      :id="reasonId"
      class="text-secondary text-text-secondary"
    >
      {{ disabledReason }}
    </p>
    <template v-for="field in fields" :key="field.name">
      <CheckboxField
        v-if="field.schema.type === 'boolean'"
        :model-value="values[field.name] === true"
        :label="field.schema.title"
        :hint="field.schema.description"
        :error="errors.get(field.name)"
        :is-disabled="disabledReason !== undefined"
        @update:model-value="$emit('update', field, $event)"
      />
      <FetchedChoiceField
        v-else-if="fetchedChoicesByName?.has(field.name)"
        :model-value="String(values[field.name] ?? '')"
        :label="field.schema.title"
        v-bind="fetchedChoicesOf(field.name)"
        :hint="field.schema.description"
        :error="errors.get(field.name)"
        :is-disabled="disabledReason !== undefined"
        @update:model-value="$emit('update', field, $event)"
      />
      <ChoiceField
        v-else-if="choicesByName?.has(field.name)"
        :model-value="String(values[field.name] ?? '')"
        :label="field.schema.title"
        :choices="choicesByName.get(field.name) ?? []"
        :hint="field.schema.description"
        :error="errors.get(field.name)"
        :is-disabled="disabledReason !== undefined"
        @update:model-value="$emit('update', field, $event)"
      />
      <SelectField
        v-else-if="field.schema.enum"
        :model-value="String(values[field.name] ?? '')"
        :label="field.schema.title"
        :choices="field.schema.enum"
        :hint="field.schema.description"
        :error="errors.get(field.name)"
        :is-disabled="disabledReason !== undefined"
        :none-label="field.required ? undefined : 'None'"
        @update:model-value="$emit('update', field, $event)"
      />
      <ListField
        v-else-if="field.list"
        :model-value="String(values[field.name] ?? '')"
        :label="field.schema.title"
        :default-entries="field.list.default"
        :hint="field.schema.description"
        :error="errors.get(field.name)"
        :disabled-reason="disabledReason"
        @update:model-value="$emit('update', field, $event)"
      />
      <TextField
        v-else
        :model-value="String(values[field.name] ?? '')"
        :label="field.schema.title"
        :hint="field.schema.description"
        :error="errors.get(field.name)"
        :is-disabled="disabledReason !== undefined"
        @update:model-value="$emit('update', field, $event)"
      />
    </template>
  </div>
</template>
