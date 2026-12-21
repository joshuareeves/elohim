<script setup lang="ts">
import { SwitchRoot, SwitchThumb } from "reka-ui";
import { computed, useId } from "vue";

import AppTooltip from "./AppTooltip.vue";
import FieldMessage from "./FieldMessage.vue";
import IconGlyph from "./IconGlyph.vue";

/**
 * A switch, for a setting that takes effect at once (style guide §5): a yes or
 * no that waits for Save is a `CheckboxField`. It shows `isOn` and never moves
 * by itself: `switch` asks for the other position, and the caller asks the hub.
 * Until the hub has answered, pass the position asked for as `isOn`, and say in
 * `disabledReason` what is going on. When it was refused or got lost, pass the
 * old position again and why in `failure`, which shows beside the switch. `hint`
 * says plainly what turning it on means. Disabled, it can still have the focus
 * and shows the reason as its tooltip, as `ActionButton` does.
 */
const properties = defineProps<{
  isOn: boolean;
  label: string;
  hint?: string;
  disabledReason?: string;
  /** Why the last change didn't take, as sentences. */
  failure?: string;
}>();

const emit = defineEmits<{ switch: [isOn: boolean] }>();

const switchId = useId();
const hintId = useId();
const reasonId = useId();

const describedBy = computed(() => {
  const ids: string[] = [];
  if (properties.hint) ids.push(hintId);
  if (properties.disabledReason !== undefined) ids.push(reasonId);
  return ids.length === 0 ? undefined : ids.join(" ");
});

function ask(isOn: boolean) {
  if (properties.disabledReason === undefined) emit("switch", isOn);
}
</script>

<template>
  <div class="flex flex-col gap-1">
    <div class="flex min-h-control flex-wrap items-center gap-x-3 gap-y-1">
      <AppTooltip :text="disabledReason ?? ''" :disabled="disabledReason === undefined">
        <SwitchRoot
          :id="switchId"
          :model-value="isOn"
          class="inline-flex h-6 w-switch shrink-0 items-center rounded-full border px-1"
          :class="[
            isOn ? 'justify-end border-action bg-action' : 'border-text-secondary bg-card',
            disabledReason === undefined ? '' : 'cursor-not-allowed opacity-60',
          ]"
          :aria-disabled="disabledReason === undefined ? undefined : 'true'"
          :aria-describedby="describedBy"
          @update:model-value="ask"
        >
          <SwitchThumb
            class="size-4 rounded-full"
            :class="isOn ? 'bg-page' : 'bg-text-secondary'"
          />
        </SwitchRoot>
      </AppTooltip>
      <label :for="switchId" class="text-body text-text">{{ label }}</label>
      <!-- Always there, so that a screen reader says a failure when it comes. -->
      <p
        role="status"
        class="flex min-w-0 items-start gap-1.5 text-body text-warning empty:sr-only"
      >
        <template v-if="failure">
          <IconGlyph name="alert" class="mt-0.5" />
          <span class="min-w-0 wrap-anywhere">{{ failure }}</span>
        </template>
      </p>
    </div>
    <FieldMessage :id="hintId" :hint="hint" />
    <span v-if="disabledReason !== undefined" :id="reasonId" class="sr-only">{{
      disabledReason
    }}</span>
  </div>
</template>
