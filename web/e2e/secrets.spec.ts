import { createHash, randomBytes } from "node:crypto";

import { type BrowserContext, expect, type Page, test } from "@playwright/test";

import {
  authenticatorCode,
  Maple,
  signInWithRecoveryCode,
  withHubWithoutUsers,
  withViewer,
} from "./support";

// m2/accounts-and-sessions AC-16, the browser's part: no password, session token or
// setup token, and no hash of one, is in a page's addresses, in what the browser
// stores for it or on its console. The session's cookie is the one place for its
// token, where no script can read it. cmd/elohim-hub/secrets_test.go searches the
// hub's output. The same of m2/second-factor AC-15: the authenticator's key, the
// codes and the token of a sign-in that isn't finished.

/** What a page had so far where a secret could be left. */
interface PageTraces {
  /** Every address that the page has had, and those that it asked the hub for. */
  addresses: string[];
  consoleTexts: string[];
}

/** The name of the function that gives the test what the page logs. */
const RecorderName = "recordLoggedTexts";

/**
 * Runs in the page before its own scripts: gives the test every text in what is
 * logged, however deep, and in errors that nobody caught. Playwright's text of a
 * message has only a preview of an object, or none, and leaves out an error's cause.
 */
function recordConsole(recorderName: string) {
  const record = Reflect.get(window, recorderName) as (texts: string[]) => Promise<void>;
  const textsIn = (logged: unknown[]): string[] => {
    const texts: string[] = [];
    const seen = new Set<unknown>();
    const left = [...logged];
    while (left.length > 0) {
      const value = left.pop();
      if (typeof value !== "object" || value === null) {
        texts.push(String(value));
        continue;
      }
      if (seen.has(value)) continue;
      seen.add(value);
      // An error's fields aren't enumerable, and Firefox has its stack elsewhere.
      if (value instanceof Error) left.push(value.name, value.message, value.stack, value.cause);
      if (value instanceof Map || value instanceof Set) left.push(...value);
      if (value instanceof URL) left.push(value.href);
      if (value instanceof Element) left.push(value.outerHTML);
      for (const name of Reflect.ownKeys(value)) left.push(name, Reflect.get(value, name));
    }
    return texts;
  };
  for (const [name, method] of Object.entries(console)) {
    if (typeof method !== "function") continue;
    Reflect.set(console, name, (...logged: unknown[]) => {
      void record(textsIn(logged));
      Reflect.apply(method, console, logged);
    });
  }
  window.addEventListener("error", (event) => void record(textsIn([event.message, event.error])));
  window.addEventListener("unhandledrejection", (event) => void record(textsIn([event.reason])));
}

/** Starts to collect the page's addresses and all that is written on its console, errors that nobody caught too. */
async function followPage(page: Page): Promise<PageTraces> {
  const traces: PageTraces = { addresses: [], consoleTexts: [] };
  page.on("framenavigated", (frame) => traces.addresses.push(frame.url()));
  page.on("request", (request) => traces.addresses.push(request.url()));
  // The browser's own messages, which the page's console doesn't have.
  page.on("console", (message) => traces.consoleTexts.push(message.text(), message.location().url));
  await page.exposeFunction(RecorderName, (texts: string[]) => traces.consoleTexts.push(...texts));
  await page.addInitScript(recordConsole, RecorderName);
  return traces;
}

/** The names of the places on a page that are searched. */
type PlaceName = "addresses" | "console" | "storage";

/** Everything in each place now. */
async function readPlaces(page: Page, traces: PageTraces): Promise<Record<PlaceName, string>> {
  const stored = await page.evaluate(async () => {
    const texts = [document.cookie, window.name, JSON.stringify(history.state)];
    for (const storage of [localStorage, sessionStorage])
      for (const [key, value] of Object.entries(storage)) texts.push(key, String(value));
    // The UI has neither of these. If it ever does, this test has to read them.
    if ((await indexedDB.databases()).length > 0) throw new Error("the page has a database");
    if ((await caches.keys()).length > 0) throw new Error("the page has a cache");
    return texts;
  });
  return {
    addresses: [...traces.addresses, page.url()].join("\n"),
    console: traces.consoleTexts.join("\n"),
    storage: stored.join("\n"),
  };
}

