<script setup lang="ts">
import { useTemplateRef } from "vue";

import type { FormFieldModel, FormValues } from "../../screens/formModel";
import ChoiceField, { type Choice } from "../shared/ChoiceField.vue";
import SelectField from "../shared/SelectField.vue";
import TextField from "../shared/TextField.vue";

/**
 * The fields of a form panel, in the schema's order, each as the control for
 * its kind. A field in `choicesByName` is picked from those. The panel owns the
 * values and the messages in `errors`.
 */
defineProps<{
  fields: FormFieldModel[];
  values: FormValues;
  errors: ReadonlyMap<string, string | undefined>;
  choicesByName?: ReadonlyMap<string, Choice[]>;
}>();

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
  <div ref="container" class="flex flex-col gap-4">
    <template v-for="field in fields" :key="field.name">
      <label
        v-if="field.schema.type === 'boolean'"
        class="flex items-center gap-2 text-body text-text-2"
      >
        <input
          type="checkbox"
          :checked="values[field.name] === true"
          @change="$emit('update', field, ($event.target as HTMLInputElement).checked)"
        />
        {{ field.schema.title }}
      </label>
      <ChoiceField
        v-else-if="choicesByName?.has(field.name)"
        :model-value="String(values[field.name] ?? '')"
        :label="field.schema.title"
        :choices="choicesByName.get(field.name) ?? []"
        :hint="field.schema.description"
        :error="errors.get(field.name)"
        @update:model-value="$emit('update', field, $event)"
      />
      <SelectField
        v-else-if="field.schema.enum"
        :model-value="String(values[field.name] ?? '')"
        :label="field.schema.title"
        :choices="field.schema.enum"
        :hint="field.schema.description"
        :error="errors.get(field.name)"
        :none-label="field.required ? undefined : 'None'"
        @update:model-value="$emit('update', field, $event)"
      />
      <TextField
        v-else
        :model-value="String(values[field.name] ?? '')"
        :label="field.schema.title"
        :hint="field.schema.description"
        :error="errors.get(field.name)"
        @update:model-value="$emit('update', field, $event)"
      />
    </template>
  </div>
</template>
