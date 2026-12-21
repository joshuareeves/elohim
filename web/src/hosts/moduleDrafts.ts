import {
  fieldError,
  type FormFieldModel,
  type FormValues,
  initialValues,
  storedChanges,
} from "../screens/formModel";
import { type ConfigForm, configForm, type ModuleEntry } from "./moduleSettings";

/** What one write of a module does. */
export type WriteKind = "on" | "off" | "retry" | "save";

/** What the hub said is wrong with a field's value, and in the answer to which write. */
export interface FieldRefusal {
  detail: string;
  writeKind: WriteKind;
}

/**
 * What has been typed in one module's form on Host → Modules, and what the hub
 * said about it, until it's saved or discarded. The panel keeps it reactive.
 */
export interface ModuleDraft {
  /** What was typed or picked where that isn't exactly what's stored, by field. */
  typedValues: Map<string, string | boolean>;
  /** What the hub refused of what was sent, by field, until that is changed or the failure it came with goes. */
  refusals: Map<string, FieldRefusal>;
  /** Why the last save failed, where no field says it. */
  saveFailure?: string;
  isSaving: boolean;
  /** Whether what is being saved was discarded meanwhile. */
  isSaveDiscarded: boolean;
  /**
   * The module as it was listed when its form was first changed: while it has
   * unsaved changes, the card keeps it, whatever the list says by then.
   */
  editedEntry?: ModuleEntry;
}

/** A draft with nothing in it, for a module whose form hasn't been touched. */
export function emptyDraft(): ModuleDraft {
  return { typedValues: new Map(), refusals: new Map(), isSaving: false, isSaveDiscarded: false };
}

/** One module's card on Host → Modules, as its list entry and its draft make it. */
export interface ModuleCardModel {
  /** The module as listed, or as it was when its form was first changed. */
  entry: ModuleEntry;
  /** Whether the hub doesn't list the module now: the card stays for its unsaved changes. */
  isUnlisted: boolean;
  /** Whether the hub lists the module without its settings now, which the card has from before. */
  isSchemaGone: boolean;
  /** The form of its settings, from the schema the card has; undefined without one. */
  form?: ConfigForm;
  fields: FormFieldModel[];
  storedValues: FormValues;
  shownValues: FormValues;
  /** What a save sends of each changed field (`storedChanges`). */
  changes: Map<string, unknown>;
  /** What's wrong with a changed field, as far as the page can tell. */
  ownErrors: Map<string, string>;
  /** What every field says is wrong: the hub's, and the page's own over it. */
  shownErrors: Map<string, string>;
  /** Whether it has unsaved changes, or a save of them under way. */
  isDirty: boolean;
}

type FilledForm = Pick<ModuleCardModel, "form" | "fields" | "storedValues" | "changes">;

/** The form of an entry's schema, with what is stored and what was typed in it. */
function filledForm(
  { configSchema }: ModuleEntry,
  storedConfig: Record<string, unknown>,
  typedValues: ReadonlyMap<string, string | boolean>,
): FilledForm {
  const form = configSchema === undefined ? undefined : configForm(configSchema);
  const fields = form?.kind === "fields" ? form.fields : [];
  const storedValues = initialValues(fields, storedConfig);
  return { form, fields, storedValues, changes: storedChanges(fields, typedValues, storedValues) };
}

/**
 * The card of a module from what the hub lists (`listedEntry`, undefined once it
 * doesn't) and its draft. While the draft has changes against the schema the
 * form was edited with, that schema stays, as does the module itself once it's
 * gone from the list. Undefined for a module that is neither listed nor
 * edited: its card goes.
 */
export function moduleCardModel(
  listedEntry: ModuleEntry | undefined,
  draft: ModuleDraft | undefined,
): ModuleCardModel | undefined {
  const typedValues = draft?.typedValues ?? new Map<string, string | boolean>();
  const editedEntry = draft?.editedEntry;
  const storedConfig = listedEntry?.config ?? editedEntry?.config ?? {};
  const isSaveUnderWay = draft?.isSaving === true && !draft.isSaveDiscarded;

  let entry = listedEntry;
  let keptForm: FilledForm | undefined;
  if (editedEntry !== undefined) {
    const editedForm = filledForm(editedEntry, storedConfig, typedValues);
    if (isSaveUnderWay || editedForm.changes.size > 0) {
      const { configSchema } = editedEntry;
      entry = listedEntry === undefined ? editedEntry : { ...listedEntry, configSchema };
      keptForm = editedForm;
    }
  }
  if (entry === undefined) return undefined;
  const { form, fields, storedValues, changes } =
    keptForm ?? filledForm(entry, storedConfig, typedValues);

  const ownErrors = new Map<string, string>();
  for (const field of fields) {
    const typedValue = typedValues.get(field.name);
    if (typedValue === undefined || !changes.has(field.name)) continue;
    const message = fieldError(
      field,
      typeof typedValue === "string" ? typedValue.trim() : typedValue,
    );
    if (message !== undefined) ownErrors.set(field.name, message);
  }
  const shownErrors = new Map<string, string>();
  for (const [name, { detail }] of draft?.refusals ?? []) shownErrors.set(name, detail);
  for (const [name, message] of ownErrors) shownErrors.set(name, message);

  return {
    entry,
    isUnlisted: listedEntry === undefined,
    isSchemaGone:
      listedEntry !== undefined && listedEntry.configSchema === undefined && form !== undefined,
    form,
    fields,
    storedValues,
    shownValues: { ...storedValues, ...Object.fromEntries(typedValues) },
    changes,
    ownErrors,
    shownErrors,
    isDirty: changes.size > 0 || isSaveUnderWay,
  };
}

/**
 * The required fields that are empty and say nothing yet, which Save waits for,
 * by name: the Save bar isn't the module's, and a title could be any sentence.
 */
export function unfilledNames(card: ModuleCardModel): string[] {
  const names: string[] = [];
  for (const field of card.fields) {
    const shownValue = card.shownValues[field.name];
    const isEmpty = typeof shownValue === "string" && shownValue.trim() === "";
    if (field.required && isEmpty && !card.ownErrors.has(field.name)) names.push(field.name);
  }
  return names;
}
