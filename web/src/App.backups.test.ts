import { flushPromises } from "@vue/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import {
  type BackupsAnswer,
  exampleBackup,
  ExampleBackupName,
  exampleBackups,
  exampleBackupsWithoutAny,
  exampleReplacedData,
} from "./testing/exampleBackups";
import type { ScreenDataSources } from "./screens/dataSources";
import { stubResizeObserver } from "./testing/screenTesting";
import {
  type AppTab,
  AskOperation,
  AskStepOperation,
  createSessionHub,
  fieldAnswer,
  heldAnswer,
  jsonAnswer,
  openApp,
  openTab,
  problemAnswer,
  type SessionHub,
  stubWebSocket,
  unreachable,
  waitAnswer,
  WrongCodeText,
} from "./testing/sessionHub";
import { SettingsScreen } from "./testing/settingsScreen";
import { Birch, Maple } from "./testing/users";

// m2/backup AC-2, AC-12, AC-13, and of AC-5 "the page says why it failed": Settings →
// Backups in the whole app, with a session, against a fake hub.

const ReadOperation = "GET /api/v1/backups";
const BackUpOperation = "POST /api/v1/backups";
const RestoreOperation = "POST /api/v1/backups/restore";
const DeleteOperation = "DELETE /api/v1/backups/replaced-data";
const ReadSettingsOperation = "GET /api/v1/settings";
const VersionOperation = "GET /api/v1/version";
const ChangeSettingsOperation = "PATCH /api/v1/settings";

const RefetchMilliseconds = 5000;
/** The page asks again once before it takes a failed read for one. */
const RetryMilliseconds = 1000;
const Code = "123456";
/** What stands where a value is missing, with its words for a screen reader. */
const NoValueText = "—No value";
const DialogTitle = "Restore the backup of 20 Dec 2026, 18:40?";

let hub: SessionHub;
let tab: AppTab;
let backups: BackupsAnswer;
let includesHistory: boolean;
let retentionHours: number;

beforeEach(() => {
  vi.useFakeTimers({
    now: new Date("2026-12-28T09:30:00Z"),
    toFake: ["Date", "setTimeout", "clearTimeout", "setInterval", "clearInterval"],
  });
  stubResizeObserver();
  stubWebSocket();
  hub = createSessionHub(Maple);
  backups = exampleBackups({ replacedData: exampleReplacedData() });
  includesHistory = true;
  retentionHours = 720;
  hub.answers.set("GET /api/v1/screens/settings", () => jsonAnswer(200, SettingsScreen));
  hub.answers.set(ReadOperation, () => jsonAnswer(200, backups));
  hub.answers.set(ReadSettingsOperation, settingsAnswer);
  hub.answers.set(VersionOperation, () => jsonAnswer(200, { version: "v0.3.0" }));
  hub.answers.set(ChangeSettingsOperation, () => {
    includesHistory = !includesHistory;
    return settingsAnswer();
  });
  hub.answers.set(BackUpOperation, () => {
    backups = { ...backups, current: { kind: "backup", startedAt: "2026-12-28T09:30:00Z" } };
    return new Response(null, { status: 202 });
  });
  hub.answers.set(RestoreOperation, () => {
    startRestore();
    return new Response(null, { status: 202 });
  });
});

function settingsAnswer(): Response {
  return jsonAnswer(200, {
    backupIncludesMetricHistory: includesHistory,
    metricsTenMinuteRetentionHours: retentionHours,
  });
}

