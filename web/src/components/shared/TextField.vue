<script setup lang="ts">
import { useId } from "vue";

import IconGlyph from "./IconGlyph.vue";

/**
 * A labelled text input with inline validation: the error shows next to the
 * field and is tied to it for screen readers. The page owns the validation
 * rules and passes the message in `error`: it says what's wrong and how to
 * fix it, and shows in Down red with a warning icon (style guide §2).
 */
defineProps<{ label: string; error?: string; hint?: string }>();

const value = defineModel<string>({ required: true });

const inputId = useId();
const messageId = useId();
</script>

<template>
  <div class="flex flex-col gap-1">
    <label :for="inputId" class="text-secondary font-medium text-text-2">{{ label }}</label>
    <input
      :id="inputId"
      v-model="value"
      type="text"
      class="h-control rounded-control border bg-card px-3 text-body text-text"
      :class="error ? 'border-down' : 'border-border'"
      :aria-invalid="error ? 'true' : undefined"
      :aria-describedby="error || hint ? messageId : undefined"
    />
    <p v-if="error" :id="messageId" class="flex items-start gap-1.5 text-secondary text-down">
      <IconGlyph name="alert" class="mt-0.5" />
      <span>{{ error }}</span>
    </p>
    <p v-else-if="hint" :id="messageId" class="text-secondary text-text-secondary">{{ hint }}</p>
  </div>
</template>
