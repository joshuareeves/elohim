<script setup lang="ts">
import { computed, nextTick, ref, shallowReactive, useTemplateRef, watch } from "vue";

import type { FieldChoices, Panel } from "../../api/screen.gen";
import { ConflictError, PanelLoadError, RefusedFieldsError } from "../../screens/dataSources";
import { placeRefusal } from "../../screens/fieldRefusals";
import {
  areStoredAlike,
  fieldError,
  formFields,
  type FormFieldModel,
  type FormValues,
  initialValues,
  storedChanges,
  tidyListText,
} from "../../screens/formModel";
import { optionsOf } from "../../screens/panelOptions";
import { resolvePointer } from "../../screens/pointer";
import { permissionToStore, useRoleReason } from "../../session/permissions";
import { registerObjectEdit } from "../object/objectEdit";
import type { Choice } from "../shared/ChoiceField.vue";
import FormFields, { type FetchedFieldChoices } from "./FormFields.vue";

/**
 * The form panel for what the hub stores (`stored` in its options), whose page
 * has the Save bar that saves and discards it. A field shows what the
 * hub has, in `data`, until it's changed, and then what was typed, whatever the
 * hub has by then. `store` sends the changed fields, and resolves once `data`
 * has what's stored. After a save that failed everything typed is still there,
 * and what the hub said is at its fields, or in the Save bar. A conflict (409)
 * shows at the field that the declaration names, until anything is changed.
 * Discard during a save drops what was typed, and what the hub then says about
 * it: the fields show what's stored, also if that's what was sent.
 * Save waits for a required field that is empty, as on the page of an object
 * that isn't stored yet, where nothing is: its field says so only once it's
 * been changed. A field whose choices are read from the hub
 * (`fetchedChoices`) is a dropdown of those (`FetchedChoiceField`). One that
 * holds a list (`lists`) shows the lines as they're sent, from Save on.
 * For a user whose role doesn't allow storing it, nothing can be changed. What
 * was typed before the role changed stays until it's discarded.
 */
const properties = defineProps<{
  panel: Panel & { type: "form" };
  data: unknown;
  store: (changes: Record<string, unknown>) => Promise<void>;
}>();

const options = computed(() => optionsOf(properties.panel));
const fields = computed(() => formFields(options.value.schema, options.value.stored?.lists));
const storedValues = computed(() =>
  initialValues(fields.value, resolvePointer(properties.data, options.value.valuePointer ?? "")),
);

/** What the user typed or picked where that isn't exactly what's stored, by field. */
const typedValues = shallowReactive(new Map<string, string | boolean>());
/** What the hub said is wrong with what was sent, by field, until that is changed. */
const refusals = shallowReactive(new Map<string, string>());
/** The declaration's message for a conflict, at its field, after a save that ran into one. */
const conflict = ref<{ field: string; message: string }>();
const saveFailure = ref<string>();
const isSaving = ref(false);
/** Whether what is being saved was discarded meanwhile. */
const isSaveDiscarded = ref(false);

const shownValues = computed<FormValues>(() => ({
  ...storedValues.value,
  ...Object.fromEntries(typedValues),
}));
const changes = computed(() => storedChanges(fields.value, typedValues, storedValues.value));

/** What's wrong with a changed field, as far as the page can tell. */
const ownErrors = computed(() => {
  const byName = new Map<string, string>();
  for (const field of fields.value) {
    const typed = typedValues.get(field.name);
    if (typed === undefined || !changes.value.has(field.name)) continue;
    const message = fieldError(field, typeof typed === "string" ? typed.trim() : typed);
    if (message !== undefined) byName.set(field.name, message);
  }
  return byName;
});
const shownErrors = computed(() => {
  const byName = new Map(refusals);
  if (conflict.value !== undefined) byName.set(conflict.value.field, conflict.value.message);
  for (const [name, message] of ownErrors.value) byName.set(name, message);
  return byName;
});

// What was never a change, such as a space after the text, goes when the hub's
// value changes, and the field follows the hub again. So does what was typed
// once the hub had the same, which also isn't a change. Not while saving: the
// save itself sorts out what was sent from what was typed meanwhile.
watch(storedValues, (stored, earlier) => {
  if (isSaving.value) return;
  for (const field of fields.value) {
    const typed = typedValues.get(field.name);
    const earlierValue = earlier[field.name] ?? "";
    if (typed === undefined || (stored[field.name] ?? "") === earlierValue) continue;
    if (areStoredAlike(field, typed, earlierValue)) typedValues.delete(field.name);
  }
});

function update(field: FormFieldModel, value: string | boolean) {
  // While saving, what's stored is about to change: what was stored before can
  // be a change by then.
  if (!isSaving.value && value === storedValues.value[field.name]) typedValues.delete(field.name);
  else typedValues.set(field.name, value);
  refusals.delete(field.name);
  conflict.value = undefined;
  saveFailure.value = undefined;
}

function discard() {
  isSaveDiscarded.value = isSaving.value;
  typedValues.clear();
  refusals.clear();
  conflict.value = undefined;
  saveFailure.value = undefined;
}

const fieldList = useTemplateRef("fieldList");

/** Puts what the hub refused at its fields, and the rest in the Save bar. */
async function showRefusal({ fieldDetails }: RefusedFieldsError, sent: Map<string, unknown>) {
  const fieldNames = fields.value.map((field) => field.name);
  const { atFields, elsewhere } = placeRefusal(fieldDetails, fieldNames);
  for (const [name, detail] of atFields)
    // What was changed since isn't what the hub refused.
    if (typedValues.get(name) === sent.get(name)) refusals.set(name, detail);

  if (elsewhere.length > 0) saveFailure.value = `The hub refused ${elsewhere.join(" ")}`;
  await focusFirstError();
}

