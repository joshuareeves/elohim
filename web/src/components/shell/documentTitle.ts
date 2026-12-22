import { onScopeDispose, shallowReactive, watchEffect } from "vue";

// As in index.html.
const AppTitle = "Elohim";

type DocumentTitle = () => string | undefined;

/** The titles of all that is there now. The last one shows. */
const documentTitles = shallowReactive<DocumentTitle[]>([]);

watchEffect(
  () => {
    const subject = documentTitles.at(-1)?.();
    document.title = subject === undefined ? AppTitle : `${subject} · ${AppTitle}`;
  },
  { flush: "sync" },
);

/**
 * Names the browser tab after what the page is about ("server1 · Elohim") while
 * the component is there. The app's own name stands alone until `title` gives
 * one, and afterwards. Where another component does it already, as below a
 * `PageCover`, that one's title is back once this one is gone. Call it in setup.
 */
export function useDocumentTitle(title: DocumentTitle): void {
  documentTitles.push(title);
  onScopeDispose(() => {
    documentTitles.splice(documentTitles.lastIndexOf(title), 1);
  });
}
