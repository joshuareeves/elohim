import { onBeforeUpdate, onUpdated } from "vue";

/**
 * Keeps the focus on the element that has it while an update reorders the
 * component's rows. Vue moves a row by taking it out of the page and putting it
 * in elsewhere, at which a browser drops the focus, and a list follows every
 * refetch. Call it in the setup of the component that has the keyed rows. The
 * page doesn't scroll to where the row went; a row that is gone takes the focus
 * with it.
 */
export function useFocusThroughMoves(): void {
  let focused: Element | null = null;
  onBeforeUpdate(() => {
    focused = document.activeElement;
  });
  onUpdated(() => {
    if (
      document.activeElement === document.body &&
      focused instanceof HTMLElement &&
      focused.isConnected
    )
      focused.focus({ preventScroll: true });
    focused = null;
  });
}
