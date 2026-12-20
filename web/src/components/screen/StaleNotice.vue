<script setup lang="ts">
import { formatMoment } from "../../screens/values";
import ActionButton from "../shared/ActionButton.vue";
import IconGlyph from "../shared/IconGlyph.vue";

/**
 * Says quietly that what's shown couldn't be refreshed, why, and from when it
 * is (`loadedAt`, in Unix milliseconds), with a Retry. For what still has
 * something to show: without that it's an error (`PanelCard`).
 */
defineProps<{ reason: string; loadedAt?: number }>();

defineEmits<{ retry: [] }>();
</script>

<template>
  <div class="flex flex-wrap items-center gap-2" data-stale>
    <p role="status" class="flex items-start gap-1.5 text-secondary text-text-secondary">
      <IconGlyph name="alert" class="mt-0.5 text-warning" />
      <span
        >Couldn't refresh, so this may be out of date.
        <template v-if="loadedAt !== undefined">It's from {{ formatMoment(loadedAt) }}. </template
        >{{ reason }}</span
      >
    </p>
    <ActionButton @click="$emit('retry')">Retry</ActionButton>
  </div>
</template>
