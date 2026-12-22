/** By then a page is there, or is so slow that the user has gone on without it. */
const GiveUpMilliseconds = 10_000;

/**
 * Gives the page's heading in `main` the focus once it's there, for a page that
 * takes the place of another whose focus went with it. A page may replace its
 * heading as it loads, which then gets the focus too, until the user does
 * something, or for 10 seconds. What has the focus by itself keeps it. Returns
 * the function that ends it sooner.
 */
export function focusHeading(main: HTMLElement): () => void {
  const endController = new AbortController();
  const { signal } = endController;
  const end = () => {
    endController.abort();
  };
  const focusNow = () => {
    if (document.activeElement === document.body) main.querySelector("h1")?.focus();
  };
  const observer = new MutationObserver(focusNow);
  const timer = setTimeout(end, GiveUpMilliseconds);
  signal.addEventListener("abort", () => {
    observer.disconnect();
    clearTimeout(timer);
  });
  window.addEventListener("keydown", end, { signal, capture: true });
  window.addEventListener("pointerdown", end, { signal, capture: true });
  observer.observe(main, { childList: true, subtree: true });
  focusNow();
  return end;
}
