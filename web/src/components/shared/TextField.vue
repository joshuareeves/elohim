<script setup lang="ts">
import { useTemplateRef } from "vue";

import FieldFrame from "./FieldFrame.vue";

/**
 * A labelled text input with inline validation: the error shows next to the
 * field and is tied to it for screen readers. The page owns the validation
 * rules and passes the message in `error`: it says what's wrong and how to
 * fix it, and shows in Down red with a warning icon (style guide §2). Any
 * other attribute, such as `type` or `autocomplete`, is the input's.
 */
defineProps<{ label: string; error?: string; hint?: string; isDisabled?: boolean }>();

defineOptions({ inheritAttrs: false });

const value = defineModel<string>({ required: true });

const input = useTemplateRef("input");
defineExpose({
  focus: () => input.value?.focus(),
  hasFocus: () => input.value !== null && document.activeElement === input.value,
});
</script>

<template>
  <FieldFrame v-slot="control" :label="label" :error="error" :hint="hint" :is-disabled="isDisabled">
    <input
      :id="control.id"
      ref="input"
      v-model="value"
      type="text"
      :disabled="isDisabled"
      v-bind="$attrs"
      :class="control.controlClass"
      :aria-invalid="control.invalid"
      :aria-describedby="control.describedBy"
    />
  </FieldFrame>
</template>
