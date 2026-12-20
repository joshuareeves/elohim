import { onScopeDispose, watch } from "vue";

// As in index.html.
const AppTitle = "Elohim";

/**
 * Names the browser tab after what the page is about ("server1 · Elohim") while
 * the component is there. The app's own name stands alone until `title` gives
 * one, and afterwards. Call it in setup.
 */
export function useDocumentTitle(title: () => string | undefined): void {
  watch(
    title,
    (subject) => {
      document.title = subject === undefined ? AppTitle : `${subject} · ${AppTitle}`;
    },
    { immediate: true },
  );
  onScopeDispose(() => {
    document.title = AppTitle;
  });
}