afterEach(() => {
  tab.close();
  document.body.innerHTML = "";
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

function startRestore() {
  const startedAt = "2026-12-28T09:30:00Z";
  backups = {
    ...backups,
    current: { kind: "restore", startedAt, restoredName: ExampleBackupName },
  };
}

async function pass(milliseconds: number) {
  await vi.advanceTimersByTimeAsync(milliseconds);
  await flushPromises();
}

async function open(answer: BackupsAnswer = backups, sources?: ScreenDataSources) {
  backups = answer;
  tab = await openApp(hub, "/settings?section=backups", sources);
  await flushPromises();
  await flushPromises();
}

/** The next time that the page asks, with what the hub has by then. */
async function readAgain(changes: Partial<BackupsAnswer> = {}) {
  backups = { ...backups, ...changes };
  await pass(RefetchMilliseconds);
}

const card = (id: string) => tab.wrapper.get(`[data-panel="${id}"]`);
const backUpCard = () => card("back-up").text();
/** What a screen reader is told beside Back up now. The switch has such a line too, before it. */
const backUpStatus = () => card("back-up").findAll("p[role=status]").at(-1)?.text();
const restoreCard = () => card("restore").text();
function banners(id: string): string[] {
  const texts: string[] = [];
  for (const banner of card(id).findAll("[data-banner]")) {
    const lines: string[] = [];
    for (const line of banner.findAll("p")) lines.push(line.text());
    texts.push(lines.join(" "));
  }
  return texts;
}

/** A button of a card, or of the dialog if none is named. */
function button(name: string, within: Element | null = dialog()): HTMLButtonElement {
  for (const candidate of within?.querySelectorAll("button") ?? [])
    if (candidate.textContent.trim() === name) return candidate;
  throw new Error(`no button "${name}" there`);
}
const backUpButton = () => button("Back up now", card("back-up").element);
const restoreButton = () => button("Restore", card("restore").element);
const deleteButton = () => button("Delete", card("restore").element);

function descriptionOf(described: Element): string {
  const texts: string[] = [];
  for (const id of (described.getAttribute("aria-describedby") ?? "").split(" "))
    texts.push(document.getElementById(id)?.textContent.trim() ?? "");
  return texts.join(" ").trim();
}

async function press(pressed: HTMLElement) {
  pressed.focus();
  pressed.click();
  await flushPromises();
}

const select = () => tab.wrapper.get<HTMLSelectElement>('[aria-label="Backup to restore"]');
async function choose(name: string) {
  await select().setValue(name);
}
function optionTexts(): string[] {
  const texts: string[] = [];
  for (const option of select().findAll("option")) {
    texts.push(
      `${option.text()}${option.attributes("disabled") === undefined ? "" : " (disabled)"}`,
    );
  }
  return texts;
}

const dialog = () => document.body.querySelector("[role=alertdialog]");
const dialogText = () => dialog()?.textContent.replaceAll(/\s+/g, " ") ?? "";
function codeField(): HTMLInputElement {
  const field = dialog()?.querySelector("input");
  if (!field) throw new Error("the dialog has no field");
  return field;
}
function type(text: string) {
  codeField().value = text;
  codeField().dispatchEvent(new Event("input"));
}
async function openDialog(name = ExampleBackupName) {
  await choose(name);
  await press(restoreButton());
}
async function send(text = Code) {
  type(text);
  await flushPromises();
  await press(button("Restore"));
  await flushPromises();
}

const cover = () => document.body.querySelector("[data-page-cover]");
const heading = () => tab.wrapper.get("h1").text();

/** Stops the hub, so that every request fails, or starts it with the answers from before. */
function setHubStopped(isStopped: boolean) {
  for (const operation of [ReadOperation, ReadSettingsOperation, AskOperation, AskStepOperation]) {
    const answer = hub.answers.get(operation);
    if (isStopped) {
      answersBeforeStop.set(operation, answer);
      hub.answers.set(operation, unreachable);
      continue;
    }
    const earlierAnswer = answersBeforeStop.get(operation);
    if (earlierAnswer === undefined) hub.answers.delete(operation);
    else hub.answers.set(operation, earlierAnswer);
  }
}
const answersBeforeStop = new Map<string, (() => Response | Promise<Response>) | undefined>();

/** The hub is back with the restored data, which has no session. */
function startRestoredHub(restored: { dataFrom: string; isReplacedData: boolean }) {
  setHubStopped(false);
  hub.signedInUser = undefined;
  hub.answers.set(ReadOperation, () => problemAnswer(401, "Unauthorized"));
  hub.answers.set(AskStepOperation, () => jsonAnswer(200, { restored }));
}

describe("the backup folder (AC-2)", () => {
  it("shows the kind of file system, the free space and the last backup", async () => {
    await open();
    expect(backUpCard()).toContain("Backup folderNetwork share (NFS)");
    expect(backUpCard()).toContain("Free1.8 TiB");
    expect(backUpCard()).toContain("Last backup27 Dec 2026, 09:12");
    expect(banners("back-up")).toEqual([]);
  });

  it.each([
    ["cifs", "Network share (SMB)"],
    ["ext4", "Disk (ext4)"],
    ["fuse.sshfs", "fuse.sshfs"],
  ])("calls %s %s", async (fileSystem, text) => {
    await open(exampleBackups({ folder: { ...exampleBackups().folder, fileSystem } }));
    expect(backUpCard()).toContain(`Backup folder${text}Free`);
  });

  it("warns if it's on the disk with the hub's data", async () => {
    await open(exampleBackups({ folder: { ...exampleBackups().folder, isOnDataDisk: true } }));
    expect(banners("back-up")).toEqual([
      "This folder is on the same disk as the hub's data. If that disk fails, both are lost. If it should be a network share or another disk, that isn't mounted.",
    ]);
    expect(descriptionOf(backUpButton())).toBe("");
  });

  it("has the line for compose.yaml while none is set up", async () => {
    await open(exampleBackupsWithoutAny({ state: "notSetUp" }));
    expect(backUpCard()).toContain("The hub has no backup folder yet. Add this line");
    expect(card("back-up").get("pre").text()).toBe(
      '- "/mnt/elohim:/var/lib/elohim-hub-backup:rslave"',
    );
    expect(descriptionOf(backUpButton())).toBe("The hub has no backup folder yet.");
    expect(select().element.disabled).toBe(true);
    expect(descriptionOf(restoreButton())).toBe("There's nothing to restore.");
  });

  // AC-15: the page for users, as it was when the hub's version was released. Without a release's
  // version, as in development, it's the newest.
  it.each([
    ["notSetUp", "v0.3.0", "v0.3.0"],
    ["missing", "v0.3.0-beta.1", "v0.3.0-beta.1"],
    ["missing", "dev", "main"],
  ] as const)(
    "links to the page about backups while it's %s, for %s",
    async (state, version, revision) => {
      hub.answers.set(VersionOperation, () => jsonAnswer(200, { version }));
      await open(exampleBackupsWithoutAny({ state }));
      const link = card("back-up").get("a");
      expect(link.text()).toBe("Backing up the hub");
      expect(link.attributes()).toMatchObject({
        href: `https://github.com/joshuareeves/elohim/blob/${revision}/docs/backing-up-the-hub.md`,
        rel: "noopener noreferrer",
        target: "_blank",
      });
    },
  );

  it("links to the newest page about backups if the hub doesn't tell its version", async () => {
    hub.answers.set(VersionOperation, unreachable);
    await open(exampleBackupsWithoutAny({ state: "notSetUp" }));
    expect(card("back-up").get("a").attributes("href")).toContain("/blob/main/docs/");
  });

  it("names the setting instead for a hub outside a container", async () => {
    await open({ ...exampleBackupsWithoutAny({ state: "notSetUp" }), isHubInContainer: false });
    expect(backUpCard()).toContain("Name one with --backup-dir or ELOHIM_BACKUP_DIR");
    expect(card("back-up").find("pre").exists()).toBe(false);
  });

  it("has the command that makes the folder while that is missing, for the hub's own user", async () => {
    await open({ ...exampleBackupsWithoutAny({ state: "missing" }), hubUserId: 10_555 });
    expect(banners("back-up")[0]).toContain('The folder "backups" is missing');
    expect(card("back-up").get("pre").text()).toBe(
      "install -d -o 10555 -g 10555 -m 0700 /mnt/elohim/backups",
    );
    expect(descriptionOf(backUpButton())).toBe("The backup folder is missing.");
  });

  it.each([
    {
      folder: { state: "readOnly", isPermissionMissing: true } as const,
      text: "The hub can't write to the backup folder. If it's a network share or another disk, check that it's on and mounted. The backups show again by themselves once it is. The user with the number 10443 has to be allowed to write to it.",
      reason: "The hub can't write to the backup folder.",
    },
    {
      folder: { state: "unreadable", reason: "input/output error" } as const,
      text: "The hub can't read the backup folder. If it's a network share or another disk, check that it's on and mounted. The reason: input/output error.",
      reason: "The hub can't read the backup folder.",
    },
    {
      folder: { state: "unanswered" } as const,
      text: "The backup folder doesn't answer. If it's on a network share, check that the share can be reached. If its disk was asleep, the backups show in a moment.",
      reason: "The backup folder doesn't answer.",
    },
  ])("says what is wrong with one that is $folder.state", async ({ folder, text, reason }) => {
    await open(exampleBackupsWithoutAny(folder));
    expect(banners("back-up")).toEqual([text]);
    expect(descriptionOf(backUpButton())).toBe(reason);
    expect(backUpCard()).not.toContain("No backups yet");
  });

  it.each([
    [
      { state: "unreadable", isPermissionMissing: true } as const,
      "The hub can't read the backup folder. If it's a network share or another disk, check that it's on and mounted. The user with the number 10443 has to be allowed to read it.",
    ],
    [
      { state: "unreadable" } as const,
      "The hub can't read the backup folder. If it's a network share or another disk, check that it's on and mounted.",
    ],
    [
      { state: "readOnly", reason: "read-only file system." } as const,
      "The hub can't write to the backup folder. If it's a network share or another disk, check that it's on and mounted. The backups show again by themselves once it is. The reason: read-only file system.",
    ],
  ])("says what it knows of the cause: %j", async (folder, text) => {
    await open(exampleBackupsWithoutAny(folder));
    expect(banners("back-up")).toEqual([text]);
  });

  it("has no command for a folder that is missing outside a container", async () => {
    await open({ ...exampleBackupsWithoutAny({ state: "missing" }), isHubInContainer: false });
    expect(banners("back-up")).toEqual([
      "The backup folder is missing. If it's on another disk or a share, mount that first.",
    ]);
    expect(card("back-up").find("pre").exists()).toBe(false);
  });

  it("has a dash for what the hub doesn't know of it", async () => {
    await open(exampleBackupsWithoutAny());
    const facts: string[] = [];
    for (const fact of card("back-up").findAll("dd")) facts.push(fact.text());
    expect(facts).toEqual([NoValueText, NoValueText, NoValueText]);
  });

  it("still restores the backups in one that can only be read", async () => {
    const folder = { ...exampleBackups().folder, state: "readOnly" } as const;
    await open(exampleBackups({ folder }));
    expect(banners("back-up")[0]).toContain("Its backups can still be restored.");
    await choose(ExampleBackupName);
    expect(descriptionOf(restoreButton())).toBe("");
  });

  it("follows a share that comes back, without a reload", async () => {
    await open(exampleBackupsWithoutAny({ state: "readOnly" }));
    await readAgain(exampleBackups());
    expect(banners("back-up")).toEqual([]);
    expect(backUpCard()).toContain("20 Dec 2026, 18:40");
  });

  it("says that an earlier backup still waits for it, which keeps only the folder's from being used", async () => {
    const folder = { ...exampleBackups().folder, isStuck: true };
    await open(exampleBackups({ folder, replacedData: exampleReplacedData() }));
    const text =
      "An earlier backup or restore is still waiting for the backup folder. Until that has ended, no other one can use it.";
    expect(banners("back-up")).toEqual([text]);
    expect(descriptionOf(backUpButton())).toBe(text);
    await choose(ExampleBackupName);
    expect(descriptionOf(restoreButton())).toBe(text);
    await choose("replaced-data");
    expect(descriptionOf(restoreButton())).toBe("");
  });
});

describe("the list of backups (AC-12)", () => {
  const rowTexts = () => {
    const texts: string[] = [];
    for (const row of card("back-up").findAll("tbody tr")) {
      const cells: string[] = [];
      for (const cell of row.findAll("th, td")) cells.push(cell.text());
      texts.push(cells.join(" | "));
    }
    return texts;
  };

  it("has each backup's time, version, size and whether it has the history", async () => {
    await open();
    expect(rowTexts()).toEqual([
      "27 Dec 2026, 09:12 | v0.1.0-beta.1 | 403 MiB | Included",
      "20 Dec 2026, 18:40 | v0.1.0-beta.1 | 371 MiB | Included",
      "14 Dec 2026, 21:05 | v0.1.0-beta.1 | 6.0 MiB | Not included",
    ]);
    expect(optionTexts()).toEqual([
      "Choose a backup",
      "27 Dec 2026, 09:12 · v0.1.0-beta.1 · 403 MiB",
      "20 Dec 2026, 18:40 · v0.1.0-beta.1 · 371 MiB",
      "14 Dec 2026, 21:05 · v0.1.0-beta.1 · 6.0 MiB · no metric history",
      "Before the restore on 21 Dec 2026, 10:15 · v0.1.0-beta.1 · 398 MiB",
    ]);
  });

  it("says why one can't be restored here, there and in the list to choose from", async () => {
    await open(
      exampleBackups({
        backups: [
          exampleBackup({ name: "newer", problem: "newerVersion", hubVersion: "v0.2.0" }),
          exampleBackup({ name: "cut", problem: "incomplete", metricHistory: "unknown" }),
          exampleBackup({ name: "other", problem: "otherMasterKey", masterKeyId: "KEYID" }),
          exampleBackup({ name: "unnamed", problem: "otherMasterKey" }),
        ],
      }),
    );
    expect(rowTexts()).toEqual([
      "20 Dec 2026, 18:40 | v0.2.0 | 371 MiB | Included",
      "Can't be restored here: it's from a newer version of the hub.",
      "20 Dec 2026, 18:40 | v0.1.0-beta.1 | 371 MiB | Unknown",
      "Can't be restored: it's incomplete.",
      "20 Dec 2026, 18:40 | v0.1.0-beta.1 | 371 MiB | Included",
      "Can't be restored here: it needs the master key with the ID KEYID, which the hub doesn't have. The command elohim-hub restore can restore it: it asks for that key.",
      "20 Dec 2026, 18:40 | v0.1.0-beta.1 | 371 MiB | Included",
      "Can't be restored here: it needs another master key, which the hub doesn't have. The command elohim-hub restore can restore it: it asks for that key.",
    ]);
    const facts = "20 Dec 2026, 18:40 · v0.1.0-beta.1 · 371 MiB · can't be restored here";
    expect(optionTexts()).toEqual([
      "Choose a backup",
      "20 Dec 2026, 18:40 · v0.2.0 · 371 MiB · can't be restored here: from a newer version (disabled)",
      `${facts}: incomplete (disabled)`,
      `${facts}: needs another master key (disabled)`,
      `${facts}: needs another master key (disabled)`,
    ]);
  });

  it("names the files that the hub can't read, as text", async () => {
    const name = "elohim-backup-<b>x</b>.tar";
    await open(
      exampleBackups({ backups: [], unreadableFiles: [{ name, reason: "permission denied" }] }),
    );
    expect(backUpCard()).toContain(`${name}: permission denied`);
    expect(card("back-up").find("b").exists()).toBe(false);
    expect(backUpCard()).not.toContain("No backups yet");
    expect(optionTexts()).toContain(`${name} · can't be read (disabled)`);
  });

  it("shows the newest 10 of many, and says that there are more than the hub lists", async () => {
    const twelveBackups = [];
    for (let count = 0; count < 12; count += 1)
      twelveBackups.push(exampleBackup({ name: String(count) }));
    await open(exampleBackups({ backups: twelveBackups, hasMoreBackups: true }));
    expect(rowTexts()).toHaveLength(10);
    expect(backUpCard()).toContain("The list ends at the newest 1000 files.");
    await press(button("Show all", card("back-up").element));
    expect(rowTexts()).toHaveLength(12);
    await press(button("Show only the newest", card("back-up").element));
    expect(rowTexts()).toHaveLength(10);
  });

  it("says that there are none only once it was read", async () => {
    await open({ ...exampleBackupsWithoutAny(), isListOld: true });
    expect(backUpCard()).toContain("The list of the backups is still being read.");
    expect(backUpCard()).not.toContain("No backups yet.");
    await readAgain({ isListOld: false });
    expect(backUpCard()).toContain("No backups yet.");
    await readAgain({ ...exampleBackups(), isListOld: true });
    expect(backUpCard()).toContain("Until then, this is the one from before.");
    expect(rowTexts()).toHaveLength(3);
  });
});

describe("the state of the backups in a shape that the page can't read", () => {
  it.each([
    ["no answer", undefined],
    ["an unknown state of the folder", { ...exampleBackups(), folder: { state: "melted" } }],
    ["a backup without a time", { ...exampleBackups(), backups: [{ name: "x" }] }],
    ["an unknown run", { ...exampleBackups(), current: { kind: "nap", startedAt: "" } }],
    ["replaced data without a size", { ...exampleBackups(), replacedData: { hubVersion: "v1" } }],
    ["a failure without a reason", { ...exampleBackups(), lastFailure: { kind: "backup" } }],
    [
      "a failure with an empty reason",
      {
        ...exampleBackups(),
        lastFailure: { kind: "backup", failedAt: "2026-12-28T09:22:00Z", reason: "" },
      },
    ],
    ["a last backup at no time", { ...exampleBackups(), lastBackupAt: "yesterday" }],
  ])("says so for %s", async (_, answer) => {
    hub.answers.set(ReadOperation, () => jsonAnswer(200, answer ?? null));
    await open();
    for (const text of [backUpCard(), restoreCard()])
      expect(text).toContain("The hub sent the state of the backups in a shape the UI can't read.");
  });
});

describe("the switch for the metric history", () => {
  const historySwitch = () => card("back-up").get("[role=switch]");

  it("says what it means, and acts at once", async () => {
    await open();
    expect(backUpCard()).toContain(
      "The charts' last 30 days, now 386 MiB. Without it, a restored hub starts with empty charts.",
    );
    expect(historySwitch().attributes("aria-checked")).toBe("true");
    await press(historySwitch().element as HTMLElement);
    expect(historySwitch().attributes("aria-checked")).toBe("false");
    const changeRequest = hub.requests.find(
      ({ operation }) => operation === ChangeSettingsOperation,
    );
    expect(changeRequest?.body).toEqual({ backupIncludesMetricHistory: false });
  });

  it.each([
    [24, "24 hours"],
    [36, "36 hours"],
    [48, "2 days"],
    [2160, "90 days"],
  ])("has the length of the history from the hub's setting: %i hours", async (hours, length) => {
    retentionHours = hours;
    await open();
    expect(backUpCard()).toContain(`The charts' last ${length}, now 386 MiB.`);
  });

  it.each([
    [true, "Couldn't turn it off. Couldn't reach the hub."],
    [false, "Couldn't turn it on. Couldn't reach the hub."],
  ])("goes back to %s, and says why, if the hub doesn't take it", async (isOn, text) => {
    includesHistory = isOn;
    await open();
    hub.answers.set(ChangeSettingsOperation, unreachable);
    await press(historySwitch().element as HTMLElement);
    expect(historySwitch().attributes("aria-checked")).toBe(String(isOn));
    expect(backUpCard()).toContain(text);
  });

  it("can't be used without a backup folder", async () => {
    await open(exampleBackupsWithoutAny({ state: "notSetUp" }));
    expect(descriptionOf(historySwitch().element)).toContain("The hub has no backup folder yet.");
  });

  it.each([
    [
      "an answer without it",
      () => jsonAnswer(200, { metricsTenMinuteRetentionHours: 720 }),
      "The hub sent it in a shape the UI can't read.",
    ],
    [
      "an answer without the length of the history",
      () => jsonAnswer(200, { backupIncludesMetricHistory: true }),
      "The hub sent it in a shape the UI can't read.",
    ],
    ["no answer", unreachable, "Couldn't reach the hub."],
  ])("shows as a part that failed to load after %s", async (_, answer, reason) => {
    hub.answers.set(ReadSettingsOperation, answer);
    await open();
    await pass(RetryMilliseconds);
    expect(card("back-up").find("[role=switch]").exists()).toBe(false);
    const failedPart = card("back-up").get("[role=alert]");
    expect(failedPart.get("h3").text()).toBe("Include metric history");
    expect(failedPart.get("p").text()).toBe(`Couldn't load. ${reason}`);
    expect(failedPart.classes()).toContain("bg-warning-tint");
    // The rest of the card isn't affected.
    expect(descriptionOf(backUpButton())).toBe("");
    hub.answers.set(ReadSettingsOperation, settingsAnswer);
    await press(button("Retry", card("back-up").element));
    expect(card("back-up").find("[role=alert]").exists()).toBe(false);
    expect(historySwitch().attributes("aria-checked")).toBe("true");
  });
});

describe("backing up", () => {
  it("is one request, and shows until the backup is there", async () => {
    await open();
    await press(backUpButton());
    await press(backUpButton());
    expect(hub.count(BackUpOperation)).toBe(1);
    expect(backUpStatus()).toBe("Backing up…");
    expect(descriptionOf(backUpButton())).toBe("A backup is running.");
    await choose(ExampleBackupName);
    expect(descriptionOf(restoreButton())).toBe("A backup is running.");
    expect(descriptionOf(deleteButton())).toBe("A backup is running.");

    await readAgain({ current: undefined, lastBackupAt: "2026-12-28T09:30:00Z" });
    expect(backUpStatus()).toBe("The backup is done.");
    expect(descriptionOf(backUpButton())).toBe("");
  });

  it("can't be asked for again before the page knows what became of the first", async () => {
    await open();
    const heldReading = heldAnswer();
    hub.answers.set(ReadOperation, heldReading.answer);
    await press(backUpButton());
    await press(backUpButton());
    expect(hub.count(BackUpOperation)).toBe(1);
    expect(backUpStatus()).toBe("Backing up…");
    // A backup can also have ended by the first time that the page reads again.
    await pass(100);
    heldReading.give(
      jsonAnswer(200, { ...backups, current: undefined, lastBackupAt: "2026-12-28T09:30:00Z" }),
    );
    await flushPromises();
    expect(backUpStatus()).toBe("The backup is done.");
  });

  it("shows one that somebody else began, and why it failed (AC-5)", async () => {
    await open();
    await readAgain({ current: { kind: "backup", startedAt: "2026-12-28T09:29:00Z" } });
    expect(descriptionOf(backUpButton())).toBe("A backup is running.");
    await readAgain({
      current: undefined,
      lastFailure: {
        kind: "backup",
        startedAt: "2026-12-28T09:29:00Z",
        failedAt: "2026-12-28T09:30:05Z",
        reason: "the <i>share</i> is full",
      },
    });
    expect(banners("back-up")).toEqual([
      "The backup failed on 28 Dec 2026, 09:30: the <i>share</i> is full.",
    ]);
    expect(banners("restore")).toEqual([]);
    expect(backUpStatus()).toBe("");
  });

  it("isn't done if it was running as the page opened, and then failed (AC-5)", async () => {
    await open({ ...backups, current: { kind: "backup", startedAt: "2026-12-28T09:29:00Z" } });
    expect(backUpStatus()).toBe("Backing up…");
    await readAgain({ current: undefined });
    expect(backUpStatus()).toBe("");
  });

  it("says why the hub wouldn't begin, in the hub's words (AC-5)", async () => {
    await open();
    const detail = "Another backup or restore is running. Try again when it has ended.";
    hub.answers.set(BackUpOperation, () => problemAnswer(409, "Conflict", { detail }));
    await press(backUpButton());
    expect(backUpStatus()).toBe(`Couldn't start the backup. ${detail}`);
  });
});

describe("the choice of what to restore (AC-12)", () => {
  it("is needed first", async () => {
    await open();
    expect(descriptionOf(restoreButton())).toBe("Choose a backup first.");
    await press(restoreButton());
    expect(dialog()).toBeNull();
  });

  it("stays while the page reads again", async () => {
    await open();
    await choose(ExampleBackupName);
    const newestBackup = exampleBackup({ name: "newest", createdAt: "2026-12-28T09:00:00Z" });
    await readAgain({ backups: [newestBackup, ...backups.backups] });
    expect(select().element.value).toBe(ExampleBackupName);
    expect(descriptionOf(restoreButton())).toBe("");
  });

  it("can't be restored any more once it's gone, and can again once it's back", async () => {
    await open();
    await choose(ExampleBackupName);
    const { backups: backupsBefore } = backups;
    await readAgain({ backups: backupsBefore.slice(0, 1) });
    expect(restoreCard()).toContain("What you chose can't be restored any more. Choose again.");
    expect(descriptionOf(restoreButton())).toBe("What you chose can't be restored any more.");
    await press(restoreButton());
    expect(dialog()).toBeNull();
    await readAgain({ backups: backupsBefore });
    expect(select().element.value).toBe(ExampleBackupName);
    expect(descriptionOf(restoreButton())).toBe("");
  });
});

describe("the dialog before a restore (AC-12)", () => {
  it("says what happens, and has the focus on the code", async () => {
    await open();
    await openDialog();
    expect(dialogText()).toContain(DialogTitle);
    for (const sentence of [
      "All settings, users, hosts and the audit log go back to that time, and so do the charts if the backup has them. The hub restarts, and everybody has to sign in again.",
      "Sign in with the password and the authenticator that you had then.",
      "Hosts whose agent got a new certificate since then need a new token afterwards.",
    ])
      expect(dialogText()).toContain(sentence);
    expect(document.activeElement).toBe(codeField());
    expect(codeField().autocomplete).toBe("one-time-code");
  });

  it("sends the chosen backup and the code, without its spaces, once", async () => {
    await open();
    await openDialog();
    const heldRestore = heldAnswer();
    hub.answers.set(RestoreOperation, heldRestore.answer);
    await send("123 456");
    await press(button("Restore"));
    expect(hub.count(RestoreOperation)).toBe(1);
    expect(hub.requests.at(-1)?.body).toEqual({ name: ExampleBackupName, code: Code });
    // Nothing keeps it, not even the field.
    expect(codeField().value).toBe("");

    // What comes of it shows here, so nothing closes it meanwhile.
    await press(button("Cancel"));
    document.activeElement?.dispatchEvent(
      new KeyboardEvent("keydown", { key: "Escape", bubbles: true }),
    );
    await flushPromises();
    expect(dialog()).not.toBeNull();
    startRestore();
    heldRestore.give(new Response(null, { status: 202 }));
    await flushPromises();
    await flushPromises();
    expect(dialog()).toBeNull();
    expect(restoreCard()).toContain(
      "Restoring the backup of 20 Dec 2026, 18:40. The hub restarts by itself then.",
    );
    expect(descriptionOf(restoreButton())).toBe("A restore is running.");
    expect(descriptionOf(backUpButton())).toBe("A restore is running.");
  });

  it("restores the replaced data by its own name", async () => {
    await open();
    await openDialog("replaced-data");
    expect(dialogText()).toContain(
      "Restore the data from before the restore on 21 Dec 2026, 10:15?",
    );
    expect(dialogText()).toContain("and so do the charts. The hub restarts");
    await send();
    expect(hub.requests.find(({ operation }) => operation === RestoreOperation)?.body).toEqual({
      name: "replaced-data",
      code: Code,
    });
  });

  it("closes with Cancel and Escape, and sends nothing", async () => {
    await open();
    await openDialog();
    await press(button("Cancel"));
    expect(dialog()).toBeNull();
    await press(restoreButton());
    codeField().dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    await flushPromises();
    expect(dialog()).toBeNull();
    expect(hub.count(RestoreOperation)).toBe(0);
  });

  it.each(["ABCD-EFGH-IJKL-MNOP", "12345", "1234567"])(
    "refuses %s, as a recovery code, without sending it",
    async (typed) => {
      await open();
      await openDialog();
      await send(typed);
      expect(descriptionOf(codeField())).toBe(
        "Enter the 6 digits from your authenticator app. A recovery code doesn't work here.",
      );
      expect(hub.count(RestoreOperation)).toBe(0);
    },
  );

  it("says that a code is wrong, at the field, which is empty and has the focus", async () => {
    await open();
    await openDialog();
    hub.answers.set(RestoreOperation, () => fieldAnswer("/code", WrongCodeText));
    await send();
    expect(descriptionOf(codeField())).toBe(WrongCodeText);
    expect(codeField().value).toBe("");
    expect(document.activeElement).toBe(codeField());
    expect(restoreCard()).not.toContain("Restoring");
  });

  it("counts a wait down after too many wrong codes", async () => {
    await open();
    await openDialog();
    hub.answers.set(RestoreOperation, () => waitAnswer(60, undefined, true));
    await send();
    expect(dialogText()).toContain("Too many codes were wrong. Try again in 1 minute.");
    await pass(15_000);
    expect(dialogText()).toContain("Try again in 45 seconds.");
  });

  it("says that the role doesn't allow it, if the page didn't know of that yet", async () => {
    await open();
    await openDialog();
    const detail = "Your role doesn't allow this.";
    hub.answers.set(RestoreOperation, () => problemAnswer(403, "Forbidden", { detail }));
    await send();
    expect(dialog()?.querySelector("[data-attempt-failure]")?.textContent.trim()).toBe(
      `The hub answered 403 Forbidden: ${detail}`,
    );
    expect(restoreCard()).not.toContain("Restoring");
  });

  it("says that the hub refused even if it has no words for why", async () => {
    await open();
    await openDialog();
    hub.answers.set(RestoreOperation, () => problemAnswer(409, "Conflict", { detail: "" }));
    await send();
    expect(dialog()?.querySelector("[data-attempt-failure]")?.textContent.trim()).toBe(
      "The hub answered 409 Conflict.",
    );
  });

  it.each([404, 409])("says why the hub won't, in its words, for a %i", async (status) => {
    await open();
    await openDialog();
    hub.answers.set(RestoreOperation, () => problemAnswer(status, "No", { detail: "Not now." }));
    await send();
    expect(dialog()?.querySelector("[data-attempt-failure]")?.textContent.trim()).toBe("Not now.");
  });

  it("survives that the page reads again, with what was typed", async () => {
    await open();
    await openDialog();
    type("123");
    await readAgain({ metricHistorySize: 1 });
    expect(codeField().value).toBe("123");
    expect(document.activeElement).toBe(codeField());
    expect(dialogText()).toContain(DialogTitle);
  });

  it("can't restore a backup that has gone meanwhile, or while something runs", async () => {
    await open();
    await openDialog();
    type(Code);
    const { backups: backupsBefore } = backups;
    await readAgain({ backups: backupsBefore.slice(0, 1) });
    expect(dialogText()).toContain("What you chose can't be restored any more.");
    await press(button("Restore"));
    dialog()?.querySelector("form")?.requestSubmit();
    await flushPromises();
    await readAgain({
      backups: backupsBefore,
      current: { kind: "backup", startedAt: "2026-12-28T09:30:00Z" },
    });
    expect(descriptionOf(button("Restore"))).toBe("A backup is running.");
    await press(button("Restore"));
    expect(hub.count(RestoreOperation)).toBe(0);
    await readAgain({ current: undefined });
    expect(codeField().value).toBe(Code);
    await press(button("Restore"));
    expect(hub.count(RestoreOperation)).toBe(1);
  });
});

describe("a restore that runs", () => {
  it.each([
    ["the backup's time", ExampleBackupName, "the backup of 20 Dec 2026, 18:40"],
    [
      "that it's the replaced data",
      "replaced-data",
      "the data from before the restore on 21 Dec 2026, 10:15",
    ],
    ["the name of a backup that is gone", "gone.tar", "gone.tar"],
    ["nothing more if the hub has no name for it", undefined, "the hub"],
    ["nothing more for an empty name", "", "the hub"],
  ])("says %s", async (_, restoredName, subject) => {
    const startedAt = "2026-12-28T09:30:00Z";
    await open({ ...backups, current: { kind: "restore", startedAt, restoredName } });
    // Whatever is chosen here: it can be somebody else's restore.
    expect(restoreCard()).toContain(`Restoring ${subject}. The hub restarts by itself then.`);
    await choose("elohim-backup-20261227T091200Z-v0.1.0-beta.1.tar");
    expect(restoreCard()).toContain(`Restoring ${subject}. The hub restarts by itself then.`);
  });

  it("says what was asked for here until the page has read again", async () => {
    await open();
    await openDialog();
    hub.answers.set(ReadOperation, () => new Promise(() => undefined));
    await send();
    expect(restoreCard()).toContain("Restoring the backup of 20 Dec 2026, 18:40.");
  });
});

describe("what nobody foresaw", () => {
  const broken = () => Promise.reject(new TypeError("broken"));

  beforeEach(() => {
    vi.spyOn(console, "error").mockImplementation(() => undefined);
  });

  it("shows without its own words, which are for the console", async () => {
    const { sources } = openTab(hub);
    await open(backups, {
      ...sources,
      createBackup: broken,
      deleteReplacedData: broken,
      saveOperation: broken,
    });
    await press(backUpButton());
    expect(backUpStatus()).toBe("Couldn't start the backup. Something went wrong.");
    await press(card("back-up").get("[role=switch]").element as HTMLElement);
    expect(backUpCard()).toContain("Couldn't turn it off. Something went wrong.");
    await press(deleteButton());
    await press(button("Delete"));
    expect(restoreCard()).toContain("Couldn't delete it. Something went wrong.");
    expect(document.body.textContent).not.toContain("broken");
    expect(console.error).toHaveBeenCalledTimes(3);
  });

  it("is the reason why the switch isn't there", async () => {
    const { sources } = openTab(hub);
    await open(backups, {
      ...sources,
      fetchOperation: (request, signal) =>
        request.operation === "getSettings" ? broken() : sources.fetchOperation(request, signal),
    });
    await pass(RetryMilliseconds);
    expect(card("back-up").get("[role=alert]").text()).toContain(
      "Couldn't load. Something went wrong loading it.",
    );
  });
});

describe("a restore that failed (AC-5)", () => {
  const failure = {
    kind: "restore",
    startedAt: "2026-12-28T09:20:00Z",
    failedAt: "2026-12-28T09:22:00Z",
    restoredName: ExampleBackupName,
    reason: "the backup was changed",
  } as const;
  const failureText = "The restore failed on 28 Dec 2026, 09:22: the backup was changed.";

  it("says why, and that nothing has changed", async () => {
    await open(exampleBackups({ lastFailure: failure }));
    expect(banners("restore")).toEqual([`${failureText} The hub's data is as it was.`]);
    expect(banners("back-up")).toEqual([]);
  });

  const Mebibyte = 1024 * 1024;
  const lastWorkingText =
    "The hub hasn't started properly with its current data yet, so it isn't known whether that works. Deleting the replaced data could delete the only copy that works.";
  it.each([
    [
      "how much the replaced data takes up",
      { replacedDataSize: 398 * Mebibyte, isReplacedDataLastWorking: false },
      "The data that the last restore replaced takes up 398 MiB. If you don't need it any more, delete it below and try again.",
    ],
    [
      "that it may be the only copy that works",
      { replacedDataSize: 398 * Mebibyte, isReplacedDataLastWorking: true },
      `The data that the last restore replaced takes up 398 MiB. ${lastWorkingText} If you don't need it any more, delete it below and try again.`,
    ],
    [
      "why the hub can't delete it",
      {
        replacedDataSize: 398 * Mebibyte,
        isReplacedDataLastWorking: false,
        deletionProblem: "its note is damaged",
      },
      "The data that the last restore replaced takes up 398 MiB. The hub can't delete it: its note is damaged.",
    ],
    [
      "nothing of it if there is none",
      { replacedDataSize: 0, isReplacedDataLastWorking: false },
      "",
    ],
  ])("for want of space says %s", async (_, missingSpace, text) => {
    await open(exampleBackups({ lastFailure: { ...failure, missingSpace } }));
    expect(banners("restore")).toEqual([
      `${failureText} The hub's data is as it was. ${text}`.trim(),
    ]);
  });
});

describe("the replaced data", () => {
  const confirmDeletion = async () => {
    await press(deleteButton());
    await press(button("Delete"));
    await flushPromises();
  };

  it("shows with its size, also without a backup folder", async () => {
    await open({
      ...exampleBackupsWithoutAny({ state: "notSetUp" }),
      replacedData: exampleReplacedData(),
    });
    expect(restoreCard()).toContain("Data from before the restore on 21 Dec 2026, 10:15");
    expect(restoreCard()).toContain(
      "Kept on the hub's disk, 398 MiB. The next restore replaces it.",
    );
    await choose("replaced-data");
    expect(descriptionOf(restoreButton())).toBe("");
  });

  it.each([
    [
      "it needs another key",
      { problem: "otherMasterKey", masterKeyId: "KEYID" } as const,
      "Can't be restored here: it needs the master key with the ID KEYID, which the hub doesn't have. The command elohim-hub restore can restore it: it asks for that key.",
    ],
    [
      "it needs a key that nobody knows",
      { problem: "otherMasterKey" } as const,
      "Can't be restored here: it needs another master key, which the hub doesn't have.",
    ],
    [
      "the key file is mounted",
      { problem: "masterKeyFileMounted", masterKeyId: "KEYID" } as const,
      "Can't be restored here: it needs the master key with the ID KEYID, and the hub's key file is mounted from outside, such as a Docker secret. Put that key there, and then restore this data with the command elohim-hub restore.",
    ],
    [
      "the key file is mounted and nobody knows which key it needs",
      { problem: "masterKeyFileMounted", masterKeyId: "" } as const,
      "Can't be restored here: it needs another master key, and the hub's key file is mounted from outside, such as a Docker secret. Put that key there, and then restore this data with the command elohim-hub restore.",
    ],
    [
      // m2/upgrade, AC 4
      "it's from a newer version",
      { problem: "newerVersion", hubVersion: "v0.2.0" } as const,
      "Can't be restored here: it's from v0.2.0, which is newer than this hub. The command elohim-hub restore can restore it. Then start v0.2.0 again.",
    ],
    ["of nothing that is known", { problem: "other" } as const, "Can't be restored here."],
    [
      "of something else",
      { problem: "other", reason: "the key file is broken" } as const,
      "Can't be restored here: the key file is broken.",
    ],
  ])("can't be restored because %s, but deleted", async (_, changes, text) => {
    const replacedData = exampleReplacedData(changes);
    await open(exampleBackups({ replacedData }));
    expect(restoreCard()).toContain(text);
    expect(optionTexts().at(-1)).toBe(
      `Before the restore on 21 Dec 2026, 10:15 · ${replacedData.hubVersion} · 398 MiB · can't be restored here (disabled)`,
    );
    expect(descriptionOf(deleteButton())).toBe("");
  });

  it("that is damaged has no row, and the hub's reason", async () => {
    await open(exampleBackups({ replacedDataProblem: "the note is damaged" }));
    expect(banners("restore")).toEqual([
      "The hub can't use the data that the last restore replaced: the note is damaged.",
    ]);
    expect(card("restore").find("[data-replaced-data]").exists()).toBe(false);
  });

  it("is deleted once that is confirmed, and the focus goes on to what is left", async () => {
    await open();
    hub.answers.set(DeleteOperation, () => {
      backups = { ...backups, replacedData: undefined };
      return new Response(null, { status: 204 });
    });
    await press(deleteButton());
    expect(dialogText()).toContain("Delete the data from before the restore?");
    expect(dialogText()).toContain("The hub can't go back to it then. This can't be undone.");
    await press(button("Cancel"));
    expect(hub.count(DeleteOperation)).toBe(0);
    await confirmDeletion();
    await pass(100);
    expect(hub.count(DeleteOperation)).toBe(1);
    expect(card("restore").find("[data-replaced-data]").exists()).toBe(false);
    expect(document.activeElement).toBe(restoreButton());
  });

  it("warns, there and in the question, if it can be the only copy that works", async () => {
    await open(exampleBackups({ replacedData: exampleReplacedData({ isLastWorking: true }) }));
    const text = "Deleting the replaced data could delete the only copy that works.";
    expect(restoreCard()).toContain(text);
    await press(deleteButton());
    expect(dialogText()).toContain(text);
  });

  it("says why it couldn't be deleted, but not if somebody else was faster", async () => {
    await open();
    hub.answers.set(DeleteOperation, () => problemAnswer(409, "Conflict", { detail: "Not now." }));
    await confirmDeletion();
    expect(restoreCard()).toContain("Couldn't delete it. Not now.");
    hub.answers.set(DeleteOperation, () => problemAnswer(404, "Not Found", { detail: "None." }));
    await confirmDeletion();
    expect(restoreCard()).not.toContain("Couldn't delete it");
  });
});

describe("the restart for a restore (AC-13)", () => {
  const RestoredBackup = { dataFrom: "2026-12-20T18:40:00Z", isReplacedData: false };
  const SignInNote =
    "This hub was restored to 20 Dec 2026, 18:40. Sign in with the password and the authenticator that you had then.";
  const shownError = () => /couldn't|out of date|isn't available/i.exec(document.body.textContent);

  it("ends on the sign-in page, which says what was restored, without an error in between", async () => {
    await open();
    await openDialog();
    await send();
    setHubStopped(true);
    let sawCover = false;
    // In steps, since nothing may flash up either.
    for (let step = 0; step < 120; step += 1) {
      await pass(100);
      if (cover() === null) expect(shownError()).toBeNull();
      else {
        sawCover = true;
        expect(cover()?.textContent).toContain("The hub is restarting…");
      }
    }
    expect(sawCover).toBe(true);
    expect(cover()).not.toBeNull();
    startRestoredHub(RestoredBackup);
    await pass(2000);
    expect(cover()).toBeNull();
    expect(heading()).toBe("Sign in");
    expect(tab.wrapper.get("[data-entry-note]").text()).toContain(SignInNote);
  });

  it("ends on a sign-in page with other words for replaced data", async () => {
    await open({ ...backups, current: { kind: "restore", startedAt: "2026-12-28T09:30:00Z" } });
    setHubStopped(true);
    await pass(RefetchMilliseconds);
    startRestoredHub({ dataFrom: "2026-12-21T10:15:00Z", isReplacedData: true });
    await pass(2000);
    expect(tab.wrapper.get("[data-entry-note]").text()).toBe(
      "Your session has ended. Anything that wasn't saved is lost. This hub was restored to the data that it had until 21 Dec 2026, 10:15. Sign in with the password and the authenticator that you had then.",
    );
  });

  it("covers the page also if the hub stopped before the page had seen the restore run", async () => {
    await open();
    await openDialog();
    hub.answers.set(RestoreOperation, () => {
      setHubStopped(true);
      return new Response(null, { status: 202 });
    });
    await send();
    expect(cover()?.textContent).toContain("The hub is restarting…");
  });

  it("takes a lost answer for a restore that may have begun", async () => {
    await open();
    await openDialog();
    const text = "The hub's answer got lost, so the restore may have begun.";
    hub.answers.set(RestoreOperation, unreachable);
    await send();
    expect(dialogText()).toContain(text);
    expect(descriptionOf(button("Restore"))).toBe("A restore is running.");
    // It hadn't: the hub is there, and restores nothing.
    await readAgain();
    expect(cover()).toBeNull();
    expect(descriptionOf(button("Restore"))).toBe("");
    hub.answers.set(RestoreOperation, () => {
      setHubStopped(true);
      return unreachable();
    });
    await send();
    expect(cover()?.textContent).toContain("The hub is restarting…");
  });

  it("ends there too in a tab that only shows the page, and in one that shows another", async () => {
    await open({ ...backups, current: { kind: "restore", startedAt: "2026-12-28T09:30:00Z" } });
    const otherTab = await openApp(hub, "/account");
    await flushPromises();
    setHubStopped(true);
    await pass(RefetchMilliseconds);
    expect(cover()?.textContent).toContain("The hub is restarting…");
    startRestoredHub(RestoredBackup);
    await pass(2000);
    expect(heading()).toBe("Sign in");
    await pass(60_000);
    expect(otherTab.wrapper.get("h1").text()).toBe("Sign in");
    expect(otherTab.wrapper.get("[data-entry-note]").text()).toContain(SignInNote);
    otherTab.close();
  });

  it("asks every 2 seconds, and says after 2 minutes what to look at, without reloading", async () => {
    await open();
    await openDialog();
    await send();
    setHubStopped(true);
    await pass(RefetchMilliseconds);
    const askedBefore = hub.count(AskOperation);
    await pass(20_000);
    expect(hub.count(AskOperation) - askedBefore).toBeGreaterThanOrEqual(9);
    expect(hub.count(AskOperation) - askedBefore).toBeLessThanOrEqual(11);
    await pass(99_000);
    expect(cover()?.textContent).not.toContain("the hub's log");
    await pass(2000);
    expect(cover()?.querySelector("[role=status]")?.textContent.replaceAll(/\s+/g, " ")).toContain(
      "Look at the hub's log for the reason. If your browser warned you about the hub's certificate before, reload this page",
    );
  });

  it("shows the page again, with the reason, if the hub comes back with its old data", async () => {
    await open();
    await openDialog();
    await send();
    setHubStopped(true);
    await pass(RefetchMilliseconds + RetryMilliseconds);
    expect(cover()).not.toBeNull();
    setHubStopped(false);
    await readAgain({
      current: undefined,
      lastFailure: {
        kind: "restore",
        startedAt: "2026-12-28T09:30:00Z",
        failedAt: "2026-12-28T09:30:05Z",
        reason: "a command works with the hub's databases",
      },
    });
    await pass(RetryMilliseconds);
    expect(cover()).toBeNull();
    expect(banners("restore")[0]).toContain("a command works with the hub's databases");
  });

  it("isn't what a hub that is away for another reason looks like", async () => {
    await open();
    setHubStopped(true);
    await pass(RefetchMilliseconds + RetryMilliseconds);
    expect(cover()).toBeNull();
    expect(restoreCard()).toContain("Couldn't reach the hub.");
  });

  it("leaves no timer behind", async () => {
    await open();
    await openDialog();
    await send();
    setHubStopped(true);
    await pass(RefetchMilliseconds);
    startRestoredHub(RestoredBackup);
    await pass(2000);
    const askedBefore = hub.count(AskOperation);
    await pass(30_000);
    expect(hub.count(AskOperation) - askedBefore).toBeLessThanOrEqual(1);
  });
});

describe("a role that isn't Admin", () => {
  const Reason = "Your role, Viewer, doesn't allow this.";

  it("closes the dialog for the code when it comes while that is open", async () => {
    await open();
    await openDialog();
    hub.signedInUser = { ...Birch, id: Maple.id };
    tab.tabs.announce();
    await flushPromises();
    await flushPromises();
    expect(dialog()).toBeNull();
    expect(descriptionOf(restoreButton())).toBe(Reason);
    expect(descriptionOf(select().element)).toBe(Reason);
  });

  it("is the reason before any other", async () => {
    hub.signedInUser = Birch;
    await open(exampleBackupsWithoutAny({ state: "notSetUp" }));
    expect(descriptionOf(backUpButton())).toBe(Reason);
    expect(descriptionOf(restoreButton())).toBe(Reason);
  });
});
