<script setup lang="ts">
import { useQueryClient } from "@tanstack/vue-query";
import { computed, nextTick, reactive, watch } from "vue";
import { useRoute } from "vue-router";

import type { Panel } from "../../api/screen.gen";
import {
  emptyDraft,
  type ModuleCardModel,
  moduleCardModel,
  type ModuleDraft,
  unfilledNames,
  type WriteKind,
} from "../../hosts/moduleDrafts";
import {
  configFieldDetails,
  isSameConfig,
  type ModuleEntry,
  readModuleEntry,
  readModuleList,
  wholeConfig,
} from "../../hosts/moduleSettings";
import { resolveBinding } from "../../screens/bindings";
import {
  type ModuleChange,
  PanelLoadError,
  RefusedFieldsError,
  useScreenDataSources,
} from "../../screens/dataSources";
import { placeModuleRefusal } from "../../screens/fieldRefusals";
import { areStoredAlike, type FormFieldModel, initialValues } from "../../screens/formModel";
import { type OperationAnswer, operationKey } from "../../screens/operationQueries";
import { readShownAgain } from "../../screens/operationSaves";
import { resolvePointer } from "../../screens/pointer";
import { useRoleReason } from "../../session/permissions";
import { registerObjectEdit } from "../object/objectEdit";
import { usePageObject } from "../screen/screenObject";
import ModuleCard from "./ModuleCard.vue";

/**
 * Host → Modules (internal; docs/specs/m1/settings-screens.md, AC 8): a card for
 * each module that the hub lists for the host (`data`, the API's `modules`), in
 * the order of their IDs. The switch and Retry act at once; a module's settings
 * wait for the page's Save bar, and one module's are edited at a time, so a save
 * is one request: while one card has unsaved changes, the fields of the others
 * wait. Each module has one write at a time. Its answer takes the place of the
 * module's entry in the list, which is then read again, as is everything shown;
 * after a failure too. A card with unsaved changes stays, with the schema it was
 * edited with, when its module leaves the list or loses its settings. While the
 * host isn't up, only turning a module off goes to the hub. An answer never
 * moves the focus from where the user has gone since, nor changes what was typed
 * since. A write goes through also once the section or the page is left, and its
 * failure is dropped then.
 */
const properties = defineProps<{
  panel: Panel & { type: "hostModules" };
  data: unknown;
  screenId: string;
}>();

const route = useRoute();
const sources = useScreenDataSources();
const queryClient = useQueryClient();

const listRequest = computed(() => {
  const resolved = resolveBinding(properties.panel, route.params);
  return resolved.kind === "api" ? resolved.request : undefined;
});

const pageObject = usePageObject();
/** Whether the page's host is up, as last read; on a page that hasn't read it, as if it were. */
const isHostUp = computed(() => {
  const state = resolvePointer(pageObject(), "/state");
  return state === undefined || state === "up";
});

/** What was typed in each module's form, by module ID. */
const drafts = reactive(new Map<string, ModuleDraft>());
/** The write under way for each module, by module ID: one at a time. */
const writes = reactive(new Map<string, WriteKind>());

/** Why a switch or Retry failed; what the hub refused at fields is in the module's draft. */
interface ActionFailure {
  writeKind: Exclude<WriteKind, "save">;
  text: string;
  /** Whether the hub refused the settings: once others are stored, that isn't about them. */
  isAboutSettings: boolean;
}
/** Why turning a module on or off didn't take, by module ID, until the list shows what was asked for. */
const switchFailures = reactive(new Map<string, ActionFailure>());
/** Why the last Retry failed, by module ID, while the module is still failed. */
const retryFailures = reactive(new Map<string, ActionFailure>());

const listedModules = computed(() => readModuleList(properties.data));

/** A module as the hub lists it now, or undefined for one that it doesn't. */
function listedEntryOf(moduleId: string): ModuleEntry | undefined {
  for (const entry of listedModules.value) if (entry.id === moduleId) return entry;
  return undefined;
}

