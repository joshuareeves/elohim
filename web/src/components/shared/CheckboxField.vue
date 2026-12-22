<script setup lang="ts">
import { useId } from "vue";

import FieldMessage from "./FieldMessage.vue";

/**
 * A yes or no among a form's fields, with its hint or error under it like
 * `TextField`. It waits for the form's Save or button; what acts at once is a
 * `ToggleSwitch` (style guide §5).
 */
defineProps<{ label: string; error?: string; hint?: string; isDisabled?: boolean }>();

const isChecked = defineModel<boolean>({ required: true });

const messageId = useId();
</script>

<template>
  <div class="flex flex-col gap-1">
    <label
      class="flex items-center gap-2 text-body"
      :class="isDisabled ? 'cursor-not-allowed text-text-secondary' : 'text-text-2'"
    >
      <input
        v-model="isChecked"
        type="checkbox"
        class="shrink-0 disabled:scheme-dark"
        :disabled="isDisabled"
        :aria-invalid="error ? 'true' : undefined"
        :aria-describedby="error || hint ? messageId : undefined"
      />
      {{ label }}
    </label>
    <FieldMessage :id="messageId" :error="error" :hint="hint" />
  </div>
</template>
