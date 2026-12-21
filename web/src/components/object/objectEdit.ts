import {
  inject,
  type InjectionKey,
  onScopeDispose,
  provide,
  shallowRef,
  type ShallowRef,
} from "vue";

/** What's being edited on an object's page, for the page's Save bar and its question before leaving. */
export interface ObjectEdit {
  /** Whether something isn't as the hub has it. */
  isDirty(): boolean;
  /** Why it can't be saved now, as a sentence; undefined if it can. */
  saveBlockedReason(): string | undefined;
  /** Why the last save failed, as a sentence, unless a field says it. */
  saveFailure(): string | undefined;
  save(): void;
  discard(): void;
  /** Whether the hub is at a save. */
  isSaving(): boolean;
  /** What the fields show now, by name: what was typed, or else what's stored. */
  shownValues(): Readonly<Record<string, string | boolean>>;
}

const objectEditKey: InjectionKey<ShallowRef<ObjectEdit | undefined>> = Symbol("objectEdit");

/**
 * Lets a form below register as what the page edits (`registerObjectEdit`).
 * Call it in the setup of the page, which gets the form while there is one.
 */
export function provideObjectEdit(): Readonly<ShallowRef<ObjectEdit | undefined>> {
  const edit = shallowRef<ObjectEdit>();
  provide(objectEditKey, edit);
  return edit;
}

/**
 * What the page edits, for what has to wait until that is saved or discarded.
 * Undefined on a page without a Save bar.
 */
export function useObjectEdit(): Readonly<ShallowRef<ObjectEdit | undefined>> | undefined {
  return inject(objectEditKey, undefined);
}

/**
 * Makes the component's form what its page edits, for as long as the component
 * is there: the page's Save bar saves and discards it. There is one Save bar, so
 * a second form at the same time throws, and so does a page without one.
 */
export function registerObjectEdit(edit: ObjectEdit): void {
  const registered = inject(objectEditKey, undefined);
  if (registered === undefined) throw new Error("no page here has a Save bar for the form");
  if (registered.value !== undefined) throw new Error("the page already has a form to save");
  registered.value = edit;
  onScopeDispose(() => {
    registered.value = undefined;
  });
}