const cards = computed(() => {
  const listedIds = new Set<string>();
  const shownCards: ModuleCardModel[] = [];
  for (const entry of listedModules.value) {
    listedIds.add(entry.id);
    const card = moduleCardModel(entry, drafts.get(entry.id));
    if (card !== undefined) shownCards.push(card);
  }
  let hasKept = false;
  for (const [id, draft] of drafts) {
    if (listedIds.has(id)) continue;
    const card = moduleCardModel(undefined, draft);
    if (card === undefined) continue;
    shownCards.push(card);
    hasKept = true;
  }
  if (hasKept) shownCards.sort((first, second) => (first.entry.id < second.entry.id ? -1 : 1));
  return shownCards;
});

/** The card with unsaved changes, which the page's Save bar saves; there's one at most. */
const dirtyCard = computed(() => {
  for (const card of cards.value) if (card.isDirty) return card;
  return undefined;
});

function draftOf(moduleId: string): ModuleDraft {
  const existingDraft = drafts.get(moduleId);
  if (existingDraft !== undefined) return existingDraft;
  const draft = reactive(emptyDraft());
  drafts.set(moduleId, draft);
  return draft;
}

watch(listedModules, (modules, modulesBefore) => {
  const earlierById = new Map<string, ModuleEntry>();
  for (const entry of modulesBefore) earlierById.set(entry.id, entry);
  const listedIds = new Set<string>();
  for (const entry of modules) {
    listedIds.add(entry.id);
    dropAnsweredFailures(entry.id, entry);
    const earlierEntry = earlierById.get(entry.id);
    if (earlierEntry === undefined) continue;
    dropRefusalsOfOldSettings(entry, earlierEntry);
    followStoredValues(entry, earlierEntry);
  }
  // An untouched card goes with its module, and so does what it had.
  for (const [id, draft] of drafts)
    if (!listedIds.has(id) && moduleCardModel(undefined, draft) === undefined) drafts.delete(id);
  for (const id of switchFailures.keys()) if (!listedIds.has(id)) dropFailure(switchFailures, id);
  for (const id of retryFailures.keys()) if (!listedIds.has(id)) dropFailure(retryFailures, id);
});

function dropRefusals(draft: ModuleDraft, writeKind: WriteKind) {
  for (const [name, refusal] of draft.refusals)
    if (refusal.writeKind === writeKind) draft.refusals.delete(name);
}

/** Drops why a switch or Retry failed, with what it put at fields, and nothing that a save did. */
function dropFailure(failures: Map<string, ActionFailure>, moduleId: string) {
  const failure = failures.get(moduleId);
  if (failure === undefined) return;
  failures.delete(moduleId);
  const draft = drafts.get(moduleId);
  if (draft !== undefined) dropRefusals(draft, failure.writeKind);
}

/** Drops the failures of a module that the list, where it's `entry`, shows as it was asked to be, or not at all. */
function dropAnsweredFailures(moduleId: string, entry: ModuleEntry | undefined) {
  const switchFailure = switchFailures.get(moduleId);
  if (entry === undefined || (switchFailure?.writeKind === "on") === entry.enabled)
    dropFailure(switchFailures, moduleId);
  if (entry?.state !== "failed") dropFailure(retryFailures, moduleId);
}

/**
 * Drops what the hub refused of a switch's or Retry's settings once others are
 * stored: at each field whose stored value changed, and the failure itself when
 * it has nothing at any field any more. What a save put at fields stays.
 */
function dropRefusalsOfOldSettings(entry: ModuleEntry, earlierEntry: ModuleEntry) {
  if (isSameConfig(entry.config, earlierEntry.config)) return;
  const draft = drafts.get(entry.id);
  const kindsAtFields = new Set<WriteKind>();
  for (const [name, { writeKind }] of draft?.refusals ?? []) {
    if (writeKind === "save") continue;
    if (Object.is(entry.config[name], earlierEntry.config[name])) kindsAtFields.add(writeKind);
    else draft?.refusals.delete(name);
  }
  for (const failures of [switchFailures, retryFailures]) {
    const failure = failures.get(entry.id);
    if (failure?.isAboutSettings === true && !kindsAtFields.has(failure.writeKind))
      failures.delete(entry.id);
  }
}

