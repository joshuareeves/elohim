import { spawn } from "node:child_process";
import { mkdtemp, rm } from "node:fs/promises";
import { join } from "node:path";
import { createInterface } from "node:readline";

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

/**
 * Runs a hub of the test's own, and gives `use` its origin. For a test that
 * stores something: the other tests share a hub, and some need it empty.
 */
export async function withOwnHub(use: (hubOrigin: string) => Promise<void>): Promise<void> {
  const dataPath = await mkdtemp(join(".e2e", "own-hub-"));
  // Port 0 is any that's free; the hub logs which.
  const hub = spawn(".e2e/elohim-hub", ["--data-dir", dataPath, "--listen", "127.0.0.1:0"], {
    stdio: ["ignore", "pipe", "inherit"],
  });
  // Settles once the hub is gone, or never ran: spawning it failed.
  let spawnFailure: Error | undefined;
  const stopped = new Promise<void>((resolve) => {
    hub.once("exit", () => {
      resolve();
    });
    hub.once("error", (failure) => {
      spawnFailure = failure;
      resolve();
    });
  });
  try {
    let hubOrigin: string | undefined;
    for await (const line of createInterface({ input: hub.stdout })) {
      const startedEntry = /"hub started".*"address":"([^"]+)"/.exec(line);
      if (startedEntry === null) continue;
      hubOrigin = `http://${startedEntry[1] ?? ""}`;
      break;
    }
    if (hubOrigin === undefined)
      throw new Error("the hub stopped before it served anything", { cause: spawnFailure });
    // What it logs from here on is read and dropped, or the pipe would fill up.
    hub.stdout.resume();
    await use(hubOrigin);
  } finally {
    try {
      hub.kill();
      await stopped;
    } finally {
      await rm(dataPath, { recursive: true, force: true });
    }
  }
}
