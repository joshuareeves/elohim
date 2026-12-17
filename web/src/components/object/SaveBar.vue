<script setup lang="ts">
import ActionButton from "../shared/ActionButton.vue";

/**
 * The sticky Save / Discard bar of an object page, shown once something
 * changes. When the edit can't be saved yet (a field is invalid), pass the
 * reason: Save then stays visible but disabled, with the reason as its tooltip.
 */
defineProps<{ saveBlockedReason?: string }>();

defineEmits<{ save: []; discard: [] }>();
</script>

<template>
  <section
    aria-label="Unsaved changes"
    class="sticky bottom-0 z-30 flex items-center gap-3 border-t border-border bg-inset px-6 py-3"
  >
    <p class="flex-1 text-body text-text">You have unsaved changes.</p>
    <ActionButton @click="$emit('discard')">Discard</ActionButton>
    <ActionButton variant="primary" :disabled-reason="saveBlockedReason" @click="$emit('save')">
      Save
    </ActionButton>
  </section>
</template>
