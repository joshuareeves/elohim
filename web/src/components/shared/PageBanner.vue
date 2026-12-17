<script setup lang="ts">
import { type ProblemState, stateTextClass, stateTintClass } from "./healthState";
import ActionButton from "./ActionButton.vue";
import IconGlyph from "./IconGlyph.vue";

/**
 * A problem on a page: a banner at the top with its fix action inside it
 * (e.g. "Retry now"). `severity` is the problem's health state; the message
 * says it in words, so color is never the only signal.
 */
defineProps<{
  severity: ProblemState;
  message: string;
  actionLabel?: string;
}>();

defineEmits<{ action: [] }>();
</script>

<template>
  <div
    :role="severity === 'down' ? 'alert' : 'status'"
    class="flex items-center gap-3 rounded-card border px-4 py-3 text-body"
    :class="stateTintClass[severity]"
  >
    <IconGlyph name="alert" :class="stateTextClass[severity]" />
    <p class="flex-1 text-text">{{ message }}</p>
    <ActionButton v-if="actionLabel" @click="$emit('action')">{{ actionLabel }}</ActionButton>
  </div>
</template>