/** The forms in which a value could be left somewhere. */
function formsOf(value: Buffer): string[] {
  const text = value.toString("utf8");
  return [
    text,
    value.toString("hex"),
    value.toString("hex").toUpperCase(),
    value.toString("base64").replace(/=+$/, ""),
    value.toString("base64url"),
    encodeURIComponent(text),
    encodeURI(text),
    new URLSearchParams({ text }).toString().slice("text=".length),
    JSON.stringify(text).slice(1, -1),
    JSON.stringify(JSON.stringify(text)).slice(3, -3), // as JSON in a text of another
  ];
}

/** Every form of a secret, of what the hub makes of what is typed, and of the SHA-256 of each. */
function searchedForms(secret: string): string[] {
  const forms: string[] = [];
  for (const text of [secret, secret.normalize("NFC"), secret.toLowerCase()]) {
    forms.push(...formsOf(Buffer.from(text, "utf8")));
    forms.push(...formsOf(createHash("sha256").update(text).digest()));
  }
  return forms;
}

/** The names of the secrets that a place has, with the place. It never has a secret itself. */
function findSecrets(places: Record<PlaceName, string>, secrets: Map<string, string>): string[] {
  const findings = new Set<string>();
  for (const [name, secret] of secrets) {
    for (const form of searchedForms(secret)) {
      for (const [place, content] of Object.entries(places))
        if (content.includes(form)) findings.add(`${name} in ${place}`);
    }
  }
  return [...findings].sort();
}

/** The token that the browser has in the cookie of this name. */
async function cookieToken(context: BrowserContext, cookieName: string): Promise<string> {
  for (const cookie of await context.cookies()) {
    if (cookie.name === cookieName) {
      expect(cookie.httpOnly).toBe(true);
      return cookie.value;
    }
  }
  throw new Error(`the browser has no cookie ${cookieName}`);
}
const sessionToken = (context: BrowserContext) => cookieToken(context, "__Host-elohim-session");
const signInToken = (context: BrowserContext) => cookieToken(context, "__Host-elohim-sign-in");

/** An authenticator's key as it's shown, in groups of four. */
const inGroups = (key: string) => (key.match(/.{4}/g) ?? []).join(" ");

/** Adds each recovery code to what is searched for, with its dashes and without. */
function addRecoveryCodes(secrets: Map<string, string>, recoveryCodes: string[]) {
  expect(recoveryCodes).toHaveLength(10);
  for (const [index, recoveryCode] of recoveryCodes.entries()) {
    secrets.set(`recovery code ${String(index)}`, recoveryCode);
    secrets.set(`recovery code ${String(index)} bare`, recoveryCode.replaceAll("-", ""));
  }
}

/** A password that nobody had before, with characters that an address and JSON escape, and an accent of its own. */
const newPassword = () => `${randomBytes(12).toString("hex")} "Maple" <&> /+e\u0301`;

/** The ways in which a page could log a secret, each with how it does so. */
const LoggingWays = ["text", "object", "error", "cause", "map", "uncaught", "rejection"] as const;

/** Runs in the page: logs each of `planted` by itself, in one of `LoggingWays`. */
function logSecrets({ way, planted }: { way: (typeof LoggingWays)[number]; planted: string[] }) {
  for (const secret of planted) {
    switch (way) {
      case "text":
        console.info(secret);
        break;
      case "object":
        console.info("sending", { attempt: { fields: ["maple", secret] } });
        break;
      case "error":
        console.warn(new Error(secret));
        break;
      case "cause":
        console.error("failed", new Error("sending", { cause: { body: secret } }));
        break;
      case "map":
        console.debug(new Map([["password", secret]]));
        break;
      case "uncaught":
        setTimeout(() => {
          throw new Error("sending", { cause: secret });
        });
        break;
      case "rejection":
        void Promise.reject(new Error("sending", { cause: secret }));
        break;
    }
  }
}