// What the hub refused of a save goes from the fields once nothing of the card is
// unsaved, as on Discard: another tab may have stored the same.
watch(
  () => dirtyCard.value?.entry.id,
  (_, moduleIdBefore) => {
    const draft = moduleIdBefore === undefined ? undefined : drafts.get(moduleIdBefore);
    if (draft !== undefined) dropRefusals(draft, "save");
  },
);

/**
 * What was never a change, such as a space after the text, goes when the hub's
 * value changes, and the field follows the hub again; so does what was typed
 * once the hub had the same. Not while saving, as with any stored form.
 */
function followStoredValues(entry: ModuleEntry, earlierEntry: ModuleEntry) {
  const draft = drafts.get(entry.id);
  const card = moduleCardModel(entry, draft);
  if (draft === undefined || draft.isSaving || card === undefined) return;
  const earlierValues = initialValues(card.fields, earlierEntry.config);
  for (const field of card.fields) {
    const typedValue = draft.typedValues.get(field.name);
    const earlierValue = earlierValues[field.name] ?? "";
    if (typedValue === undefined || (card.storedValues[field.name] ?? "") === earlierValue)
      continue;
    if (areStoredAlike(field, typedValue, earlierValue)) draft.typedValues.delete(field.name);
  }
}

const WritingTexts: Record<WriteKind, string> = {
  on: "Turning it on…",
  off: "Turning it off…",
  retry: "Retrying it…",
  save: "Saving its settings…",
};
const HostNotUpReason = "The host isn't up.";
// Retry needs it too: it stores the module's settings again.
const roleReason = useRoleReason("manageMachines");

/** Why a card's fields wait: another card has unsaved changes. Not said of fields that the user's role disables. */
function fieldsWaitReason(card: ModuleCardModel): string | undefined {
  if (roleReason.value !== undefined) return undefined;
  const changedCard = dirtyCard.value;
  if (changedCard === undefined || changedCard.entry.id === card.entry.id) return undefined;
  // By its ID: its title is its own agent's text, and this is another module's card.
  return `Save or discard the changes to the module ${changedCard.entry.id} first.`;
}

function switchDisabledReason(card: ModuleCardModel): string | undefined {
  if (roleReason.value !== undefined) return roleReason.value;
  const { entry } = card;
  const writeKind = writes.get(entry.id);
  if (writeKind !== undefined) return WritingTexts[writeKind];
  if (card.isUnlisted) return "The hub doesn't list this module now.";
  // Turning off works in any state of the host and the module.
  if (entry.enabled) return undefined;
  if (!isHostUp.value) return HostNotUpReason;
  if (card.isDirty) return "Save or discard the changes to its settings first.";
  if (entry.configSchema === undefined) return "The host's agent doesn't report this module now.";
  return entry.available ? undefined : "The module can't run on this host.";
}

function retryDisabledReason(card: ModuleCardModel): string | undefined {
  if (roleReason.value !== undefined) return roleReason.value;
  const writeKind = writes.get(card.entry.id);
  if (writeKind !== undefined) return WritingTexts[writeKind];
  if (!isHostUp.value) return HostNotUpReason;
  return card.isDirty ? "Saving its settings retries it: save or discard them first." : undefined;
}

const saveBlockedReason = computed(() => {
  if (roleReason.value !== undefined) return roleReason.value;
  const card = dirtyCard.value;
  if (card === undefined) return undefined;
  const writeKind = writes.get(card.entry.id);
  if (writeKind !== undefined) return writeKind === "save" ? "Saving…" : WritingTexts[writeKind];
  if (card.isUnlisted) return "The hub doesn't list this module now.";
  if (card.isSchemaGone) return "The hub doesn't list this module's settings now.";
  if (!isHostUp.value) return HostNotUpReason;
  if (card.ownErrors.size > 0) return "Fix the highlighted fields first.";
  const names = unfilledNames(card);
  if (names.length === 0) return undefined;
  const lastName = names.at(-1) ?? "";
  const listedNames =
    names.length === 1 ? lastName : `${names.slice(0, -1).join(", ")} and ${lastName}`;
  return `Fill in ${listedNames} in the settings of the module ${card.entry.id} first.`;
});

