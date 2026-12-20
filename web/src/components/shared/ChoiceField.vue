<script lang="ts">
import type { IdentityColor } from "./identity";

/** One of the choices of a `ChoiceField`. */
export interface Choice {
  value: string;
  label: string;
  /** An identity color, shown as a ■ before the label, which has to name it. */
  swatch?: IdentityColor;
}
</script>

<script setup lang="ts">
import { useId } from "vue";

import FieldFrame from "./FieldFrame.vue";
import { IdentityTextClass } from "./identity";

/**
 * A labelled choice from a few, all of them in view, framed and validated like
 * `TextField`; for a long list use `SelectField`. They are radio buttons, so the
 * one that's chosen isn't marked by color alone, and the arrow keys change it.
 * The choice for no value has the empty one, and a line of its own.
 */
defineProps<{ label: string; choices: Choice[]; error?: string; hint?: string }>();

const value = defineModel<string>({ required: true });

const groupName = useId();
</script>

<template>
  <FieldFrame v-slot="control" :label="label" :error="error" :hint="hint" is-group>
    <div
      :id="control.id"
      role="radiogroup"
      :aria-labelledby="control.labelledBy"
      :aria-invalid="control.invalid"
      :aria-describedby="control.describedBy"
      class="grid grid-cols-[repeat(auto-fill,minmax(var(--spacing-choice),1fr))] gap-2"
    >
      <label
        v-for="choice in choices"
        :key="choice.value"
        class="flex min-h-control items-center gap-2 rounded-control border px-2 text-body"
        :class="[
          choice.value === value
            ? 'border-border-strong bg-selected text-text'
            : 'border-border bg-card text-text-2 hover:border-border-strong',
          choice.value === '' ? 'col-span-full justify-self-start' : '',
        ]"
      >
        <input
          v-model="value"
          type="radio"
          class="shrink-0 scheme-dark"
          :name="groupName"
          :value="choice.value"
        />
        <span v-if="choice.swatch" aria-hidden="true" :class="IdentityTextClass[choice.swatch]"
          >■</span
        >
        {{ choice.label }}
      </label>
    </div>
  </FieldFrame>
</template>
