<script setup lang="ts">
import { computed, useId } from "vue";

import IconGlyph from "./IconGlyph.vue";

/**
 * The frame every labelled form field shares: the label above, the control
 * in the slot, and under it either the error (what's wrong and how to fix
 * it, in Down red with a warning icon, style guide §2) or the hint. The slot
 * gets the control's `id`, its `describedBy` (the message, when there is
 * one), whether it's `invalid`, and the `controlClass` that draws it, so
 * every kind of control looks and reads the same. A field of several controls,
 * such as radio buttons, says so with `isGroup`: a label can only be for one, so
 * the group takes its name from `labelledBy`.
 */
const properties = defineProps<{
  label: string;
  error?: string;
  hint?: string;
  isGroup?: boolean;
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
  "h-control rounded-control border bg-card px-3 text-body text-text",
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
    <p v-if="error" :id="messageId" class="flex items-start gap-1.5 text-secondary text-down">
      <IconGlyph name="alert" class="mt-0.5" />
      <span class="min-w-0 wrap-anywhere">{{ error }}</span>
    </p>
    <p v-else-if="hint" :id="messageId" class="text-secondary text-text-secondary">{{ hint }}</p>
  </div>
</template>
