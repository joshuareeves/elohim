import { createServer } from "node:net";

import { expect, type Page, type Response, test } from "@playwright/test";

import {
  type Enrollment,
  expectNoAccessibilityViolations,
  expectPageStayedWithinTheHub,
  watchPage,
  withAgent,
  withOwnHub,
} from "./support";

// m1/host-screens AC-13: the real thing, in each browser with a hub, a data
// folder and an agent of its own. The hub has a release signed by a test key,
// so Add host makes a real bundle, and the agent has made-up metrics, all
// below the marks. Nothing here is answered in the hub's place.

/** The word of the host's state in its page's header, and the enrollment banner's status line. */
const HeaderStateSelector = '[data-panel="header"] h1 + span > span:first-child';
const BannerStatusSelector = '[data-panel="enrollment"] [role="status"]';

/**
 * What the page recorded since it loaded: when that was, what it gave the
 * clipboard, and each state word it showed.
 */
interface PageRecord {
  loadedAt: number;
  copied: string[];
  headerStates: string[];
  bannerStates: string[];
}

declare global {
  interface Window {
    elohimTestRecord: PageRecord;
  }
}

/**
 * Records what the page gives the clipboard, which Firefox lets no test read,
 * and every state word that the header and the enrollment banner show, as
 * each changes. Call it before the first navigation.
 */
async function recordThePage(page: Page): Promise<void> {
  const selectors = { header: HeaderStateSelector, banner: BannerStatusSelector };
  await page.addInitScript((shown) => {
    const record: PageRecord = {
      loadedAt: performance.timeOrigin,
      copied: [],
      headerStates: [],
      bannerStates: [],
    };
    window.elohimTestRecord = record;
    // Only in a secure context, which the hub on loopback is.
    const clipboard = (navigator as Partial<Navigator>).clipboard;
    if (clipboard !== undefined) {
      const writeText = clipboard.writeText.bind(clipboard);
      clipboard.writeText = (text: string) => {
        record.copied.push(text);
        return writeText(text);
      };
    }
    const keepChange = (words: string[], selector: string) => {
      const word = document.querySelector(selector)?.textContent.trim() ?? "";
      if (word !== "" && word !== words.at(-1)) words.push(word);
    };
    // Called after each change to the page, before it's painted.
    new MutationObserver(() => {
      keepChange(record.headerStates, shown.header);
      keepChange(record.bannerStates, shown.banner);
    }).observe(document, { subtree: true, childList: true, characterData: true });
  }, selectors);
}

/** A machine's health in one answer of the hub, with its conditions' severities. */
interface HealthAnswer {
  url: string;
  machineId: unknown;
  health: unknown;
  severities: unknown[];
}

interface AnsweredMachine {
  id?: unknown;
  health?: unknown;
  conditions?: { severity?: unknown }[];
}

/**
 * Collects the health of each machine in every answer of the hub's that the
 * page gets with machines in it: the list and a machine. `answersAbout`
 * stops listening, waits until each answer that came is read, and fails if
 * one couldn't be: then there's an answer that nobody checked.
 */
function recordHealthAnswers(page: Page) {
  const answers: HealthAnswer[] = [];
  const unread: string[] = [];
  const reads: Promise<void>[] = [];
  const listener = (response: Response) => {
    const { pathname } = new URL(response.url());
    if (response.request().method() !== "GET" || !/^\/api\/v1\/machines(\/[^/]+)?$/.test(pathname))
      return;
    const read = async () => {
      const body = (await response.json()) as { machines?: AnsweredMachine[] } & AnsweredMachine;
      for (const machine of body.machines ?? [body]) {
        const severities: unknown[] = [];
        for (const condition of machine.conditions ?? []) severities.push(condition.severity);
        answers.push({ url: pathname, machineId: machine.id, health: machine.health, severities });
      }
    };
    reads.push(
      read().catch((failure: unknown) => {
        unread.push(`${pathname}: ${String(failure)}`);
      }),
    );
  };
  page.on("response", listener);
  return {
    answersAbout: async (machineId: string) => {
      page.off("response", listener);
      await Promise.all(reads);
      expect(unread, "answers that couldn't be read").toEqual([]);
      const about: HealthAnswer[] = [];
      for (const answer of answers) if (answer.machineId === machineId) about.push(answer);
      return about;
    },
  };
}

