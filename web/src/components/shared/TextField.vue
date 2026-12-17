<script setup lang="ts">
import FieldFrame from "./FieldFrame.vue";

/**
 * A labelled text input with inline validation: the error shows next to the
 * field and is tied to it for screen readers. The page owns the validation
 * rules and passes the message in `error`: it says what's wrong and how to
 * fix it, and shows in Down red with a warning icon (style guide §2).
 */
defineProps<{ label: string; error?: string; hint?: string }>();

const value = defineModel<string>({ required: true });
</script>

<template>
  <FieldFrame v-slot="control" :label="label" :error="error" :hint="hint">
    <input
      :id="control.id"
      v-model="value"
      type="text"
      :class="control.controlClass"
      :aria-invalid="control.invalid"
      :aria-describedby="control.describedBy"
    />
  </FieldFrame>
</template>
