import {
  inject,
  type InjectionKey,
  onScopeDispose,
  provide,
  shallowRef,
  type ShallowRef,
} from "vue";

/** What an object's page asks before it's left, in place of its question about unsaved changes. */
export interface LeaveQuestion {
  title: string;
  description: string;
  confirmLabel: string;
  cancelLabel: string;
}

/**
 * What a panel holds its object's page to, while it shows something that the
 * page has only once, or is getting it.
 */
export interface PageHold {
  /**
   * The question to ask before the page is left, while leaving loses what
   * shows; otherwise undefined. With `hasUnsavedChanges` it's one question
   * that names those too. False lets the page go without a question, also with
   * unsaved changes, as while its object is deleted.
   */
  leaveQuestion: (hasUnsavedChanges: boolean) => LeaveQuestion | false | undefined;
  /** Why Save waits, while it does; otherwise undefined. */
  saveBlockedReason: () => string | undefined;
}

const pageHoldKey: InjectionKey<ShallowRef<PageHold | undefined>> = Symbol("pageHold");

/**
 * Lets a panel below hold the page (`registerPageHold`). Call it in the setup
 * of the page, which asks the hold's question before it's left and lets Save
 * wait for it. It gives the hold, while a panel registered one.
 */
export function providePageHold(): Readonly<ShallowRef<PageHold | undefined>> {
  const pageHold = shallowRef<PageHold>();
  provide(pageHoldKey, pageHold);
  return pageHold;
}

/**
 * Holds the page to `hold` for as long as the component is there. A page has
 * one hold, so a second throws, and so does a page that doesn't take one.
 */
export function registerPageHold(hold: PageHold): void {
  const registered = inject(pageHoldKey, undefined);
  if (registered === undefined) throw new Error("no page here can be held");
  if (registered.value !== undefined) throw new Error("the page is already held");
  registered.value = hold;
  onScopeDispose(() => {
    registered.value = undefined;
  });
}