/**
 * Sends one change of a module, and puts the hub's answer in the place of the
 * module's entry, never adding one. Then everything shown is read again, also
 * after a failure: the page isn't as the hub has it, or the change went
 * through and only its answer got lost.
 */
async function write(moduleId: string, kind: WriteKind, change: ModuleChange): Promise<void> {
  const machineId = listRequest.value?.parameters.id;
  const request = listRequest.value;
  if (machineId === undefined || request === undefined)
    throw new Error("the page's address names no host to change");
  writes.set(moduleId, kind);
  try {
    const answer = readModuleEntry(await sources.saveMachineModule(machineId, moduleId, change));
    if (answer !== undefined)
      replaceEntry(operationKey(properties.screenId, request), answer.id, answer);
  } finally {
    writes.delete(moduleId);
    // At once: it gives up a read that began before, which would put the old entry back.
    void readShownAgain(queryClient);
  }
}

function replaceEntry(queryKey: readonly unknown[], moduleId: string, answer: ModuleEntry) {
  queryClient.setQueryData<OperationAnswer>(queryKey, (current) => {
    const modules = resolvePointer(current?.data, "/modules");
    if (current === undefined || !Array.isArray(modules)) return current;
    const modulesNow: unknown[] = [];
    for (const item of modules as unknown[])
      modulesNow.push(readModuleEntry(item)?.id === moduleId ? answer : item);
    return { data: { ...(current.data as object), modules: modulesNow } };
  });
}

/**
 * Puts what the hub refused of the config at its fields, where nothing was
 * typed since it was sent. A switch or Retry sent what was stored, so its
 * refusal isn't put at a field that has another stored value by now either.
 * Says what the hub said about no field, if anything.
 */
function placeConfigRefusal(
  card: ModuleCardModel,
  { fieldDetails }: RefusedFieldsError,
  sentValues: ReadonlyMap<string, string | boolean>,
  writeKind: WriteKind,
): string | undefined {
  const draft = draftOf(card.entry.id);
  const configNow = listedEntryOf(card.entry.id)?.config ?? {};
  const fieldNames: string[] = [];
  for (const field of card.fields) fieldNames.push(field.name);
  const { atFields, elsewhere } = placeModuleRefusal(configFieldDetails(fieldDetails), fieldNames);
  for (const [name, detail] of atFields) {
    if (draft.typedValues.get(name) !== sentValues.get(name)) continue;
    if (writeKind !== "save" && !Object.is(configNow[name], card.entry.config[name])) continue;
    draft.refusals.set(name, { detail, writeKind });
  }
  return elsewhere.length === 0 ? undefined : elsewhere.join(" ");
}

/** Why a write failed, as a sentence, when it isn't what the hub refused of the settings. */
function plainFailureText(failure: unknown): string {
  if (failure instanceof PanelLoadError) return failure.message;
  // Not the hub's answer: a bug, for the console.
  console.error(failure);
  return "Something went wrong.";
}

const FailedActionTexts: Record<ActionFailure["writeKind"], string> = {
  on: "Couldn't turn on the module.",
  off: "Couldn't turn off the module.",
  retry: "Couldn't retry it.",
};

/** Why a switch or Retry failed; the refused settings go to their fields. */
function actionFailure(
  card: ModuleCardModel,
  writeKind: ActionFailure["writeKind"],
  failure: unknown,
  sentValues: ReadonlyMap<string, string | boolean>,
): ActionFailure {
  const isAboutSettings = failure instanceof RefusedFieldsError;
  let reason: string;
  if (isAboutSettings) {
    const elsewhereText = placeConfigRefusal(card, failure, sentValues, writeKind);
    reason = `The hub refused its settings${elsewhereText === undefined ? "." : `: ${elsewhereText}`}`;
  } else reason = plainFailureText(failure);
  return { writeKind, text: `${FailedActionTexts[writeKind]} ${reason}`, isAboutSettings };
}

