import type { FieldList, FormField, FormSchema, StoredForm } from "../api/screen.gen";

/** The names that a form's fields can have (api/screen.schema.json's FormSchema). */
export const FieldNamePattern = /^[A-Za-z][A-Za-z0-9_]{0,63}$/;

/** One field of a schema form, in the order the schema lists it. */
export interface FormFieldModel {
  name: string;
  schema: FormField;
  required: boolean;
  /** Set for a field that holds a list, whose value is text with one entry on each line. */
  list?: FieldList;
}

/** What the user has typed or picked, by field name: text for text and number fields, a boolean for checkboxes. */
export type FormValues = Record<string, string | boolean>;

/**
 * The fields of a form schema, in the schema's order, each marked required or
 * not. `lists` has those that hold a list, which only a form for stored values
 * can have.
 */
export function formFields(schema: FormSchema, lists: StoredForm["lists"] = {}): FormFieldModel[] {
  const required = new Set(schema.required);
  const fields: FormFieldModel[] = [];
  for (const [name, field] of Object.entries(schema.properties)) {
    // A module's field may have the name of something that every object has.
    const list = Object.hasOwn(lists, name) ? lists[name] : undefined;
    fields.push({ name, schema: field, required: required.has(name), list });
  }

  return fields;
}

/**
 * The list that the text of a field stands for, as the hub is sent it: its
 * lines without the spaces around them, and without the empty ones, so none for
 * an empty text. For the text that shows the same, use `tidyListText`.
 */
export function listEntries(text: string): string[] {
  const entries: string[] = [];
  for (const line of text.split("\n")) {
    const entry = line.trim();
    if (entry !== "") entries.push(entry);
  }
  return entries;
}

/**
 * The text in which a field shows a list: each entry on a line of its own, as it
 * is. For entries that are clean already, such as stored ones. What was typed or
 * declared goes through `tidyListText` too, which cleans the text.
 */
export function listText(entries: readonly string[]): string {
  return entries.join("\n");
}

/**
 * What was typed into a field that holds a list, with only the lines that
 * `listEntries` finds in it. Show this once it's sent, so that the numbers by
 * which the hub names an entry are those of the lines shown, and compare by it
 * whether two texts stand for the same list.
 */
export function tidyListText(text: string): string {
  return listText(listEntries(text));
}

// A list as its field shows it, or undefined when it isn't a list of texts.
function shownList(value: unknown): string | undefined {
  if (!Array.isArray(value)) return undefined;
  const entries: string[] = [];
  for (const entry of value as unknown[]) {
    if (typeof entry !== "string") return undefined;
    entries.push(entry);
  }
  return listText(entries);
}

// A value as the field shows it, or undefined when it isn't of the field's kind.
function shownValue(field: FormField, value: unknown): string | boolean | undefined {
  if (field.type === "boolean") return typeof value === "boolean" ? value : undefined;
  if (field.type === "string") return typeof value === "string" ? value : undefined;
  return typeof value === "number" && Number.isFinite(value) ? String(value) : undefined;
}

function initialValue(field: FormField, current: unknown): string | boolean {
  return (
    shownValue(field, current) ??
    shownValue(field, field.default) ??
    (field.type === "boolean" ? false : "")
  );
}

/**
 * The values a form starts with: each field's current value from the bound
 * data where it has one of the right kind, else the schema's default, else
 * empty (unchecked for a checkbox). One that holds a list never starts with its
 * default: an empty list is a value.
 */
export function initialValues(fields: FormFieldModel[], current: unknown): FormValues {
  const values: FormValues = {};
  for (const field of fields) {
    const currentValue =
      typeof current === "object" && current !== null && Object.hasOwn(current, field.name)
        ? (current as Record<string, unknown>)[field.name]
        : undefined;
    values[field.name] =
      field.list === undefined
        ? initialValue(field.schema, currentValue)
        : (shownList(currentValue) ?? "");
  }
  return values;
}

function rangeMessage(field: FormField, noun: string): string {
  if (field.minimum !== undefined && field.maximum !== undefined)
    return `Enter ${noun} from ${String(field.minimum)} to ${String(field.maximum)}.`;
  if (field.minimum !== undefined) return `Enter ${noun} of ${String(field.minimum)} or more.`;
  return `Enter ${noun} of ${String(field.maximum)} or less.`;
}

