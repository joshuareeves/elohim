import { type ChildProcess, spawn, spawnSync } from "node:child_process";
import { createHmac } from "node:crypto";
import { mkdtemp, rm } from "node:fs/promises";
import { createServer } from "node:net";
import { join, resolve } from "node:path";
import { createInterface } from "node:readline";
import { DatabaseSync } from "node:sqlite";

import AxeBuilder from "@axe-core/playwright";
import { type APIRequestContext, expect, type Locator, type Page } from "@playwright/test";

import type { components } from "../src/api/openapi.gen";

/** Where the session of the shared hub's user is kept for the run. */
export const SharedSessionPath = ".e2e/shared-session.json";

/**
 * The hub that serves the build of the UI with its fixture pages, and where its
 * session is kept. A file of tests of those pages gives this to `test.use`. All other
 * tests use the build that ships, which has none.
 */
export const FixturePagesHub = {
  baseURL: "https://127.0.0.1:18476",
  storageState: ".e2e/fixture-pages-session.json",
};

/** The first user of every hub of the tests. */
export const Maple = { username: "maple", password: "correct horse battery" };

/** The five bits that each character of an authenticator's key stands for (RFC 4648). */
const base32Bits = new Map<string, string>();
for (const character of "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567")
  base32Bits.set(character, base32Bits.size.toString(2).padStart(5, "0"));

/** How long an authenticator app shows each code. */
const TimeStepSeconds = 30;

/**
 * The code that an authenticator app with this key shows now, or `stepsFromNow` codes
 * later (RFC 6238). The hub accepts the next one already, and each only once.
 */
export function authenticatorCode(key: string, stepsFromNow = 0): string {
  const bitGroups: string[] = [];
  for (const character of key) {
    const group = base32Bits.get(character);
    // Without the key, which belongs in no report.
    if (group === undefined) throw new Error("the authenticator's key isn't base32");
    bitGroups.push(group);
  }
  const bits = bitGroups.join("");
  const secret: number[] = [];
  for (let start = 0; start + 8 <= bits.length; start += 8)
    secret.push(Number.parseInt(bits.slice(start, start + 8), 2));
  const counter = Buffer.alloc(8);
  const timeStep = Math.floor(Date.now() / 1000 / TimeStepSeconds) + stepsFromNow;
  counter.writeBigUInt64BE(BigInt(timeStep));
  const digest = createHmac("sha1", Buffer.from(secret)).update(counter).digest();
  const offset = (digest.at(-1) ?? 0) & 0xf;
  const truncatedDigest = digest.readUInt32BE(offset) & 0x7fffffff;
  return String(truncatedDigest % 1_000_000).padStart(6, "0");
}

/** A code that an authenticator app with this key doesn't show within two minutes of now. */
export function wrongAuthenticatorCode(key: string): string {
  const shownCodes = new Set<string>();
  for (let distance = -4; distance <= 4; distance += 1)
    shownCodes.add(authenticatorCode(key, distance));
  for (let guess = 0; ; guess += 1) {
    const code = String(guess).padStart(6, "0");
    if (!shownCodes.has(code)) return code;
  }
}

/** What a user keeps of their second factor. */
export interface KeptSecondFactor {
  /** What their authenticator app has, which has shown its first code. */
  key: string;
  /** Ten codes. A test that signs in repeatedly uses one each time, so that it needn't wait for the app's next code. */
  recoveryCodes: string[];
}

/**
 * Sets a hub up over its API, up to Maple's second factor, which signs them in:
 * `request` has the session's cookie from then on, and so has the page whose
 * `page.request` it is. It replaces the one of any other hub: browsers don't keep
 * cookies apart by port.
 */
export async function setUpHub(
  request: APIRequestContext,
  hubOrigin: string,
  setupToken: string,
): Promise<KeptSecondFactor> {
  const created = await request.post(`${hubOrigin}/api/v1/setup`, {
    data: { token: setupToken, ...Maple },
  });
  // Without the answers' bodies or what was sent: neither belongs in a report.
  expect(created.status(), "the first user was made").toBe(200);
  const setupUrl = `${hubOrigin}/api/v1/session/step/setup`;
  const shown = await request.get(setupUrl);
  expect(shown.status(), "the authenticator's setup shows").toBe(200);
  const { key } = (await shown.json()) as components["schemas"]["AuthenticatorSetup"];
  const confirmed = await request.post(`${setupUrl}/code`, {
    data: { code: authenticatorCode(key) },
  });
  expect(confirmed.status(), "the hub was set up").toBe(201);
  const { recoveryCodes } = (await confirmed.json()) as components["schemas"]["SetupSignIn"];
  return { key, recoveryCodes };
}

