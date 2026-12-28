<script lang="ts">
import type { AttemptFailure, AttemptWait } from "../../session/attempts";

/** A field of an `AccountForm`. */
export interface AccountField<TFieldName extends string> {
  /** Its name in the API, and the input's, which password managers go by. */
  name: TFieldName;
  label: string;
  /** What the browser and password managers may fill in: a token of HTML's `autocomplete`. */
  autocomplete: string;
  type?: "password";
  /** Which keys a phone shows for it, unless they're those for text. */
  inputMode?: "numeric";
  hint?: string;
  /** What it says when it's empty, as a sentence. */
  emptyError: string;
  /** What is wrong with what was typed, as far as the page can tell. */
  check?: (value: string, values: Readonly<Record<TFieldName, string>>) => string | undefined;
}
</script>

<script setup lang="ts" generic="TFieldName extends string">
import { computed, nextTick, onMounted, ref, shallowReactive, shallowRef, watch } from "vue";

import { useFailureText } from "../../session/failureText";
import ActionButton from "../shared/ActionButton.vue";
import IconGlyph from "../shared/IconGlyph.vue";
import TextField from "../shared/TextField.vue";

/**
 * The form for setup, for each step of signing in and for changing something of
 * the account: a real one, with a button of its own, so that password managers
 * know it. What's wrong with a field shows only after submitting, and until it's
 * changed; the first such field gets the focus. Any other failure of `send`
 * shows under the fields, a wait with the time that's left. The button works all
 * the while, since another username may not have to wait. A success empties the
 * fields.
 * The default slot is for what a password manager needs beside them, `after` for
 * what shows between them and the button, such as after a success, and `actions`
 * for what else can be done, beside the button.
 * `isInDialog` is for a dialog that asks for a code before it does something
 * destructive, once: the button is red and, after `actions`, at the right end, and
 * what was typed is gone from the form as soon as it's sent, whatever comes of it.
 */
const properties = defineProps<{
  fields: readonly AccountField<TFieldName>[];
  submitLabel: string;
  /** Why the button waits while the hub is at it. */
  sendingLabel: string;
  send: (values: Readonly<Record<TFieldName, string>>) => Promise<AttemptFailure | undefined>;
  /** Why the button doesn't apply now, although the form shows. */
  blockedReason?: string;
  isInDialog?: boolean;
  /** Whether the first field gets the focus as the form comes. */
  takesFocus?: boolean;
  /** A wait that is known without sending anything. A new one shows in place of any other failure. */
  knownWait?: AttemptWait;
}>();

const emit = defineEmits<{ change: [] }>();

function emptyValues(): Record<TFieldName, string> {
  const newValues: Partial<Record<TFieldName, string>> = {};
  for (const field of properties.fields) newValues[field.name] = "";
  return newValues as Record<TFieldName, string>;
}
const values = shallowRef(emptyValues());
const errors = shallowReactive(new Map<string, string>());
const failure = shallowRef<AttemptFailure>();
const isSending = ref(false);
const failureText = useFailureText(failure);

type FieldView = InstanceType<typeof TextField>;
const fieldViews = new Map<TFieldName, FieldView>();
function keepView(name: TFieldName, view: unknown) {
  if (view === null) fieldViews.delete(name);
  else fieldViews.set(name, view as FieldView);
}

/** The error of a field that has the focus already, which a screen reader wouldn't say again. */
const announcedError = ref("");
const announcement = computed(() => announcedError.value || failureText.announcedText.value);

async function showErrors(newErrors: ReadonlyMap<string, string>) {
  for (const [name, message] of newErrors) errors.set(name, message);
  await nextTick();
  for (const { name } of properties.fields) {
    const message = errors.get(name);
    if (message === undefined) continue;
    const view = fieldViews.get(name);
    if (view?.hasFocus() === true) announcedError.value = message;
    else view?.focus();
    return;
  }
}

function ownErrors(): Map<string, string> {
  const fieldErrors = new Map<string, string>();
  for (const field of properties.fields) {
    const value = values.value[field.name];
    const message = value === "" ? field.emptyError : field.check?.(value, values.value);
    if (message !== undefined) fieldErrors.set(field.name, message);
  }
  return fieldErrors;
}

function update(name: TFieldName, value: string) {
  values.value = { ...values.value, [name]: value };
  errors.delete(name);
  announcedError.value = "";
  emit("change");
}

async function submit() {
  if (isSending.value || properties.blockedReason !== undefined) return;
  errors.clear();
  announcedError.value = "";
  const fieldErrors = ownErrors();
  if (fieldErrors.size > 0) {
    await showErrors(fieldErrors);
    return;
  }
  failure.value = undefined;
  isSending.value = true;
  const sentValues = values.value;
  if (properties.isInDialog) values.value = emptyValues();
  try {
    failure.value = await properties.send(sentValues);
  } finally {
    isSending.value = false;
  }
  if (failure.value === undefined) values.value = emptyValues();
  else if (failure.value.kind === "fields") await showErrors(failure.value.errors);
}

function showWait(wait: AttemptWait | undefined) {
  if (wait !== undefined) failure.value = { kind: "wait", wait };
}
watch(() => properties.knownWait, showWait);

onMounted(() => {
  // Only now, so that the region that a screen reader says it from is there before it.
  showWait(properties.knownWait);
  const [firstField] = properties.fields;
  if (properties.takesFocus && firstField !== undefined) fieldViews.get(firstField.name)?.focus();
});
</script>

<template>
  <form class="flex flex-col gap-4" novalidate @submit.prevent="submit">
    <slot />
    <TextField
      v-for="field in fields"
      :key="field.name"
      :ref="(view) => keepView(field.name, view)"
      :model-value="values[field.name]"
      :label="field.label"
      :hint="field.hint"
      :error="errors.get(field.name)"
      :name="field.name"
      :type="field.type ?? 'text'"
      :autocomplete="field.autocomplete"
      :inputmode="field.inputMode"
      autocapitalize="none"
      spellcheck="false"
      @update:model-value="update(field.name, $event)"
    />
    <!-- Beside what shows: always there, so that a screen reader says it, and not each second. -->
    <p role="status" class="sr-only">{{ announcement }}</p>
    <p
      v-if="failureText.shownText.value !== undefined"
      class="flex items-start gap-1.5 text-secondary"
      :class="failureText.isWaitOver.value ? 'text-text-2' : 'text-warning'"
      data-attempt-failure
    >
      <IconGlyph v-if="!failureText.isWaitOver.value" name="alert" class="mt-0.5" />
      <span class="min-w-0 wrap-anywhere">{{ failureText.shownText.value }}</span>
    </p>
    <slot name="after" />
    <div class="flex flex-wrap gap-2" :class="isInDialog ? 'justify-end' : ''">
      <slot v-if="isInDialog" name="actions" />
      <ActionButton
        :variant="isInDialog ? 'destructive' : 'primary'"
        type="submit"
        :disabled-reason="isSending ? sendingLabel : blockedReason"
      >
        {{ submitLabel }}
      </ActionButton>
      <slot v-if="!isInDialog" name="actions" />
    </div>
  </form>
</template>