function numberError(field: FormField, text: string): string | undefined {
  const noun = field.type === "integer" ? "a whole number" : "a number";
  const trimmed = text.trim();
  const value = Number(trimmed);
  if (trimmed === "" || !Number.isFinite(value)) return `Enter ${noun}.`;
  if (field.type === "integer" && !Number.isInteger(value)) return `Enter ${noun}.`;
  if (
    (field.minimum !== undefined && value < field.minimum) ||
    (field.maximum !== undefined && value > field.maximum)
  )
    return rangeMessage(field, noun);

  return undefined;
}

function textError(field: FormField, text: string): string | undefined {
  // JSON Schema counts characters as code points, not UTF-16 units; a
  // string's iterator, which Array.from uses, yields code points.
  const length = Array.from(text).length;
  if (field.minLength !== undefined && length < field.minLength)
    return `Enter at least ${String(field.minLength)} characters.`;
  if (field.maxLength !== undefined && length > field.maxLength)
    return `Enter at most ${String(field.maxLength)} characters.`;
  if (field.enum !== undefined && !field.enum.includes(text)) return "Pick one of the choices.";
  return undefined;
}

/**
 * Checks one field's value against its schema and says what's wrong and how
 * to fix it, or returns undefined when it's valid. An empty optional field is
 * valid. `pattern` is left to the hub, which checks every payload against the
 * full schema: a module's pattern run here could hang the tab on a
 * backtracking regular expression, where the hub's are linear-time.
 */
export function fieldError(field: FormFieldModel, value: string | boolean): string | undefined {
  if (typeof value === "boolean") return undefined;
  if (value.trim() === "") return field.required ? "Enter a value." : undefined;
  if (field.schema.type === "number" || field.schema.type === "integer")
    return numberError(field.schema, value);

  return textError(field.schema, value);
}

/**
 * The payload a valid form submits: numbers as numbers, checkboxes as
 * booleans, and empty optional fields left out. Call it only once every
 * `fieldError` is undefined.
 */
export function formPayload(fields: FormFieldModel[], values: FormValues): Record<string, unknown> {
  const payload: Record<string, unknown> = {};
  for (const field of fields) {
    const value = values[field.name];
    if (typeof value === "boolean") payload[field.name] = value;
    else if (value === undefined || value.trim() === "") continue;
    else if (field.schema.type === "number" || field.schema.type === "integer")
      payload[field.name] = Number(value.trim());
    else payload[field.name] = value;
  }
  return payload;
}

/**
 * The value of a field as a form for stored values sends it: trimmed text, a
 * number, or null for one left empty. A list is one also when it's empty.
 */
function storedValue(field: FormFieldModel, value: string | boolean): unknown {
  if (typeof value === "boolean") return value;
  if (field.list !== undefined) return listEntries(value);
  const trimmed = value.trim();
  if (trimmed === "") return null;
  if (field.schema.type !== "number" && field.schema.type !== "integer") return trimmed;
  const parsed = Number(trimmed);
  // What isn't a number is never sent (`fieldError`), but it's a change.
  return Number.isFinite(parsed) ? parsed : trimmed;
}

/**
 * Whether two values of a field are the same once they're stored: spaces
 * around a text or an entry of a list, or another spelling of a number, make no
 * difference.
 */
export function areStoredAlike(
  field: FormFieldModel,
  first: string | boolean,
  second: string | boolean,
): boolean {
  if (field.list !== undefined) return tidyListText(String(first)) === tidyListText(String(second));
  return storedValue(field, first) === storedValue(field, second);
}

/**
 * What a form for stored values sends: every field whose entry in
 * `typedValues` isn't what's stored, by name. Empty when nothing has changed.
 * Send it only once every `fieldError` is undefined.
 */
export function storedChanges(
  fields: FormFieldModel[],
  typedValues: ReadonlyMap<string, string | boolean>,
  storedValues: FormValues,
): Map<string, unknown> {
  const changes = new Map<string, unknown>();
  for (const field of fields) {
    const typed = typedValues.get(field.name);
    if (typed !== undefined && !areStoredAlike(field, typed, storedValues[field.name] ?? ""))
      changes.set(field.name, storedValue(field, typed));
  }
  return changes;
}
