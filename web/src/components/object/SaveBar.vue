<script setup lang="ts">
import ActionButton from "../shared/ActionButton.vue";
import IconGlyph from "../shared/IconGlyph.vue";

/**
 * The sticky Save / Discard bar of an object page, shown once something
 * changes. When the edit can't be saved yet (a field is invalid), pass the
 * reason: Save then stays visible but disabled, with the reason as its tooltip.
 * `saveFailure` says why the last save failed, where no field does. `message`
 * replaces the line about unsaved changes, for an object that isn't stored yet.
 */
defineProps<{ saveBlockedReason?: string; saveFailure?: string; message?: string }>();

defineEmits<{ save: []; discard: [] }>();
</script>

<template>
  <section
    data-save-bar
    aria-label="Unsaved changes"
    class="sticky bottom-0 z-30 flex flex-wrap items-center justify-end gap-3 border-t border-border bg-inset px-6 py-3"
  >
    <div class="min-w-0 flex-1 basis-menu">
      <p class="text-body text-text">{{ message ?? "You have unsaved changes." }}</p>
      <p v-if="saveFailure" role="alert" class="flex items-start gap-1.5 text-body text-warning">
        <IconGlyph name="alert" class="mt-0.5" />
        <span class="min-w-0 wrap-anywhere">Not saved. {{ saveFailure }}</span>
      </p>
    </div>
    <div class="flex gap-3">
      <ActionButton @click="$emit('discard')">Discard</ActionButton>
      <ActionButton variant="primary" :disabled-reason="saveBlockedReason" @click="$emit('save')">
        Save
      </ActionButton>
    </div>
  </section>
</template>
