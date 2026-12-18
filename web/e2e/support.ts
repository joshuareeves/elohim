import AxeBuilder from "@axe-core/playwright";
import { expect, type Page } from "@playwright/test";

/** An error on a page's console; url is the script or the resource it's about. */
export interface ConsoleError {
  text: string;
  url: string;
}

/** What a page did so far: its requests, and any Content Security Policy violation or console error. */
export interface PageWatch {
  requestedUrls: string[];
  contentSecurityPolicyViolations: string[];
  consoleErrors: ConsoleError[];
}

/**
 * Starts recording every request the page makes, every CSP violation and
 * every console error. Call it before the first navigation.
 */
export async function watchPage(page: Page): Promise<PageWatch> {
  const watch: PageWatch = {
    requestedUrls: [],
    contentSecurityPolicyViolations: [],
    consoleErrors: [],
  };
  page.on("request", (request) => watch.requestedUrls.push(request.url()));
  page.on("console", (message) => {
    if (message.type() === "error")
      watch.consoleErrors.push({ text: message.text(), url: message.location().url });
  });
  await page.exposeFunction("reportContentSecurityPolicyViolation", (detail: string) =>
    watch.contentSecurityPolicyViolations.push(detail),
  );
  await page.addInitScript(() => {
    document.addEventListener("securitypolicyviolation", (event) => {
      void (
        window as unknown as {
          reportContentSecurityPolicyViolation: (detail: string) => Promise<void>;
        }
      ).reportContentSecurityPolicyViolation(`${event.violatedDirective} ${event.blockedURI}`);
    });
  });
  return watch;
}

/**
 * Fails if the page, since `watchPage`, requested anything outside the hub's
 * origin, broke the Content Security Policy or logged a console error. Call it
 * at the end of a test, after opening the dialogs, tooltips and menus it covers.
 */
export function expectPageStayedWithinTheHub(watch: PageWatch, hubOrigin: string): void {
  const foreign: string[] = [];
  for (const requested of watch.requestedUrls)
    if (new URL(requested).origin !== hubOrigin) foreign.push(requested);

  expect(foreign).toEqual([]);
  expect(watch.contentSecurityPolicyViolations).toEqual([]);
  expect(watch.consoleErrors).toEqual([]);
}

/** Fails if axe-core finds any violation (contrast, labels, roles, focus) on the page as it is now. */
export async function expectNoAccessibilityViolations(page: Page): Promise<void> {
  const results = await new AxeBuilder({ page }).analyze();
  const summaries: string[] = [];
  for (const violation of results.violations) {
    const targets: string[] = [];
    for (const node of violation.nodes) targets.push(node.target.join(" "));
    summaries.push(`${violation.id}: ${violation.help} (${targets.join("; ")})`);
  }
  expect(summaries).toEqual([]);
}