/** Sends the password from the sign-in page: the first of an Admin's steps, and all that a Viewer needs. */
export async function enterPassword(page: Page, password = Maple.password): Promise<void> {
  await page.getByLabel("Username").fill(Maple.username);
  await page.getByLabel("Password").fill(password);
  await page.getByRole("button", { name: "Sign in" }).click();
}

/** Signs in from the sign-in page, whose second step takes `recoveryCode`: each works once. */
export async function signInWithRecoveryCode(
  page: Page,
  recoveryCode: string | undefined,
  password = Maple.password,
): Promise<void> {
  if (recoveryCode === undefined) throw new Error("no recovery code is left");
  await enterPassword(page, password);
  await page.getByRole("button", { name: "Use a recovery code" }).click();
  await page.getByRole("textbox", { name: "Recovery code" }).fill(recoveryCode);
  await page.getByRole("button", { name: "Sign in" }).click();
}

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
 * Whether a console error is the browser's own line about the 401 with which the
 * hub says that nobody is signed in, which no page can prevent.
 */
function isNobodySignedIn({ text, url }: ConsoleError): boolean {
  return text.includes("status of 401") && url.endsWith("/api/v1/session");
}

/**
 * Fails if the page, since `watchPage`, requested anything outside the hub's
 * origin, broke the Content Security Policy or logged a console error, other
 * than the 401 that says that nobody is signed in. Call it at the end of a test,
 * after opening the dialogs, tooltips and menus it covers.
 */
export function expectPageStayedWithinTheHub(watch: PageWatch, hubOrigin: string): void {
  const foreign: string[] = [];
  for (const requested of watch.requestedUrls)
    if (new URL(requested).origin !== hubOrigin) foreign.push(requested);

  expect(foreign).toEqual([]);
  expect(watch.contentSecurityPolicyViolations).toEqual([]);
  const consoleErrors: ConsoleError[] = [];
  for (const consoleError of watch.consoleErrors)
    if (!isNobodySignedIn(consoleError)) consoleErrors.push(consoleError);
  expect(consoleErrors).toEqual([]);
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

/** The field of the hub's log that has its setup token. */
const SetupTokenField = "setup_token";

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
  /** Its last lines on standard output, without the one with a setup token. */
  tail: string[];
  /** The setup token that it logged, if it's a hub without users. */
  setupToken?: string;
  /** Settles once it's gone, or never ran. */
  ended: Promise<Ending>;
}

/**
 * Starts the program at `path` with only `environment` as its environment,
 * not the test runner's: whatever ELOHIM_* variable the shell that runs the
 * tests has set can't change the program. Waits until it logs `readyMessage`
 * (each program logs JSON lines on standard output), and returns it with that
 * line. Its last lines are kept for a failure to show. If it doesn't log the
 * message within the limit, it's killed and the error has its last lines.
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
      if (line.includes(`"${SetupTokenField}":`))
        started.setupToken = loggedText(line, SetupTokenField);
      else started.tail.push(line);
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
  if (line !== undefined) return Object.assign(started, { readyLine: line });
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

/** A hub of a test's own, which has no users yet. */
export interface OwnHub {
  origin: string;
  setupToken: string;
  /** The line in which it logged that it's ready. */
  readyLine: string;
  /** Gives Maple another role in the hub's database: no page of the UI can do that yet. */
  changeRole: (role: components["schemas"]["Role"]) => void;
  /** Takes Maple's second factor away, as for somebody who never had one. */
  removeSecondFactor: () => void;
  /** Makes the time since the password longer, for every sign-in that a step is missing of. */
  passSignInTime: (seconds: number) => void;
  /** Runs `login reset-password` for Maple beside the hub, and gives the temporary password. */
  resetPassword: () => string;
  /** Runs `login reset-second-factor` for Maple beside the hub. */
  resetSecondFactor: () => void;
}

/** A hub of a test's own that is set up, with Maple as its admin: how a test finds and changes it. */
type HubInUse = Omit<OwnHub, "setupToken" | "readyLine">;

/**
 * Runs a hub of the test's own at `listenAddress`, and gives it to `use`.
 * `withNothingSet` is `withRelease` before anyone gave it its release. Only a
 * development build gets the `backupFolder`.
 */