/**
 * Unless the user has gone on to something else since Save: it takes the focus
 * only from the page's `SaveBar`, which marks itself with `data-save-bar`.
 */
async function focusFirstError() {
  if (!(document.activeElement?.closest("[data-save-bar]") instanceof HTMLElement)) return;
  await nextTick();
  fieldList.value?.focusFirstError();
}

/** Says why a save failed, unless what it sent was discarded meanwhile. */
async function showFailure(failure: unknown, sent: Map<string, unknown>) {
  if (isSaveDiscarded.value) return;
  const declaredConflict = options.value.stored?.conflict;
  if (failure instanceof RefusedFieldsError) await showRefusal(failure, sent);
  else if (failure instanceof ConflictError && declaredConflict !== undefined) {
    // It's about what was sent: once anything sent was changed since, it's moot.
    for (const [name, value] of sent) if (typedValues.get(name) !== value) return;
    conflict.value = declaredConflict;
    await focusFirstError();
  } else if (failure instanceof PanelLoadError) saveFailure.value = failure.message;
  else saveFailure.value = "Something went wrong saving it.";
}

/** The titles of the required fields that are empty and say nothing yet. */
const unfilledTitles = computed(() => {
  const titles: string[] = [];
  for (const field of fields.value) {
    const shown = shownValues.value[field.name];
    const isEmpty = typeof shown === "string" && shown.trim() === "";
    if (field.required && isEmpty && !ownErrors.value.has(field.name))
      titles.push(field.schema.title);
  }
  return titles;
});

const roleReason = useRoleReason(() => permissionToStore(options.value.stored?.operation));

const saveBlockedReason = computed(() => {
  if (roleReason.value !== undefined) return roleReason.value;
  if (isSaving.value) return "Saving…";
  if (ownErrors.value.size > 0) return "Fix the highlighted fields first.";
  const titles = unfilledTitles.value;
  if (titles.length === 0) return undefined;
  const last = titles.at(-1) ?? "";
  const listed = titles.length === 1 ? last : `${titles.slice(0, -1).join(", ")} and ${last}`;
  return `Fill in ${listed} first.`;
});

/** Shows the lists that were typed as they're about to be sent. */
function tidyTypedLists() {
  for (const field of fields.value) {
    const typed = typedValues.get(field.name);
    if (field.list !== undefined && typeof typed === "string")
      typedValues.set(field.name, tidyListText(typed));
  }
}

async function save() {
  if (saveBlockedReason.value !== undefined) return;
  tidyTypedLists();
  isSaving.value = true;
  isSaveDiscarded.value = false;
  saveFailure.value = undefined;
  refusals.clear();
  conflict.value = undefined;
  const sent = new Map(typedValues);
  try {
    await properties.store(Object.fromEntries(changes.value));
    // What was typed while the hub was at it is the next change.
    for (const [name, value] of sent) if (typedValues.get(name) === value) typedValues.delete(name);
  } catch (saveError) {
    // Not the hub's answer: a bug, for the console.
    if (!(saveError instanceof PanelLoadError)) console.error(saveError);
    await showFailure(saveError, sent);
  } finally {
    isSaving.value = false;
  }
}

registerObjectEdit({
  isDirty: () => (isSaving.value && !isSaveDiscarded.value) || changes.value.size > 0,
  saveBlockedReason: () => saveBlockedReason.value,
  saveFailure: () => saveFailure.value,
  save: () => void save(),
  discard,
  isSaving: () => isSaving.value,
  shownValues: () => shownValues.value,
});

/** The choices of a field, with the one for no value first, which says what it comes down to now. */
function choicesOf({ none, options: offered }: FieldChoices): Choice[] {
  if (none === undefined) return [...offered];
  const standsFor =
    none.standsForPointer === undefined
      ? undefined
      : resolvePointer(properties.data, none.standsForPointer);
  let noneLabel = none.label;
  for (const { value, label } of offered)
    if (value === standsFor) noneLabel = `${none.label}: ${label}`;

  return [{ value: "", label: noneLabel }, ...offered];
}

const fetchedChoicesByName = computed(() => {
  const byName = new Map<string, FetchedFieldChoices>();
  const stored = options.value.stored;
  const current = resolvePointer(properties.data, options.value.valuePointer ?? "");
  for (const [name, choices] of Object.entries(stored?.fetchedChoices ?? {})) {
    const storedValue = storedValues.value[name];
    byName.set(name, {
      choices,
      storedValue: typeof storedValue === "string" ? storedValue : "",
      storedItem:
        choices.storedItemPointer === undefined
          ? undefined
          : resolvePointer(current, choices.storedItemPointer),
    });
  }
  return byName;
});

const choicesByName = computed(() => {
  const byName = new Map<string, Choice[]>();
  for (const [name, choices] of Object.entries(options.value.stored?.choices ?? {}))
    byName.set(name, choicesOf(choices));
  return byName;
});
</script>

<template>
  <FormFields
    ref="fieldList"
    class="max-w-lg"
    :fields="fields"
    :values="shownValues"
    :errors="shownErrors"
    :choices-by-name="choicesByName"
    :fetched-choices-by-name="fetchedChoicesByName"
    :disabled-reason="roleReason"
    @update="update"
  />
</template>
