import { type ChildProcess, spawn } from "node:child_process";
import { mkdtemp, rm } from "node:fs/promises";
import { createServer } from "node:net";
import { join } from "node:path";
import { createInterface } from "node:readline";

import AxeBuilder from "@axe-core/playwright";
import { expect, type Locator, type Page } from "@playwright/test";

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

/** How many of a program's last lines of output a failure shows. */
const TailLineCount = 100;

/** How long a program gets to log that it's ready, and to stop after SIGTERM, before it's killed. */
const StartLimitMilliseconds = 30_000;
const StopLimitMilliseconds = 15_000;

/** How a program ended: cleanly with exit code 0, or else how. */
interface Ending {
  isClean: boolean;
  description: string;
}

/** A program that a test started. */
interface StartedProgram {
  path: string;
  program: ChildProcess;
  /** Its last lines on standard output. */
  tail: string[];
  /** Settles once it's gone, or never ran. */
  ended: Promise<Ending>;
}

/**
 * Starts the program at `path` with only `environment` as its environment,
 * not the test runner's: whatever ELOHIM_* variable the shell that runs the
 * tests has set can't change the program. Waits until it logs `readyMessage`
 * (each program logs JSON lines on standard output), and returns it with that
 * line. Its last lines are kept for a failure to show; neither program logs a
 * token. If it doesn't log the message within the limit, it's killed and the
 * error has its last lines.
 */
async function startProgram(
  path: string,
  programArguments: string[],
  environment: [name: string, value: string][],
  readyMessage: string,
): Promise<StartedProgram & { readyLine: string }> {
  const program = spawn(path, programArguments, {
    env: Object.fromEntries(environment),
    stdio: ["ignore", "pipe", "inherit"],
  });
  const ended = new Promise<Ending>((resolve) => {
    program.once("exit", (code, signal) => {
      const description = signal === null ? `exit code ${String(code)}` : `signal ${signal}`;
      resolve({ isClean: code === 0, description });
    });
    program.once("error", (failure) => {
      resolve({ isClean: false, description: `no start: ${failure.message}` });
    });
  });
  const started: StartedProgram = { path, program, tail: [], ended };
  const readyLine = new Promise<string | undefined>((resolve) => {
    const lines = createInterface({ input: program.stdout });
    lines.on("line", (line) => {
      started.tail.push(line);
      if (started.tail.length > TailLineCount) started.tail.shift();
      if (line.includes(`"msg":"${readyMessage}"`)) resolve(line);
    });
    lines.once("close", () => {
      resolve(undefined);
    });
    setTimeout(() => {
      resolve(undefined);
    }, StartLimitMilliseconds).unref();
  });
  const line = await readyLine;
  if (line !== undefined) return { ...started, readyLine: line };
  const ending = await stopWithin(started);
  throw new Error(
    `${path} didn't log "${readyMessage}" (${ending.description}). Its last lines:\n${started.tail.join("\n")}`,
  );
}

/**
 * Stops a program with SIGTERM, by its process ID, and kills it if it isn't
 * gone within the limit. Returns how it ended.
 */
async function stopWithin({ program, ended }: StartedProgram): Promise<Ending> {
  program.kill("SIGTERM");
  const killer = setTimeout(() => {
    program.kill("SIGKILL");
  }, StopLimitMilliseconds);
  try {
    return await ended;
  } finally {
    clearTimeout(killer);
  }
}

/** Stops a program that a test started, and fails unless it ended cleanly: exit code 0. */
async function stopProgram(started: StartedProgram): Promise<void> {
  const ending = await stopWithin(started);
  if (!ending.isClean) {
    throw new Error(
      `${started.path} ended with ${ending.description}. Its last lines:\n${started.tail.join("\n")}`,
    );
  }
}

/**
 * Runs `use`, then stops `started` however `use` ended. A failure of `use`
 * is the test's; the program's own, if it has one too, goes to standard error.
 */
async function useThenStop(started: StartedProgram, use: () => Promise<void>): Promise<void> {
  try {
    await use();
  } catch (useFailure) {
    try {
      await stopProgram(started);
    } catch (stopFailure) {
      process.stderr.write(`${String(stopFailure)}\n`);
    }
    throw useFailure;
  }
  await stopProgram(started);
}

/**
 * The hubs that task e2e builds into .e2e/: the shipped program as a
 * development build, which has no release and so makes no bundle, or the test
 * binary of a hub with a release signed by a test key
 * (internal/hub/browsertest_test.go), which does.
 */
export type HubBuild = "development" | "withRelease";

/** The value of a text field in a program's JSON log line. */
function loggedText(line: string, field: string): string {
  const value = (JSON.parse(line) as Record<string, unknown>)[field];
  if (typeof value !== "string") throw new Error(`the program didn't log its ${field}`);
  return value;
}

/**
 * Runs a hub of the test's own at `listenAddress`, and gives `use` its origin
 * and the line in which it logged that it's ready. `withNothingSet` is
 * `withRelease` before anyone gave it its release.
 */
async function withHub(
  build: HubBuild | "withNothingSet",
  use: (hubOrigin: string, readyLine: string) => Promise<void>,
  // Port 0 is any that's free; the hub logs which.
  listenAddress = "127.0.0.1:0",
): Promise<void> {
  const dataPath = await mkdtemp(join(".e2e", "own-hub-"));
  try {
    const hub =
      build === "development"
        ? await startProgram(
            ".e2e/elohim-hub",
            ["--data-dir", dataPath, "--listen", listenAddress],
            [],
            "hub started",
          )
        : await startProgram(
            ".e2e/hub-with-release",
            ["-test.run=^TestHubForBrowserTests$", "-test.timeout=10m"],
            [
              ["ELOHIM_BROWSER_TEST_HUB", build],
              ["ELOHIM_DATA_DIR", dataPath],
              ["ELOHIM_LISTEN", listenAddress],
            ],
            "hub ready for the browser tests",
          );
    await useThenStop(hub, () =>
      use(`https://${loggedText(hub.readyLine, "address")}`, hub.readyLine),
    );
  } finally {
    await rm(dataPath, { recursive: true, force: true });
  }
}

