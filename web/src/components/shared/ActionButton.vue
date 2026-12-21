<script setup lang="ts">
import { computed, useId, useTemplateRef } from "vue";

import AppTooltip from "./AppTooltip.vue";

/**
 * The one button. An action that doesn't apply is shown disabled with the
 * reason as a tooltip (style guide §5), never hidden: pass `disabledReason`.
 * The button stays focusable so keyboard users reach the reason, which is also
 * its accessible description (tooltips alone aren't announced). A disabled
 * submit button doesn't submit its form. `note` is a tooltip that the button
 * always has, after any reason, and is part of its description too: what a
 * label can't say, such as whose the action is.
 */
const properties = withDefaults(
  defineProps<{
    variant?: "default" | "primary" | "destructive";
    disabledReason?: string;
    type?: "button" | "submit";
    note?: string;
  }>(),
  { variant: "default", disabledReason: undefined, type: "button", note: undefined },
);

// The attributes (class, aria-label...) belong on the button, not on the tooltip wrapper.
defineOptions({ inheritAttrs: false });

const emit = defineEmits<{ click: [] }>();

const reasonId = useId();

const description = computed(() => {
  const parts: string[] = [];
  if (properties.disabledReason !== undefined) parts.push(properties.disabledReason);
  if (properties.note !== undefined) parts.push(properties.note);
  return parts.length === 0 ? undefined : parts.join(" ");
});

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
  <AppTooltip :text="description ?? ''" :disabled="description === undefined">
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
      :aria-describedby="description === undefined ? undefined : reasonId"
      @click="activate"
    >
      <slot />
    </button>
  </AppTooltip>
  <!-- Beside the button, not inside it, so the reason isn't part of its name as well as its description. -->
  <span v-if="description !== undefined" :id="reasonId" class="sr-only">{{ description }}</span>
</template>
