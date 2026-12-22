<script setup lang="ts">
import FieldFrame from "./FieldFrame.vue";

/**
 * A labelled choice from a list, framed and validated like `TextField`.
 * `noneLabel` adds an empty first choice, for a field that may be left
 * unset; its value is the empty string.
 */
defineProps<{
  label: string;
  choices: string[];
  error?: string;
  hint?: string;
  noneLabel?: string;
  isDisabled?: boolean;
}>();

const value = defineModel<string>({ required: true });
</script>

<template>
  <FieldFrame v-slot="control" :label="label" :error="error" :hint="hint" :is-disabled="isDisabled">
    <select
      :id="control.id"
      v-model="value"
      :class="control.controlClass"
      :disabled="isDisabled"
      :aria-invalid="control.invalid"
      :aria-describedby="control.describedBy"
    >
      <option v-if="noneLabel !== undefined" value="">{{ noneLabel }}</option>
      <option v-for="choice in choices" :key="choice" :value="choice">{{ choice }}</option>
    </select>
  </FieldFrame>
</template>