/** What a failed switch or Retry says beside it, and that the fields say more while one does. */
function shownFailure(
  card: ModuleCardModel,
  failure: ActionFailure | undefined,
): string | undefined {
  if (failure === undefined) return undefined;
  const refusals = drafts.get(card.entry.id)?.refusals;
  for (const field of card.fields) {
    if (refusals?.get(field.name)?.writeKind === failure.writeKind)
      return `${failure.text} The fields say what's wrong.`;
  }
  return failure.text;
}

/** The config to send beside turning on or Retry, if it isn't what's stored (`wholeConfig`). */
function configToSend(card: ModuleCardModel): Record<string, unknown> | undefined {
  const { form, entry } = card;
  if (form === undefined) return undefined;
  const config = wholeConfig(form, entry.config, new Map());
  return isSameConfig(config, entry.config) ? undefined : config;
}

async function switchModule(card: ModuleCardModel, isOn: boolean) {
  if (switchDisabledReason(card) !== undefined) return;
  const moduleId = card.entry.id;
  dropFailure(switchFailures, moduleId);
  const config = isOn ? configToSend(card) : undefined;
  const change: ModuleChange = config === undefined ? { enabled: isOn } : { enabled: isOn, config };
  const sentValues = new Map(drafts.get(moduleId)?.typedValues);
  const writeKind = isOn ? "on" : "off";
  try {
    await write(moduleId, writeKind, change);
  } catch (switchError) {
    switchFailures.set(moduleId, actionFailure(card, writeKind, switchError, sentValues));
    dropAnsweredFailures(moduleId, listedEntryOf(moduleId));
  }
}

async function retry(card: ModuleCardModel) {
  if (retryDisabledReason(card) !== undefined) return;
  const moduleId = card.entry.id;
  dropFailure(retryFailures, moduleId);
  const config = configToSend(card);
  const sentValues = new Map(drafts.get(moduleId)?.typedValues);
  try {
    await write(moduleId, "retry", config === undefined ? {} : { config });
  } catch (retryError) {
    retryFailures.set(moduleId, actionFailure(card, "retry", retryError, sentValues));
    dropAnsweredFailures(moduleId, listedEntryOf(moduleId));
  }
}

function update(card: ModuleCardModel, field: FormFieldModel, value: string | boolean) {
  const draft = draftOf(card.entry.id);
  // The schema the changes are made against, which the card keeps until they're saved or discarded.
  if (!card.isDirty) draft.editedEntry = card.entry;
  // While saving, what's stored is about to change: what was stored before can
  // be a change by then.
  if (!draft.isSaving && value === card.storedValues[field.name])
    draft.typedValues.delete(field.name);
  else draft.typedValues.set(field.name, value);
  draft.refusals.delete(field.name);
  draft.saveFailure = undefined;
}

function discard() {
  const card = dirtyCard.value;
  if (card === undefined) return;
  const draft = draftOf(card.entry.id);
  draft.isSaveDiscarded = draft.isSaving;
  draft.typedValues.clear();
  draft.refusals.clear();
  draft.saveFailure = undefined;
  draft.editedEntry = undefined;
}

const cardViews = new Map<string, { focusFirstError: () => void }>();

/**
 * Unless the user has gone on to something else since Save: it takes the focus
 * only from the page's `SaveBar`, which marks itself with `data-save-bar`.
 */
async function focusFirstError(moduleId: string) {
  if (!(document.activeElement?.closest("[data-save-bar]") instanceof HTMLElement)) return;
  await nextTick();
  cardViews.get(moduleId)?.focusFirstError();
}