test("a browser keeps no password and no token where a page can read it (AC-16)", async ({
  page,
  context,
}) => {
  await withHubWithoutUsers(async ({ origin, setupToken }) => {
    const firstPassword = newPassword();
    const password = newPassword();
    const passwordAsToken = newPassword();
    const passwordAsUsername = newPassword();
    const secrets = new Map([
      ["setup token", setupToken],
      ["first password", firstPassword],
      ["password", password],
      ["password typed as the setup token", passwordAsToken],
      ["password typed as the username", passwordAsUsername],
    ]);
    const traces = await followPage(page);
    const expectNoSecret = async () => {
      expect(findSecrets(await readPlaces(page, traces), secrets)).toEqual([]);
    };
    const heading = (name: string) => page.getByRole("heading", { level: 1, name });

    await page.goto(`${origin}/settings?section=zones`);
    for (const token of [passwordAsToken, setupToken]) {
      await page.getByLabel("Setup token").fill(token);
      await page.getByLabel("Username").fill(Maple.username);
      await page.getByLabel("Password", { exact: true }).fill(firstPassword);
      await page.getByLabel("Repeat password").fill(firstPassword);
      await expectNoSecret();
      await page.getByRole("button", { name: "Create admin" }).click();
      if (token === passwordAsToken)
        await expect(page.getByLabel("Setup token")).toHaveAttribute("aria-invalid", "true");
      await expectNoSecret();
    }
    // The second factor that the admin needs (m2/second-factor AC-15).
    await expect(heading("Set up your second factor")).toBeVisible();
    secrets.set("sign-in token of setup", await signInToken(context));
    const keyElement = page.locator("[data-authenticator-key]");
    const key = (await keyElement.innerText()).trim();
    secrets.set("key", key);
    secrets.set("key in groups", inGroups(key));
    await page.reload();
    await expect(keyElement).toBeVisible();
    await expectNoSecret();
    const firstCode = authenticatorCode(key);
    secrets.set("first code", firstCode);
    await page.getByRole("textbox", { name: "Code", exact: true }).fill(firstCode);
    await page.getByRole("button", { name: "Turn on and sign in" }).click();
    await expect(heading("Save your recovery codes")).toBeVisible();
    const recoveryCodes = (await page.locator("pre").innerText()).trim().split("\n");
    addRecoveryCodes(secrets, recoveryCodes);
    await expectNoSecret();
    await page.getByRole("button", { name: "Continue" }).click();
    await expect(heading("Settings")).toBeVisible();
    secrets.set("session token of setup", await sessionToken(context));
    await expectNoSecret();

    await page.goto(`${origin}/account`);
    await page.getByLabel("Current password").fill(firstPassword);
    await page.getByLabel("New password").fill(password);
    await page.getByLabel("Repeat password").fill(password);
    await page.getByRole("button", { name: "Change password" }).click();
    await expect(page.getByLabel("Current password")).toHaveValue("");
    await expectNoSecret();
    await page.getByRole("button", { name: "Account: maple Admin" }).click();
    await page.getByRole("button", { name: "Sign out" }).click();
    await expect(heading("Sign in")).toBeVisible();
    await expectNoSecret();

    await page.getByLabel("Username").fill(passwordAsUsername);
    await page.getByLabel("Password").fill(password);
    await page.getByRole("button", { name: "Sign in" }).click();
    await expect(page.getByLabel("Password")).toHaveAttribute("aria-invalid", "true");
    await expectNoSecret();
    await signInWithRecoveryCode(page, recoveryCodes[0], password);
    await expectNoSecret();
    await expect(heading("Overview")).toBeVisible();
    secrets.set("session token of the sign-in", await sessionToken(context));
    for (const path of ["/hosts", "/settings", "/account"]) {
      await page.goto(`${origin}${path}`);
      await expect(page.getByRole("heading", { level: 1 })).toBeVisible();
      await expectNoSecret();
    }

    // The search does find each secret in each place, however it's logged. All are
    // planted at once, so none may be part of another, which would then be found
    // for it where it's missing.
    const partsOfOthers: string[] = [];
    for (const [name, secret] of secrets) {
      const asPlanted = { addresses: encodeURIComponent(secret), console: secret, storage: secret };
      for (const [otherName, other] of secrets) {
        if (otherName !== name)
          partsOfOthers.push(...findSecrets(asPlanted, new Map([[otherName, other]])));
      }
    }
    expect(partsOfOthers, "secrets that are part of another one").toEqual([]);
    const planted = [...secrets.values()];
    await page.evaluate((values) => {
      history.replaceState(history.state, "", `#${values.map(encodeURIComponent).join("&")}`);
      sessionStorage.setItem("planted", values.join("\n"));
    }, planted);
    const everywhere: string[] = [];
    for (const name of secrets.keys())
      everywhere.push(`${name} in addresses`, `${name} in console`, `${name} in storage`);
    everywhere.sort(); // as findSecrets gives its findings
    for (const way of LoggingWays) {
      traces.consoleTexts = [];
      await page.evaluate(logSecrets, { way, planted });
      await expect
        .poll(async () => findSecrets(await readPlaces(page, traces), secrets), { message: way })
        .toEqual(everywhere);
    }
  });
});

