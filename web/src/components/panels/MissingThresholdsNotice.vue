<script setup lang="ts">
import ActionButton from "../shared/ActionButton.vue";
import IconGlyph from "../shared/IconGlyph.vue";

/**
 * Says quietly that a panel couldn't load its thresholds, and why: without it
 * a disk that is nearly full would look as calm as any other.
 */
defineProps<{ reason: string }>();
defineEmits<{ retry: [] }>();
</script>

<template>
  <div class="flex flex-wrap items-center gap-2" data-missing-thresholds>
    <p role="status" class="flex items-start gap-1.5 text-secondary text-text-secondary">
      <IconGlyph name="alert" class="mt-0.5 text-warning" />
      <span
        >Couldn't load the thresholds, so nothing here says whether a value is past one.
        {{ reason }}</span
      >
    </p>
    <ActionButton @click="$emit('retry')">Retry</ActionButton>
  </div>
</template>