/**
 * Runs a hub of the test's own, and gives `use` its origin. For a test that
 * stores something: the other tests share a hub, and some need it empty.
 */
export function withOwnHub(
  use: (hubOrigin: string) => Promise<void>,
  build: HubBuild = "development",
): Promise<void> {
  return withHub(build, use);
}

/**
 * Runs a hub of the test's own at `listenAddress`, for a test of something
 * that expects one there.
 */
export function withOwnHubAt(listenAddress: string, use: () => Promise<void>): Promise<void> {
  return withHub("development", use, listenAddress);
}

/**
 * Runs a hub of the test's own that could get its release but has nothing set
 * yet, and gives `use` its origin and the URL of its distribution point. The
 * release is in that one's folder /releases; anything else there is a 404.
 */
export function withHubToSetUp(
  use: (hubOrigin: string, distributionPointUrl: string) => Promise<void>,
): Promise<void> {
  return withHub("withNothingSet", (hubOrigin, readyLine) =>
    use(hubOrigin, loggedText(readyLine, "distributionPointUrl")),
  );
}

/** A port on loopback that nothing listens on now. */
export async function freePort(): Promise<number> {
  const server = createServer();
  await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
  const address = server.address();
  await new Promise<void>((resolve) =>
    server.close(() => {
      resolve();
    }),
  );
  if (address === null || typeof address === "string") throw new Error("no port to listen on");
  return address.port;
}

/** What an agent enrolls with, and the port it listens on: what a bundle has. */
export interface Enrollment {
  hubPin: string;
  token: string;
  port: number;
}

/**
 * The pin, token and port of a Docker bundle, as the agent's container would
 * get them. Its errors never quote the bundle, which holds the token.
 */
export function enrollmentOf(bundle: string): Enrollment {
  const valueOf = (name: string) => new RegExp(`^ {6}${name}: "([^"]*)"$`, "m").exec(bundle)?.[1];
  const hubPin = valueOf("ELOHIM_AGENT_HUB_PIN");
  const token = valueOf("ELOHIM_AGENT_TOKEN");
  const port = /^:(\d+)$/.exec(valueOf("ELOHIM_AGENT_LISTEN") ?? "")?.[1];
  if (hubPin === undefined || token === undefined || port === undefined)
    throw new Error("the bundle has no pin, token or listen address for the agent");
  return { hubPin, token, port: Number(port) };
}

/**
 * Runs an agent of the test's own until `use` ends: the agent's test binary
 * with made-up metrics and the real diagnostics module
 * (internal/agent/browsertest_test.go), on loopback only, enrolling with
 * `enrollment`. `use` gets the function that stops it with SIGTERM, as a
 * service manager would, for a test that does so itself.
 */
export async function withAgent(
  enrollment: Enrollment,
  use: (stop: () => Promise<void>) => Promise<void>,
): Promise<void> {
  const statePath = await mkdtemp(join(".e2e", "own-agent-"));
  try {
    const agent = await startProgram(
      ".e2e/agent-with-made-up-metrics",
      ["-test.run=^TestAgentForBrowserTests$", "-test.timeout=10m"],
      [
        ["ELOHIM_BROWSER_TEST_AGENT", "1"],
        ["ELOHIM_AGENT_STATE_DIR", statePath],
        ["ELOHIM_AGENT_LISTEN", `127.0.0.1:${String(enrollment.port)}`],
        ["ELOHIM_AGENT_HUB_PIN", enrollment.hubPin],
        ["ELOHIM_AGENT_TOKEN", enrollment.token],
      ],
      "agent listening for the hub",
    );
    await useThenStop(agent, () => use(() => stopProgram(agent)));
  } finally {
    await rm(statePath, { recursive: true, force: true });
  }
}

/** Whether a chart's card has lines, and each joins up two points or more. */
export function hasLinesOfTwoPoints(page: Page, panelId: string): Promise<boolean> {
  return page.locator(`[data-panel="${panelId}"] path[data-line]`).evaluateAll((lines) => {
    for (const line of lines) {
      // Each point is a move (M) or a line (L) to it.
      let points = 0;
      for (const command of line.getAttribute("d") ?? "")
        if (command === "M" || command === "L") points += 1;
      if (points < 2) return false;
    }
    return lines.length > 0;
  });
}

/** The exposed zone's purple (style guide §2), as the browser computes it. */
const ExposedPurple = "rgb(188, 140, 255)";

/** That a chip is the exposed zone's: purple, and said so to a screen reader. */
export async function expectExposedChip(chip: Locator) {
  await expect(chip).toBeVisible();
  await expect(chip).toHaveCSS("color", ExposedPurple);
  await expect(chip.locator(".sr-only")).toHaveText("(exposed)");
}

/** That a chip is a plain zone's: not purple, and nothing more said. */
export async function expectPlainChip(chip: Locator) {
  await expect(chip).toBeVisible();
  await expect(chip).not.toHaveCSS("color", ExposedPurple);
  await expect(chip.locator(".sr-only")).toHaveCount(0);
}