/** Says why a save failed, unless what it sent was discarded meanwhile. */
async function showSaveFailure(
  card: ModuleCardModel,
  draft: ModuleDraft,
  failure: unknown,
  sentValues: ReadonlyMap<string, string | boolean>,
) {
  if (draft.isSaveDiscarded) {
    if (!(failure instanceof PanelLoadError)) console.error(failure);
    return;
  }
  if (!(failure instanceof RefusedFieldsError)) {
    draft.saveFailure = plainFailureText(failure);
    return;
  }
  const elsewhereText = placeConfigRefusal(card, failure, sentValues, "save");
  if (elsewhereText !== undefined)
    draft.saveFailure = `The hub refused its settings: ${elsewhereText}`;
  await focusFirstError(card.entry.id);
}

async function save() {
  const card = dirtyCard.value;
  if (card === undefined || saveBlockedReason.value !== undefined || card.form === undefined)
    return;
  const moduleId = card.entry.id;
  const draft = draftOf(moduleId);
  draft.isSaving = true;
  draft.isSaveDiscarded = false;
  draft.saveFailure = undefined;
  draft.refusals.clear();
  const sentValues = new Map(draft.typedValues);
  const config = wholeConfig(card.form, card.entry.config, card.changes);
  try {
    await write(moduleId, "save", { config });
    // What was typed while the hub was at it is the next change.
    for (const [name, value] of sentValues)
      if (draft.typedValues.get(name) === value) draft.typedValues.delete(name);
    if (draft.typedValues.size === 0) draft.editedEntry = undefined;
  } catch (saveError) {
    await showSaveFailure(card, draft, saveError, sentValues);
  } finally {
    draft.isSaving = false;
  }
}

registerObjectEdit({
  isDirty: () => dirtyCard.value !== undefined,
  saveBlockedReason: () => saveBlockedReason.value,
  saveFailure: () => {
    const card = dirtyCard.value;
    return card === undefined ? undefined : drafts.get(card.entry.id)?.saveFailure;
  },
  save: () => void save(),
  discard,
  isSaving: () => {
    for (const kind of writes.values()) if (kind === "save") return true;
    return false;
  },
  shownValues: () => dirtyCard.value?.shownValues ?? {},
});

/** Where a card's switch shows: what was asked for, while the hub is at it, else what's stored. */
function switchPosition({ entry }: ModuleCardModel): boolean {
  const writeKind = writes.get(entry.id);
  if (writeKind === "on" || writeKind === "off") return writeKind === "on";
  return entry.enabled;
}

function rememberView(moduleId: string, view: unknown) {
  if (view === null) cardViews.delete(moduleId);
  else cardViews.set(moduleId, view as { focusFirstError: () => void });
}
</script>

<template>
  <div class="flex flex-col gap-3" data-host-modules>
    <p v-if="!isHostUp && cards.length > 0" class="text-text-2">
      The host isn't up, so this is what its agent said last.
    </p>
    <p v-if="cards.length === 0" class="rounded-card border border-border bg-card p-4 text-text-2">
      <template v-if="isHostUp"
        >This host's agent offers no modules. The diagnostics module is offered in
        <RouterLink
          to="/settings?section=developer-mode"
          class="text-link underline hover:text-link-hover"
          >developer mode</RouterLink
        >.</template
      >
      <template v-else>The host isn't up, and its agent hasn't said which modules it has.</template>
    </p>
    <ModuleCard
      v-for="card in cards"
      :key="card.entry.id"
      :ref="(view) => rememberView(card.entry.id, view)"
      :card="card"
      :is-host-up="isHostUp"
      :fields-disabled-reason="roleReason"
      :fields-wait-reason="fieldsWaitReason(card)"
      :is-switch-on="switchPosition(card)"
      :switch-disabled-reason="switchDisabledReason(card)"
      :switch-failure="shownFailure(card, switchFailures.get(card.entry.id))"
      :retry-disabled-reason="retryDisabledReason(card)"
      :retry-failure="shownFailure(card, retryFailures.get(card.entry.id))"
      @update="(field, value) => update(card, field, value)"
      @switch="(isOn) => switchModule(card, isOn)"
      @retry="retry(card)"
    />
  </div>
</template>
