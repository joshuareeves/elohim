<script setup lang="ts">
import { useId, useTemplateRef } from "vue";

import AppTooltip from "./AppTooltip.vue";

/**
 * The one button. An action that doesn't apply is shown disabled with the
 * reason as a tooltip (style guide §5), never hidden: pass `disabledReason`.
 * The button stays focusable so keyboard users reach the reason, which is also
 * its accessible description (tooltips alone aren't announced). A disabled
 * submit button doesn't submit its form.
 */
const properties = withDefaults(
  defineProps<{
    variant?: "default" | "primary" | "destructive";
    disabledReason?: string;
    type?: "button" | "submit";
  }>(),
  { variant: "default", disabledReason: undefined, type: "button" },
);

// The attributes (class, aria-label...) belong on the button, not on the tooltip wrapper.
defineOptions({ inheritAttrs: false });

const emit = defineEmits<{ click: [] }>();

const reasonId = useId();

const button = useTemplateRef("button");
defineExpose({
  /** Moves the focus to the button, which takes it also while it's disabled. */
  focus: () => button.value?.focus(),
});

const VariantClass = {
  default: "border-border bg-card text-text-2 hover:border-border-strong",
  // The blue fill, with page-grey text like text on a status solid.
  primary:
    "border-action bg-action text-page font-medium hover:border-action-hover hover:bg-action-hover",
  // The one status hue outside health: Down-red text on a neutral button.
  destructive: "border-border bg-card text-down hover:border-border-strong",
};

function activate(event: MouseEvent) {
  if (properties.disabledReason === undefined) emit("click");
  else event.preventDefault();
}
</script>

<template>
  <AppTooltip :text="disabledReason ?? ''" :disabled="disabledReason === undefined">
    <button
      ref="button"
      v-bind="$attrs"
      :type="type"
      class="inline-flex h-control items-center gap-2 rounded-control border px-3 text-body"
      :class="[
        VariantClass[variant],
        disabledReason === undefined ? '' : 'cursor-not-allowed opacity-60',
      ]"
      :aria-disabled="disabledReason === undefined ? undefined : 'true'"
      :aria-describedby="disabledReason === undefined ? undefined : reasonId"
      @click="activate"
    >
      <slot />
    </button>
  </AppTooltip>
  <!-- Beside the button, not inside it, so the reason isn't part of its name as well as its description. -->
  <span v-if="disabledReason !== undefined" :id="reasonId" class="sr-only">{{
    disabledReason
  }}</span>
</template>