test("a browser keeps nothing of the second factor where a page can read it, or in its cache (AC-15)", async ({
  page,
  context,
}) => {
  await withViewer(page, async (hubOrigin) => {
    const secrets = new Map<string, string>();
    const traces = await followPage(page);
    const cacheRules = new Map<string, string | undefined>();
    page.on("response", (response) => {
      const { pathname } = new URL(response.url());
      if (pathname.startsWith("/api/"))
        cacheRules.set(pathname, response.headers()["cache-control"]);
    });
    const expectNoSecret = async () => {
      expect(findSecrets(await readPlaces(page, traces), secrets)).toEqual([]);
    };
    const press = (name: string) => page.getByRole("button", { name, exact: true }).click();
    const code = page.getByRole("textbox", { name: "Code", exact: true });
    const stepHeading = (name: string) => page.getByRole("heading", { level: 3, name });

    await page.goto(`${hubOrigin}/account`);
    await press("Turn on the second factor");
    await page.locator("[data-second-factor]").getByLabel("Current password").fill(Maple.password);
    await press("Continue");
    await expect(stepHeading("Scan the QR code")).toBeVisible();
    const keyElement = page.locator("[data-authenticator-key]");
    const key = (await keyElement.innerText()).trim();
    secrets.set("key", key);
    secrets.set("key in groups", inGroups(key));
    const firstCode = authenticatorCode(key);
    secrets.set("first code", firstCode);
    await page.reload();
    await expect(keyElement).toBeVisible();
    await expectNoSecret();
    await code.fill(firstCode);
    await press("Turn on the second factor");
    await expect(stepHeading("Save your recovery codes")).toBeVisible();
    const codes = (await page.locator("[data-second-factor] pre").innerText()).trim().split("\n");
    addRecoveryCodes(secrets, codes);
    const download = page.waitForEvent("download");
    await press("Download recovery codes");
    await (await download).cancel();
    await expectNoSecret();
    await press("Continue");
    await expect(stepHeading("Your second factor is on")).toBeVisible();
    await expectNoSecret();

    await context.clearCookies();
    await page.goto(`${hubOrigin}/hosts`);
    await page.getByLabel("Username").fill(Maple.username);
    await page.getByLabel("Password").fill(Maple.password);
    await press("Sign in");
    await expect(code).toBeVisible();
    secrets.set("sign-in token", await signInToken(context));
    await page.reload();
    await press("Use a recovery code");
    await page.getByRole("textbox", { name: "Recovery code" }).fill(codes[0] ?? "");
    await expectNoSecret();
    await press("Sign in");
    await expect(page.locator("[data-banner]")).toBeVisible();
    await expectNoSecret();

    // The secrets come in the answers of these two, and the browser stores neither.
    for (const path of ["setup", "setup/code"])
      expect(cacheRules.get(`/api/v1/account/second-factor/${path}`), path).toBe("no-store");
  });
});
