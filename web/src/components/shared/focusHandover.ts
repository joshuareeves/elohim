import { nextTick, watch } from "vue";

/**
 * Hands the focus on when what has it goes away, such as a notice whose Retry
 * was pressed. A browser leaves it nowhere then, and the next Tab starts at the
 * top of the page. Call it in the setup of the component that takes the thing
 * out: `isShown` says whether it's there, `hasFocus` whether the focus is in it
 * (asked just before it goes), and `focusNext` focuses what comes next. Where
 * something else has taken the focus by then, it's left alone.
 */
export function useFocusHandover(
  isShown: () => boolean,
  hasFocus: () => boolean,
  focusNext: () => void,
): void {
  watch(isShown, async (shown) => {
    if (shown || !hasFocus()) return;
    await nextTick();
    if (document.activeElement === document.body) focusNext();
  });
}
