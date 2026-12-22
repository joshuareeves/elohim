<script setup lang="ts">
import { computed, useId } from "vue";

import FieldMessage from "./FieldMessage.vue";

/**
 * The frame every labelled form field shares: the label above, the control
 * in the slot, and under it either the error (what's wrong and how to fix
 * it, in Down red with a warning icon, style guide §2) or the hint. The slot
 * gets the control's `id`, its `describedBy` (the message, when there is
 * one), whether it's `invalid`, and the `controlClass` that draws it, so
 * every kind of control looks and reads the same. A field of several controls,
 * such as radio buttons, says so with `isGroup`: a label can only be for one, so
 * the group takes its name from `labelledBy`. A control of several lines says so
 * with `isMultiline`, and is as tall as its lines make it. One that can't be
 * changed says so with `isDisabled`, and disables itself: its value stays readable.
 */
const properties = defineProps<{
  label: string;
  error?: string;
  hint?: string;
  isGroup?: boolean;
  isMultiline?: boolean;
  isDisabled?: boolean;
}>();

defineSlots<{
  default(control: {
    id: string;
    labelledBy: string;
    describedBy: string | undefined;
    invalid: "true" | undefined;
    controlClass: string[];
  }): unknown;
}>();

const controlId = useId();
const labelId = useId();
const messageId = useId();

// An empty error shows no message, so the hint shows instead.
const hasMessage = computed(() => Boolean(properties.error) || Boolean(properties.hint));
const controlClass = computed(() => [
  "rounded-control border bg-card px-3 text-body",
  properties.isDisabled ? "cursor-not-allowed text-text-secondary" : "text-text",
  properties.isMultiline ? "py-2" : "h-control",
  properties.error ? "border-down" : "border-border",
]);
</script>

<template>
  <div class="flex flex-col gap-1">
    <component
      :is="isGroup ? 'span' : 'label'"
      :id="labelId"
      :for="isGroup ? undefined : controlId"
      class="text-secondary font-medium text-text-2"
      >{{ label }}</component
    >
    <slot
      :id="controlId"
      :labelled-by="labelId"
      :described-by="hasMessage ? messageId : undefined"
      :invalid="error ? 'true' : undefined"
      :control-class="controlClass"
    />
    <FieldMessage :id="messageId" :error="error" :hint="hint" />
  </div>
</template>