async function withHub(
  build: HubBuild | "withNothingSet",
  use: (hub: OwnHub) => Promise<void>,
  // Port 0 is any that's free; the hub logs which.
  listenAddress = "127.0.0.1:0",
  backupFolder?: string,
): Promise<void> {
  const dataPath = await mkdtemp(join(".e2e", "own-hub-"));
  try {
    const hub =
      build === "development"
        ? await startProgram(
            ".e2e/elohim-hub",
            [
              ...["--data-dir", dataPath, "--listen", listenAddress],
              ...(backupFolder === undefined ? [] : ["--backup-dir", resolve(backupFolder)]),
            ],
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
    await useThenStop(hub, () => {
      const { readyLine, setupToken } = hub;
      if (setupToken === undefined) throw new Error("the hub logged no setup token");
      const changeStored = (statement: string, ...values: (string | number)[]) => {
        const mainDatabase = new DatabaseSync(join(dataPath, "elohim.db"), { timeout: 5000 });
        try {
          mainDatabase.prepare(statement).run(...values);
        } finally {
          mainDatabase.close();
        }
      };
      const changeRole: OwnHub["changeRole"] = (role) => {
        changeStored("UPDATE users SET role = ? WHERE username = ?", role, Maple.username);
      };
      const removeSecondFactor = () => {
        changeStored("DELETE FROM authenticators");
        changeStored("DELETE FROM recovery_codes");
      };
      const passSignInTime: OwnHub["passSignInTime"] = (seconds) => {
        changeStored("UPDATE unfinished_sign_ins SET created_at = created_at - ?", seconds * 1000);
      };
      const runLoginCommand = (name: string): string => {
        const { status, stdout } = spawnSync(
          ".e2e/elohim-hub",
          ["login", name, Maple.username, "--data-dir", dataPath],
          { env: {}, encoding: "utf8", timeout: StartLimitMilliseconds },
        );
        // Without what it printed, which may have the temporary password.
        if (status !== 0) throw new Error(`login ${name} ended with ${String(status)}`);
        return stdout;
      };
      const resetPassword = () => {
        const printedPassword = /^[a-z2-7]{4}(?:-[a-z2-7]{4}){3}$/m.exec(
          runLoginCommand("reset-password"),
        );
        if (printedPassword === null) throw new Error("no temporary password was printed");
        return printedPassword[0];
      };
      const origin = `https://${loggedText(readyLine, "address")}`;
      return use({
        origin,
        setupToken,
        readyLine,
        changeRole,
        removeSecondFactor,
        passSignInTime,
        resetPassword,
        resetSecondFactor: () => {
          runLoginCommand("reset-second-factor");
        },
      });
    });
  } finally {
    await rm(dataPath, { recursive: true, force: true });
  }
}

/**
 * Runs a hub of the test's own that `page` is signed in to as Maple, and gives
 * `use` its origin and what changes Maple's role. For a test that stores
 * something: the other tests share a hub, and some need it empty. Also for one
 * that signs out, changes the password or fails on purpose, which the shared
 * session might not survive.
 */
export function withOwnHub(
  page: Page,
  use: (hubOrigin: string, changeRole: OwnHub["changeRole"]) => Promise<void>,
  build: HubBuild = "development",
): Promise<void> {
  return withHub(build, async ({ origin, setupToken, changeRole }) => {
    await setUpHub(page.request, origin, setupToken);
    await use(origin, changeRole);
  });
}

/** What a test gets that signs in: Maple's second factor, with the page signed in to the hub. */
export interface HubWithSecondFactor extends HubInUse {
  secondFactor: KeptSecondFactor;
}

/** Like `withOwnHub`, for a test that signs in again or changes the second factor. */
export function withSecondFactor(
  page: Page,
  use: (hub: HubWithSecondFactor) => Promise<void>,
): Promise<void> {
  return withHub("development", async (hub) => {
    await use({
      ...hub,
      secondFactor: await setUpHub(page.request, hub.origin, hub.setupToken),
    });
  });
}

/** Like `withSecondFactor`, for a test that restores the hub: `backupPath` is of a folder that isn't there yet. */
export async function withBackupFolder(
  page: Page,
  use: (hub: HubWithSecondFactor, backupPath: string) => Promise<void>,
): Promise<void> {
  const parentPath = await mkdtemp(join(".e2e", "backups-"));
  const backupPath = join(parentPath, "backups");
  try {
    await withHub(
      "development",
      async (hub) => {
        const secondFactor = await setUpHub(page.request, hub.origin, hub.setupToken);
        await use({ ...hub, secondFactor }, backupPath);
      },
      // The hub starts again after a restore, and has to be at the same address then.
      `127.0.0.1:${String(await freePort())}`,
      backupPath,
    );
  } finally {
    await rm(parentPath, { recursive: true, force: true });
  }
}

/**
 * Like `withOwnHub`, but Maple is a Viewer without a second factor, whom the password
 * alone signs in.
 */
export function withViewer(page: Page, use: (hubOrigin: string) => Promise<void>): Promise<void> {
  return withSecondFactor(page, async ({ origin, changeRole, removeSecondFactor }) => {
    changeRole("viewer");
    removeSecondFactor();
    await use(origin);
  });
}

/** Runs a hub of the test's own that nobody has set up yet, for a test that does. */
export function withHubWithoutUsers(use: (hub: OwnHub) => Promise<void>): Promise<void> {
  return withHub("development", use);
}

/**
 * Runs a hub of the test's own at `listenAddress`, for a test of something
 * that expects one there. Maple is its user, a Viewer whom the password alone signs
 * in, but nobody is signed in yet.
 */
export function withOwnHubAt(
  listenAddress: string,
  request: APIRequestContext,
  use: () => Promise<void>,
): Promise<void> {
  return withHub(
    "development",
    async ({ origin, setupToken, changeRole, removeSecondFactor }) => {
      await setUpHub(request, origin, setupToken);
      changeRole("viewer");
      removeSecondFactor();
      await use();
    },
    listenAddress,
  );
}

/**
 * Runs a hub of the test's own that could get its release but has nothing set
 * yet, with `page` signed in to it as Maple, and gives `use` its origin and the
 * URL of its distribution point. The release is in that one's folder /releases;
 * anything else there is a 404.
 */
export function withHubToSetUp(
  page: Page,
  use: (hubOrigin: string, distributionPointUrl: string) => Promise<void>,
): Promise<void> {
  return withHub("withNothingSet", async ({ origin, setupToken, readyLine }) => {
    await setUpHub(page.request, origin, setupToken);
    await use(origin, loggedText(readyLine, "distributionPointUrl"));
  });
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

/** How long an agent that has just enrolled may take until the hub has its modules. */
const ModulesReportedWithinMilliseconds = 90_000;
/** How long an enabled module may take to run. */
const ModuleRunsWithinMilliseconds = 20_000;

/** A host with an agent, whose diagnostics module runs. */
export interface DiagnosticsHost {
  hubOrigin: string;
  /** The module's section on the host's page. */
  sectionUrl: string;
  /** The host's address in the hub's API. */
  machinePath: string;
  /** Asks the hub's API, beside the page, and fails unless it does what it's asked. */
  ask: (method: string, path: string, data?: object) => Promise<Record<string, unknown>>;
}

/**
 * Runs a hub and an agent of the test's own, with the agent's diagnostics module
 * enabled and running, and `page` signed in as Maple. No page is open yet.
 */
export function withDiagnosticsHost(
  page: Page,
  use: (host: DiagnosticsHost) => Promise<void>,
): Promise<void> {
  return withOwnHub(page, async (hubOrigin) => {
    const ask: DiagnosticsHost["ask"] = async (method, path, data) => {
      const response = await page.request.fetch(`${hubOrigin}/api/v1${path}`, { method, data });
      expect(response.ok(), `${method} ${path}`).toBe(true);
      return (await response.json()) as Record<string, unknown>;
    };
    const port = await freePort();
    const registered = await ask("POST", "/machines", {
      address: "127.0.0.1",
      port,
      displayName: "cedar",
      platform: "docker",
    });
    const machineId = String(registered.machineId);
    const machinePath = `/machines/${machineId}`;
    await ask("PATCH", "/settings", { developerMode: true });
    const enrollment = { hubPin: String(registered.pin), token: String(registered.token), port };
    await withAgent(enrollment, async () => {
      /** The states of the host's modules, once the hub has them from its agent. */
      const moduleStates = async () => {
        const { modules } = (await ask("GET", `${machinePath}/modules`)) as {
          modules: { id: string; state: string; stale: boolean }[];
        };
        const states: string[] = [];
        for (const { id, state, stale } of modules) if (!stale) states.push(`${id} ${state}`);
        return states;
      };
      await expect
        .poll(moduleStates, { timeout: ModulesReportedWithinMilliseconds })
        .toEqual(["diagnostics disabled"]);
      await ask("PUT", `${machinePath}/modules/diagnostics`, { enabled: true });
      await expect
        .poll(moduleStates, { timeout: ModuleRunsWithinMilliseconds })
        .toEqual(["diagnostics running"]);
      const sectionUrl = `${hubOrigin}/hosts/${machineId}?section=diagnostics--section`;
      await use({ hubOrigin, sectionUrl, machinePath, ask });
    });
  });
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
