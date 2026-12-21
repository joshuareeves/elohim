import { hashKey, type QueryKey } from "@tanstack/vue-query";
import { inject, type InjectionKey, provide } from "vue";

const objectQueryKey: InjectionKey<() => QueryKey> = Symbol("objectQueryKey");

/** Tells the panels of an object's page which query reads the object. Call it in the page's setup. */
export function provideObjectQuery(queryKey: () => QueryKey): void {
  provide(objectQueryKey, queryKey);
}

/**
 * Whether a query is the one that reads the object of the page that the
 * component is on; never on another page. The page reads it before it shows
 * any panel, and says itself when that fails.
 */
export function useIsObjectQuery(): (queryKey: QueryKey) => boolean {
  const objectKey = inject(objectQueryKey, undefined);
  return (queryKey) => objectKey !== undefined && hashKey(objectKey()) === hashKey(queryKey);
}

const pageObjectKey: InjectionKey<() => unknown> = Symbol("pageObject");

/**
 * Tells the panels of an object's page what the object is as last read (its
 * part of the answer), for what they do or offer by its state. Call it in the
 * page's setup.
 */
export function providePageObject(object: () => unknown): void {
  provide(pageObjectKey, object);
}

/** The object of the page that the component is on, as last read; undefined on a page of none, or before it's read. */
export function usePageObject(): () => unknown {
  const object = inject(pageObjectKey, undefined);
  return () => object?.();
}
