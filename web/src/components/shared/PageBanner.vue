<script setup lang="ts">
import { type ProblemState, StateTextClass, StateTintClass } from "./healthState";
import ActionButton from "./ActionButton.vue";
import IconGlyph from "./IconGlyph.vue";

/**
 * A problem on a page: a banner at the top with its fix action inside it
 * (e.g. "Retry now"). `severity` is the problem's health state; the message
 * says it in words, so color is never the only signal. An informational banner
 * is for what isn't a problem: grey, without the warning sign. It isn't a live
 * region itself: put it in a `BannerRegion`, which is there before it. The
 * default slot is for a fix that is a link, after the message.
 */
defineProps<{
  severity: ProblemState | "informational";
  message: string;
  /** More about it, such as what to do, on a line of its own. */
  detail?: string;
  actionLabel?: string;
  /** Why the action doesn't apply now: its button is disabled with it. */
  actionDisabledReason?: string;
}>();

defineEmits<{ action: [] }>();
</script>

<template>
  <div
    data-banner
    class="flex items-center gap-3 rounded-card border px-4 py-3 text-body"
    :class="StateTintClass[severity]"
  >
    <IconGlyph v-if="severity !== 'informational'" name="alert" :class="StateTextClass[severity]" />
    <div class="min-w-0 flex-1 wrap-anywhere">
      <p class="text-text">{{ message }}</p>
      <p v-if="detail" class="mt-0.5 text-text-2">{{ detail }}</p>
    </div>
    <ActionButton
      v-if="actionLabel"
      :disabled-reason="actionDisabledReason"
      @click="$emit('action')"
      >{{ actionLabel }}</ActionButton
    >
    <slot />
  </div>
</template>
