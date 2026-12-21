import type { components } from "../api/openapi.gen";
import type { FormField } from "../api/screen.gen";
import type { HealthState } from "../components/shared/healthState";
import {
  FieldNamePattern,
  type FormFieldModel,
  formPayload,
  initialValues,
} from "../screens/formModel";
import { ModuleIdPattern } from "../screens/modulePanels";

// What Host → Modules shows of each module, and what its form sends
// (docs/specs/m1/settings-screens.md, AC 8, and "Settled before building tasks
// f and g").

type MachineModuleState = components["schemas"]["MachineModuleState"];

/** A state in words, and the health that its color says. */
export interface ModuleStateText {
  word: string;
  health: HealthState;
}

/**
 * Each state of a module (the API's `MachineModuleState`) in words. A failed
 * module is a warning on its card, without counting for the host's health. Every
 * state the API has is here, so a new one fails the build until it has its words.
 */
export const ModuleStateTexts: Record<MachineModuleState, ModuleStateText> = {
  running: { word: "Running", health: "healthy" },
  pending: { word: "Starting", health: "informational" },
  failed: { word: "Failed", health: "warning" },
  unavailable: { word: "Not reported", health: "warning" },
  disabled: { word: "Disabled", health: "off" },
};

/** One module of a host as the hub lists it (the API's `MachineModule`), read as far as Modules uses it. */
export interface ModuleEntry {
  id: string;
  /** The module's name for people; its ID where the hub has none. */
  title: string;
  version?: string;
  available: boolean;
  availabilityReason?: string;
  /** Whether what the agent said of it is from before now. */
  stale: boolean;
  enabled: boolean;
  /** The stored config. */
  config: Record<string, unknown>;
  /** Absent while the agent doesn't report the module with a valid description. */
  configSchema?: Record<string, unknown>;
  /** One of the API's states, or one of a newer hub's. */
  state: string;
  stateReason?: string;
  /** The validator's text, for the module's author: shown as text only. */
  declarationProblem?: string;
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function asString(value: unknown): string | undefined {
  return typeof value === "string" ? value : undefined;
}

/** A module as the hub gives it, or undefined for anything that isn't one. */
export function readModuleEntry(value: unknown): ModuleEntry | undefined {
  if (!isRecord(value)) return undefined;
  const { id, available, stale, enabled, state } = value;
  if (
    typeof id !== "string" ||
    !ModuleIdPattern.test(id) ||
    typeof available !== "boolean" ||
    typeof stale !== "boolean" ||
    typeof enabled !== "boolean" ||
    typeof state !== "string"
  )
    return undefined;
  const title = asString(value.title);
  return {
    id,
    title: title === undefined || title === "" ? id : title,
    version: asString(value.version),
    available,
    availabilityReason: asString(value.availabilityReason),
    stale,
    enabled,
    config: isRecord(value.config) ? value.config : {},
    configSchema: isRecord(value.configSchema) ? value.configSchema : undefined,
    state,
    stateReason: asString(value.stateReason),
    declarationProblem: asString(value.declarationProblem),
  };
}

/**
 * The modules of a host's list (the API's `modules`), in the order of their IDs,
 * so none moves while someone types in it. What isn't a module, and a second
 * entry with the same ID, are left out.
 */
export function readModuleList(data: unknown): ModuleEntry[] {
  const modules: ModuleEntry[] = [];
  const seenIds = new Set<string>();
  for (const item of Array.isArray(data) ? (data as unknown[]) : []) {
    const entry = readModuleEntry(item);
    if (entry === undefined || seenIds.has(entry.id)) continue;
    seenIds.add(entry.id);
    modules.push(entry);
  }
  modules.sort((first, second) => (first.id < second.id ? -1 : Number(first.id > second.id)));
  return modules;
}

/**
 * How a module's state shows on its card. While the host isn't up, or the hub
 * has the module's state from before (`stale`), an enabled module's is only
 * what its agent said last: grey, never green or a warning.
 */
export function shownModuleState(entry: ModuleEntry, isHostUp: boolean): ModuleStateText {
  if (!Object.hasOwn(ModuleStateTexts, entry.state))
    return { word: "Unknown", health: "informational" };
  const stateText = ModuleStateTexts[entry.state as MachineModuleState];
  if (entry.state === "disabled" || (isHostUp && !entry.stale)) return stateText;
  if (entry.state === "unavailable") return { word: stateText.word, health: "informational" };
  return { word: `Last reported: ${stateText.word.toLowerCase()}`, health: "informational" };
}

/**
 * The form of a module's settings: its fields, none at all, or a schema that the
 * form can't render. `allowsOtherNames` says whether the schema lets the config
 * have names that it has no field for.
 */
export type ConfigForm =
  | { kind: "fields"; fields: FormFieldModel[]; allowsOtherNames: boolean }
  | { kind: "none" }
  | { kind: "unrenderable" };

// The form's own limits (api/screen.schema.json's FormSchema and FormField).
const MaximumFields = 32;
const MaximumTitleLength = 200;
const MaximumDescriptionLength = 500;
const FieldTypes = new Set(["string", "number", "integer", "boolean"]);

// What the SDK refuses in text that is shown (sdk.IsForbiddenTextCharacter):
// control and format characters, line and paragraph separators, and U+FFFD.
const HiddenCharacter = /[\p{Cc}\p{Cf}\p{Zl}\p{Zp}\uFFFD]/u;

/** A module's text if it can be shown as a label: not empty, not too long, nothing hidden in it. */
function showableText(value: unknown, maximumLength: number): string | undefined {
  if (typeof value !== "string" || value.trim() === "" || HiddenCharacter.test(value))
    return undefined;
  return Array.from(value).length <= maximumLength ? value : undefined;
}

function asCount(value: unknown): number | undefined {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 0 ? value : undefined;
}

function asBound(value: unknown): number | undefined {
  return typeof value === "number" && Number.isFinite(value) ? value : undefined;
}

/**
 * A string field's choices, once each, if they're all text that can be shown, as
 * a title: any other `enum` is only the hub's to check.
 */
function choicesOf(value: unknown): FormField["enum"] {
  if (!Array.isArray(value)) return undefined;
  const choices = new Set<string>();
  for (const choice of value as unknown[]) {
    const shownChoice = showableText(choice, MaximumTitleLength);
    if (shownChoice === undefined) return undefined;
    choices.add(shownChoice);
  }
  const [firstChoice, ...otherChoices] = choices;
  return firstChoice === undefined ? undefined : [firstChoice, ...otherChoices];
}

/**
 * One property of a module's config schema as a form field, or undefined for
 * one that the form can't render: nested, a list, or without one type it has.
 * Keywords that only check (`pattern`, `const`...) are the hub's to report. A
 * title that can't be shown gives way to the field's name, and a default text
 * that can't be is left out.
 */
function formFieldOf(name: string, property: unknown): FormField | undefined {
  if (!isRecord(property)) return undefined;
  const { type } = property;
  if (typeof type !== "string" || !FieldTypes.has(type)) return undefined;
  const field: FormField = {
    type: type as FormField["type"],
    title: showableText(property.title, MaximumTitleLength) ?? name,
  };
  const description = showableText(property.description, MaximumDescriptionLength);
  if (description !== undefined) field.description = description;
  const { default: defaultValue } = property;
  if (typeof defaultValue === "number" || typeof defaultValue === "boolean")
    field.default = defaultValue;
  const defaultText = showableText(defaultValue, MaximumTitleLength);
  if (defaultText !== undefined) field.default = defaultText;
  const choices = type === "string" ? choicesOf(property.enum) : undefined;
  if (choices !== undefined) field.enum = choices;
  const minLength = asCount(property.minLength);
  if (minLength !== undefined) field.minLength = minLength;
  const maxLength = asCount(property.maxLength);
  if (maxLength !== undefined) field.maxLength = maxLength;
  const minimum = asBound(property.minimum);
  if (minimum !== undefined) field.minimum = minimum;
  const maximum = asBound(property.maximum);
  if (maximum !== undefined) field.maximum = maximum;
  return field;
}

/**
 * The form for a module's config schema (docs/specs/m1/settings-screens.md, "A
 * schema that the form can't render"): a field for each property, or nothing
 * for a schema without any. One that's nested, has a list or a value without a
 * type, over 32 fields, or a name outside the form's can't be a form.
 */
export function configForm(schema: Record<string, unknown>): ConfigForm {
  if (schema.type !== "object") return { kind: "unrenderable" };
  if (schema.properties === undefined) return { kind: "none" };
  if (!isRecord(schema.properties)) return { kind: "unrenderable" };
  const properties = Object.entries(schema.properties);
  if (properties.length === 0) return { kind: "none" };
  if (properties.length > MaximumFields) return { kind: "unrenderable" };
  const requiredNames = new Set<unknown>(Array.isArray(schema.required) ? schema.required : []);
  const fields: FormFieldModel[] = [];
  for (const [name, property] of properties) {
    const field = FieldNamePattern.test(name) ? formFieldOf(name, property) : undefined;
    if (field === undefined) return { kind: "unrenderable" };
    fields.push({ name, schema: field, required: requiredNames.has(name) });
  }
  return { kind: "fields", fields, allowsOtherNames: schema.additionalProperties !== false };
}

/**
 * The whole config that a save sends (docs/specs/m1/settings-screens.md, "What a
 * save sends"): the stored one with `changes` (`storedChanges`, where null
 * empties an optional field), and each required field that has no stored value
 * as the form shows it, without names that the schema doesn't allow any more.
 * A config without a form to change it is sent as it's stored.
 */
export function wholeConfig(
  form: ConfigForm,
  storedConfig: Record<string, unknown>,
  changes: ReadonlyMap<string, unknown>,
): Record<string, unknown> {
  if (form.kind !== "fields") return storedConfig;
  const fieldNames = new Set<string>();
  for (const field of form.fields) fieldNames.add(field.name);
  // A map, and an object only at the end: a name such as __proto__ stays a name.
  const config = new Map<string, unknown>();
  for (const [name, value] of Object.entries(storedConfig))
    if (form.allowsOtherNames || fieldNames.has(name)) config.set(name, value);

  const unfilledFields: FormFieldModel[] = [];
  for (const field of form.fields) {
    if (changes.has(field.name)) {
      const changedValue = changes.get(field.name);
      if (changedValue === null) config.delete(field.name);
      else config.set(field.name, changedValue);
    } else if (field.required && !config.has(field.name)) unfilledFields.push(field);
  }
  const filledIn = formPayload(unfilledFields, initialValues(unfilledFields, {}));
  for (const [name, value] of Object.entries(filledIn)) config.set(name, value);

  return Object.fromEntries(config);
}

/** Whether two configs have the same names with the same values, as `wholeConfig` makes them from one stored config. */
export function isSameConfig(
  first: Record<string, unknown>,
  second: Record<string, unknown>,
): boolean {
  const firstNames = Object.keys(first);
  if (firstNames.length !== Object.keys(second).length) return false;
  for (const name of firstNames)
    if (!Object.hasOwn(second, name) || !Object.is(first[name], second[name])) return false;

  return true;
}

const ConfigPointer = "/config";

/**
 * The hub's details about a module's change with the pointers into the config
 * as pointers into its form (`placeRefusal`): /config/note is the field note,
 * and /config itself the config as a whole. Others stay as they are.
 */
export function configFieldDetails(fieldDetails: ReadonlyMap<string, string>): Map<string, string> {
  const details = new Map<string, string>();
  for (const [pointer, detail] of fieldDetails) {
    let formPointer = pointer;
    if (pointer === ConfigPointer) formPointer = "";
    else if (pointer.startsWith(`${ConfigPointer}/`))
      formPointer = pointer.slice(ConfigPointer.length);
    const earlierDetail = details.get(formPointer);
    details.set(formPointer, earlierDetail === undefined ? detail : `${earlierDetail} ${detail}`);
  }
  return details;
}