/** A port on loopback that nothing listens on now. */
async function freePort(): Promise<number> {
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

/**
 * The pin, token and port of a Docker bundle, as the agent's container would
 * get them. Its errors never quote the bundle, which holds the token.
 */
function enrollmentOf(bundle: string): Enrollment {
  const valueOf = (name: string) => new RegExp(`^ {6}${name}: "([^"]*)"$`, "m").exec(bundle)?.[1];
  const hubPin = valueOf("ELOHIM_AGENT_HUB_PIN");
  const token = valueOf("ELOHIM_AGENT_TOKEN");
  const port = /^:(\d+)$/.exec(valueOf("ELOHIM_AGENT_LISTEN") ?? "")?.[1];
  if (hubPin === undefined || token === undefined || port === undefined)
    throw new Error("the copied bundle has no pin, token or listen address for the agent");
  return { hubPin, token, port: Number(port) };
}

const headerState = (page: Page) => page.locator(HeaderStateSelector);

/** Whether a chart's card has lines, and each joins up two points or more. */
function hasLinesOfTwoPoints(page: Page, panelId: string): Promise<boolean> {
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

/** The words the page may show from Save until the host is up: none of them red. */
const HeaderStatesUntilUp = new Set(["Waiting for agent", "Enrolled", "Healthy"]);
const BannerStatesUntilUp = new Set(["Waiting for the agent", "Agent enrolled", "Agent is up"]);
const HealthsUntilUp = new Set(["informational", "healthy"]);

/** How long each wait of the test may take; together less than the test's own timeout. */
const UpWithinMilliseconds = 90_000;
const ChartsWithinMilliseconds = 60_000;
const DownWithinMilliseconds = 15_000;

/**
 * The time left until `deadline`, as a wait's timeout. Playwright takes a
 * timeout of 0 as none, so with no time left it fails at once.
 */
function timeUntil(deadline: number, what: string): number {
  const left = deadline - Date.now();
  if (left <= 0) throw new Error(`no time was left for ${what}`);
  return left;
}

test("a host added from its bundle comes up, fills its charts, and turns red on every page when its agent stops (AC-13)", async ({
  page,
  context,
  browserName,
}) => {
  // Its waits (up, charts, down), the starts and stops of hub and agent
  // (support.ts: 30 s and 15 s at most each), and room for the rest, so that a
  // wait that fails leaves time to stop them.
  test.setTimeout(300_000);
  await withOwnHub(async (hubOrigin) => {
    const watch = await watchPage(page);
    await recordThePage(page);
    const healthAnswers = recordHealthAnswers(page);
    if (browserName === "chromium")
      await context.grantPermissions(["clipboard-read", "clipboard-write"], { origin: hubOrigin });

    // Add host: the agent listens on a port of this run, which the bundle has to carry.
    const port = await freePort();
    await page.goto(`${hubOrigin}/hosts/new`);
    await page.getByLabel("Display name").fill("birch");
    await page.getByLabel("Address").fill("127.0.0.1");
    await page.getByLabel("Port").fill(String(port));
    await page.getByRole("radio", { name: "Docker or TrueNAS app" }).check();
    await page.getByRole("button", { name: "Save" }).click();
    await expect(page).toHaveURL(/\/hosts\/[a-z2-7]{26}$/);
    const machineId = new URL(page.url()).pathname.split("/").at(-1) ?? "";
    const banner = page.locator('[data-panel="enrollment"] section');
    await expect(banner.getByRole("status").first()).toHaveText("Waiting for the agent");
    await expect(headerState(page)).toHaveText("Waiting for agent");
    await expect(banner).toContainText("Save this as compose.yaml on the host");
    await expectNoAccessibilityViolations(page);

    // Copy: what the page gave the clipboard is the bundle shown, and in Chromium it's on the clipboard.
    // Compared as booleans: the token in it must not reach the report or the trace.
    await banner.getByRole("button", { name: /^Copy/ }).click();
    const shown = await banner.locator("pre").innerText();
    const copied = await page.evaluate(() => window.elohimTestRecord.copied);
    expect(copied.length).toBe(1);
    expect(copied[0]?.trimEnd() === shown.trimEnd(), "the copied text is the bundle shown").toBe(
      true,
    );
    if (browserName === "chromium") {
      const onClipboard = await page.evaluate(() => navigator.clipboard.readText());
      expect(onClipboard === copied[0], "the clipboard has the copied text").toBe(true);
    }
    const enrollment = enrollmentOf(copied[0] ?? "");

    await withAgent(enrollment, async (stopAgent) => {
      // Waiting for agent, then up: enrolled may be too short to see.
      await expect(headerState(page)).toHaveText("Healthy", { timeout: UpWithinMilliseconds });
      await expect(banner.getByRole("status").first()).toHaveText("Agent is up");
      await expect(banner.locator("pre")).toHaveCount(0);

      // Never red in between, in any answer that the page got or any word it showed.
      const record = await page.evaluate(() => window.elohimTestRecord);
      expect(record.headerStates[0]).toBe("Waiting for agent");
      expect(record.headerStates.at(-1)).toBe("Healthy");
      for (const word of record.headerStates)
        expect(HeaderStatesUntilUp.has(word), `the header showed ${word}`).toBe(true);
      expect(record.bannerStates[0]).toBe("Waiting for the agent");
      for (const word of record.bannerStates)
        expect(BannerStatesUntilUp.has(word), `the banner showed ${word}`).toBe(true);
      const answers = await healthAnswers.answersAbout(machineId);
      expect(answers.length).toBeGreaterThan(1);
      for (const answer of answers) {
        expect(
          HealthsUntilUp.has(String(answer.health)),
          `${answer.url}: ${String(answer.health)}`,
        ).toBe(true);
        for (const severity of answer.severities)
          expect(severity, answer.url).toBe("informational");
      }
      await expectNoAccessibilityViolations(page);

      // The charts fill in from live samples, without a reload: the page loaded when it did.
      const chartsBy = Date.now() + ChartsWithinMilliseconds;
      for (const panelId of ["cpu", "memory", "network"]) {
        await expect
          .poll(() => hasLinesOfTwoPoints(page, panelId), {
            message: `every line of ${panelId} has two points`,
            timeout: timeUntil(chartsBy, `the lines of ${panelId}`),
          })
          .toBe(true);
      }
      expect(await page.evaluate(() => window.elohimTestRecord.loadedAt)).toBe(record.loadedAt);

      // Down: on Hosts, the Overview and the host's page, all open before the agent stops.
      const hostsPage = await context.newPage();
      await hostsPage.goto(`${hubOrigin}/hosts`);
      const tile = hostsPage.getByRole("listitem").filter({ hasText: "birch" });
      await expect(tile).toBeVisible();
      await expect(tile).not.toContainText("Down");
      const overviewPage = await context.newPage();
      await overviewPage.goto(hubOrigin);
      await expect(overviewPage.getByRole("heading", { name: "Hot spots" })).toBeVisible();
      await expect(overviewPage.getByText("Nothing needs attention.")).toBeVisible();

      const stoppedAt = Date.now();
      await stopAgent();
      const timeLeft = () =>
        timeUntil(stoppedAt + DownWithinMilliseconds, "every page to show the host down");
      await expect(headerState(page)).toHaveText("Down", { timeout: timeLeft() });
      await expect(tile).toContainText("Down", { timeout: timeLeft() });
      await expect(overviewPage.getByRole("listitem").filter({ hasText: "birch" })).toContainText(
        "Down",
        { timeout: timeLeft() },
      );
      expect(Date.now() - stoppedAt).toBeLessThanOrEqual(DownWithinMilliseconds);
      await expectNoAccessibilityViolations(page);
    });
    expectPageStayedWithinTheHub(watch, hubOrigin);
  }, "withRelease");
});
