<script setup lang="ts">
import { computed } from "vue";

import { listText, tidyListText } from "../../screens/formModel";
import ActionButton from "./ActionButton.vue";
import FieldFrame from "./FieldFrame.vue";

/**
 * A labelled text input for a list, with one entry on each line, framed and
 * validated like `TextField`. The button under it fills in `defaultEntries`, as
 * if they were typed: an empty field is an empty list, never the default. With
 * `disabledReason` neither can be used, and the button says why.
 */
const properties = defineProps<{
  label: string;
  defaultEntries: readonly string[];
  error?: string;
  hint?: string;
  disabledReason?: string;
}>();

const value = defineModel<string>({ required: true });

// Tidied like what it is compared with, however it was declared.
const defaultText = computed(() => tidyListText(listText(properties.defaultEntries)));
const defaultBlockedReason = computed(() => {
  if (properties.disabledReason !== undefined) return properties.disabledReason;
  return tidyListText(value.value) === defaultText.value
    ? "The field shows the default."
    : undefined;
});
</script>

<template>
  <div class="flex flex-col gap-2">
    <FieldFrame
      v-slot="control"
      :label="label"
      :error="error"
      :hint="hint"
      is-multiline
      :is-disabled="disabledReason !== undefined"
    >
      <!-- Without wrapping, a long entry doesn't look like two. -->
      <textarea
        :id="control.id"
        v-model="value"
        rows="4"
        wrap="off"
        spellcheck="false"
        class="resize-y"
        :disabled="disabledReason !== undefined"
        :class="control.controlClass"
        :aria-invalid="control.invalid"
        :aria-describedby="control.describedBy"
      ></textarea>
    </FieldFrame>
    <div class="flex">
      <ActionButton :disabled-reason="defaultBlockedReason" @click="value = defaultText">
        Use the default
      </ActionButton>
    </div>
  </div>
</template>
