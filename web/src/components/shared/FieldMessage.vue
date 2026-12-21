<script setup lang="ts">
import IconGlyph from "./IconGlyph.vue";

/**
 * The line under a form control: the error, or else the hint, or nothing
 * without either. The control names `id` in its `aria-describedby`. Only for
 * building fields (`FieldFrame`, `CheckboxField`, `ToggleSwitch`).
 */
defineProps<{ id: string; error?: string; hint?: string }>();
</script>

<template>
  <p v-if="error" :id="id" class="flex items-start gap-1.5 text-secondary text-down">
    <IconGlyph name="alert" class="mt-0.5" />
    <span class="min-w-0 wrap-anywhere">{{ error }}</span>
  </p>
  <p v-else-if="hint" :id="id" class="text-secondary text-text-secondary">{{ hint }}</p>
</template>
