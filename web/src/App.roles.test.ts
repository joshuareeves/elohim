import { flushPromises } from "@vue/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { components } from "./api/openapi.gen";
import { exampleMachine, NoAnswer, notUp } from "./fixtures/exampleMachines";
import { EmptyOverview } from "./fixtures/exampleOverview";
import { type Permission } from "./session/permissions";
import { type SignedInUser } from "./session/session";
import { FixtureThresholds, VerifiedRelease } from "./testing/hostScreen";
import { HostWithModulesScreen, machineModules } from "./testing/hostWithModules";
import { exampleBackups, exampleReplacedData } from "./testing/exampleBackups";
import { stubResizeObserver } from "./testing/screenTesting";
import {
  type AppTab,
  ChangePasswordOperation,
  createSessionHub,
  jsonAnswer,
  openApp,
  problemAnswer,
  type SessionHub,
  SignOutOperation,
  stubWebSocket,
} from "./testing/sessionHub";
import { SettingsScreen } from "./testing/settingsScreen";
import { Alder, Birch, Maple } from "./testing/users";
import { ZoneScreen } from "./testing/zoneHub";
import hostsDeclaration from "../../internal/hub/screens/core/hosts.json";
import overviewDeclaration from "../../internal/hub/screens/core/overview.json";

// m2/accounts-and-sessions AC-12: what a user's role doesn't allow is disabled on
// every page of the app, with the role as the reason, and everything else stays.
// Settings → Backups is there for m2/backup AC-12.

const MachineId = "aspenid";
const HostPath = `/hosts/${MachineId}`;
const ZonePath = "/settings/zones/labid";
const BackupsPath = "/settings?section=backups";
/** What the backup module's card on a host's Overview reads as it shows. */
const ReadBackupStatus = `POST /api/v1/machines/${MachineId}/modules/backup/capabilities/status`;

const FailedUpdate = {
  code: "updateFailed",
  severity: "warning",
  reason: "The last update of the agent failed.",
} as const;
const ExpiredToken = {
  code: "tokenExpired",
  severity: "warning",
  reason: "The token ran out before an agent enrolled with it.",
} as const;

let hub: SessionHub;
let tab: AppTab | undefined;

/** What the hub answers to a read, by its path under /api/v1. */
function answerReads(answers: Record<string, unknown>) {
  for (const [path, body] of Object.entries(answers))
    hub.answers.set(`GET /api/v1${path}`, () => jsonAnswer(200, body));
}

function machine(changes: Partial<components["schemas"]["Machine"]> = {}) {
  return exampleMachine({
    id: MachineId,
    update: { state: "available", targetVersion: "v0.4.0" },
    ...changes,
  });
}

beforeEach(() => {
  stubResizeObserver();
  stubWebSocket();
  hub = createSessionHub();
  answerReads({
    "/screens/overview": overviewDeclaration,
    "/screens/hosts": hostsDeclaration,
    "/screens/host": HostWithModulesScreen,
    "/screens/settings": SettingsScreen,
    "/screens/zone": ZoneScreen,
    "/overview": EmptyOverview,
    "/machines": { machines: [], nextChipColor: "violet" },
    [`/machines/${MachineId}`]: machine(),
    [`/machines/${MachineId}/metrics`]: { pointIntervalMilliseconds: 15_000, series: [] },
    [`/machines/${MachineId}/events`]: { events: [] },
    [`/machines/${MachineId}/modules`]: machineModules({
      backup: {
        state: "failed",
        stateReason: "crashed",
        config: { path: "/srv" },
        configSchema: { type: "object", properties: { path: { type: "string", title: "Path" } } },
      },
    }),
    "/metrics/thresholds": FixtureThresholds,
    "/release": VerifiedRelease,
    "/restore-notice": {
      current: {
        id: "restoreid",
        restored: { dataFrom: "2026-12-20T18:40:00Z", isReplacedData: false },
      },
    },
    "/zones": { zones: [{ id: "labid", name: "Lab", exposed: false, machineCount: 0 }] },
    "/zones/labid": { id: "labid", name: "Lab", exposed: false, machineCount: 0 },
    "/settings": {
      releaseFilesUrl: "https://releases.example.com/elohim",
      releaseRedirectServers: ["files.example.com"],
      agentImageRepository: "registry.example.com/elohim-agent",
      hubAddress: "192.0.2.10",
      developerMode: true,
      backupIncludesMetricHistory: true,
      metricsTenMinuteRetentionHours: 720,
    },
    "/backups": exampleBackups({ replacedData: exampleReplacedData() }),
    "/modules/diagnostics": { id: "diagnostics", enabledMachineCount: 1 },
  });
  hub.answers.set(ReadBackupStatus, () =>
    jsonAnswer(200, { result: { ageSeconds: 7200 }, durationMilliseconds: 5 }),
  );
});

afterEach(() => {
  tab?.close();
  tab = undefined;
  document.body.innerHTML = "";
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

async function open(user: SignedInUser, path: string) {
  hub.signedInUser = user;
  tab = await openApp(hub, path);
  // The screen, then its object, then what its panels read.
  for (let round = 0; round < 5; round += 1) await flushPromises();
}

/** The hub's next answer to who is signed in, here because another tab said that it changed. */
async function changeRole(user: SignedInUser) {
  hub.signedInUser = { ...user, id: Maple.id, username: Maple.username };
  tab?.tabs.announce();
  await flushPromises();
  await flushPromises();
}

const main = () => {
  const element = document.getElementById("main");
  if (element === null) throw new Error("the app isn't there");
  return element;
};
const dialog = () => document.body.querySelector("[role=alertdialog]");

/** Everything of the page that can be used, links aside: they lead to pages that say it themselves. */
const ControlSelector = "button, input, select, textarea";

function nameOf(control: Element): string {
  const label = control.getAttribute("aria-label");
  if (label !== null) return label;
  const labelledBy = control.id === "" ? null : document.querySelector(`[for="${control.id}"]`);
  return (labelledBy ?? control.closest("label") ?? control).textContent.trim();
}

function isDisabled(control: Element): boolean {
  return control.matches(":disabled") || control.getAttribute("aria-disabled") === "true";
}

/** The names of the page's controls that are disabled, or that aren't. */
function controlNames(areDisabled: boolean): string[] {
  const names: string[] = [];
  for (const control of main().querySelectorAll(ControlSelector))
    if (isDisabled(control) === areDisabled) names.push(nameOf(control));
  return names;
}

function control(name: string): HTMLElement {
  for (const candidate of main().querySelectorAll<HTMLElement>(ControlSelector))
    if (nameOf(candidate) === name) return candidate;
  throw new Error(`the page has no "${name}", only ${controlNames(true).join()} disabled`);
}

/** What a screen reader says about a control beside its name. */
function descriptionOf(described: Element): string {
  const texts: string[] = [];
  for (const id of (described.getAttribute("aria-describedby") ?? "").split(" "))
    texts.push(document.getElementById(id)?.textContent.trim() ?? "");
  return texts.join(" ").trim();
}

/** Presses a button of the page, or one `within` something else, such as a dialog. */
async function press(name: string, within?: Element | null) {
  let pressed = within === undefined ? control(name) : undefined;
  for (const candidate of within?.querySelectorAll("button") ?? [])
    if (nameOf(candidate) === name) pressed = candidate;
  if (pressed === undefined) throw new Error(`no button "${name}" there`);
  pressed.focus();
  pressed.click();
  await flushPromises();
}

/** What was asked of the hub that isn't a read. */
function writes(): string[] {
  const operations: string[] = [];
  for (const { operation } of hub.requests)
    if (!operation.startsWith("GET ") && operation !== ReadBackupStatus) operations.push(operation);
  return operations;
}

const ViewerReason = "Your role, Viewer, doesn't allow this.";
const OperatorReason = "Your role, Operator, doesn't allow this.";

/** Whether a control is disabled and says `reason`: by itself, or as one of the fields under that line. */
function isRefusedFor(refused: Element, reason: string): boolean {
  if (!isDisabled(refused)) return false;
  // Beside a switch's hint, or a button's note, such as whose it is.
  if (descriptionOf(refused).includes(reason)) return true;
  const fields = refused.closest("[role=group]");
  return fields !== null && descriptionOf(fields) === reason;
}

interface PageCase {
  title: string;
  path: string;
  /** What the hub has other than usual. */
  reads?: Record<string, unknown>;
  /** Every control that needs a permission, by the one it needs, in the page's order. */
  gated: Partial<Record<Permission, string[]>>;
  /** Every other control, of which some are disabled for a reason of their own. */
  others?: string[];
}

const HostOthers = [
  ...["1 h", "6 h", "24 h", "7 d", "30 d", "Show detail of CPU usage", "Show detail of Memory"],
  ...["Show detail of Disk I/O", "Show detail of Network"],
];
const HeaderActions = ["Back up now", "Update agent"];
const pages: PageCase[] = [
  { title: "the Overview without hosts", path: "/", gated: { manageMachines: ["Add host"] } },
  {
    title: "Hosts without any, after a restore",
    path: "/hosts",
    gated: { manageHub: ["Dismiss"], manageMachines: ["Add host"] },
  },
  {
    title: "a host's failed update",
    path: HostPath,
    reads: {
      [`/machines/${MachineId}`]: machine({
        update: { state: "failed", targetVersion: "v0.4.0" },
        conditions: [FailedUpdate],
      }),
    },
    gated: { operateMachines: ["Retry", ...HeaderActions] },
    others: HostOthers,
  },
  {
    title: "a host whose token ran out",
    path: HostPath,
    reads: {
      [`/machines/${MachineId}`]: machine({
        state: "awaitingEnrollment",
        health: "warning",
        healthCause: ExpiredToken,
        conditions: [ExpiredToken],
        tokenState: "expired",
      }),
    },
    gated: { manageMachines: ["Issue new token"], operateMachines: HeaderActions },
    others: HostOthers,
  },
  {
    title: "a module's forms",
    path: `${HostPath}?section=diagnostics--section`,
    gated: {
      operateMachines: [
        ...HeaderActions,
        ...["Text", "Send", "Payload size in bytes", "Measure", "Run self-test"],
        ...["Message", "Send event"],
      ],
    },
  },
  {
    title: "a host's Settings",
    path: `${HostPath}?section=settings`,
    gated: {
      operateMachines: HeaderActions,
      manageMachines: [
        ...["Display name", "Address", "Port", "Zone"],
        ...["■ Aqua", "■ Violet", "■ Pink", "■ Teal"],
        ...["■ Orchid", "■ Mint", "■ Magenta", "■ Periwinkle"],
        ...["Best guess: Linux server", "Raspberry Pi", "Linux server", "Windows", "NAS"],
        ...["Docker or TrueNAS app", "Linux service (systemd)", "Windows service"],
        "Issue new token",
      ],
    },
  },
  {
    title: "a host's Modules",
    path: `${HostPath}?section=modules`,
    gated: {
      operateMachines: HeaderActions,
      manageMachines: ["Enabled", "Retry", "Path", "Enabled"],
    },
  },
  {
    title: "Zones",
    path: "/settings",
    gated: { manageHub: ["New zone"] },
    others: [
      ...["Search zones", "Previous page", "Next page"],
      ...["View", "Name", "Chip", "Exposed", "Hosts"],
    ],
  },
  { title: "a zone", path: ZonePath, gated: { manageHub: ["Delete zone", "Name", "Exposed"] } },
  {
    title: "Agent distribution",
    path: "/settings?section=agent-distribution",
    gated: {
      manageHub: [
        ...["Release files URL", "Redirect servers", "Use the default"],
        ...["Agent image repository", "Hub address"],
      ],
    },
  },
  {
    title: "Backups",
    path: BackupsPath,
    gated: {
      manageHub: [
        ...["Include metric history", "Back up now", "Backup to restore", "Restore", "Delete"],
      ],
    },
  },
  {
    title: "Developer mode",
    path: "/settings?section=developer-mode",
    gated: { manageHub: ["Developer mode"] },
  },
];

describe("AC-12: every page", () => {
  const cases: (PageCase & { user: SignedInUser; reason: string })[] = [];
  for (const pageCase of pages) {
    cases.push({ ...pageCase, user: Birch, reason: ViewerReason });
    cases.push({ ...pageCase, user: Alder, reason: OperatorReason });
  }

  it.each(cases)(
    "$title: what the role of $user.role doesn't allow is disabled with it, and nothing else is",
    async ({ path, reads, gated, others, user, reason }) => {
      answerReads(reads ?? {});
      await open(user, path);
      const refusedNames: string[] = [];
      const otherNames: string[] = [];
      const refusedButtons: HTMLElement[] = [];
      for (const shown of main().querySelectorAll<HTMLElement>(ControlSelector)) {
        if (!isRefusedFor(shown, reason)) otherNames.push(nameOf(shown));
        else {
          refusedNames.push(nameOf(shown));
          if (shown instanceof HTMLButtonElement) refusedButtons.push(shown);
        }
      }

      const permissions = new Set(user.permissions);
      const wantRefused: string[] = [];
      const wantOthers = [...(others ?? [])];
      for (const [permission, names] of Object.entries(gated)) {
        const isAllowed = permissions.has(permission as Permission);
        (isAllowed ? wantOthers : wantRefused).push(...names);
      }
      expect(refusedNames.sort()).toEqual(wantRefused.sort());
      expect(otherNames.sort()).toEqual(wantOthers.sort());

      for (const button of refusedButtons) {
        // The keyboard gets to it, and to its reason.
        button.focus();
        expect(document.activeElement).toBe(button);
        button.click();
      }
      // As Enter in a field does.
      if (!permissions.has("operateMachines"))
        for (const form of main().querySelectorAll("form")) form.requestSubmit();
      await flushPromises();
      expect(dialog()).toBeNull();
      expect(tab?.router.currentRoute.value.fullPath).toBe(path);
      expect(writes()).toEqual([]);
    },
  );
});

describe("AC-12: a user whose role allows everything", () => {
  it.each(pages)("has no control on $title that is disabled for it", async ({ path, reads }) => {
    answerReads(reads ?? {});
    await open(Maple, path);
    expect(main().textContent).not.toContain("Your role");
  });
});

describe("AC-12: a permission", () => {
  // No role has one of these without the other, so only this tells them apart.
  const cases: (PageCase & { missing: Permission })[] = [];
  for (const pageCase of pages) {
    for (const missing of ["manageMachines", "manageHub"] as const)
      cases.push({ ...pageCase, missing });
  }

  it.each(cases)(
    "of $missing is all that decides, not the role, on $title",
    async ({ path, reads, gated, missing }) => {
      const permissions = Maple.permissions.filter((permission) => permission !== missing);
      answerReads(reads ?? {});
      await open({ ...Maple, permissions }, path);
      const refusedNames: string[] = [];
      for (const shown of main().querySelectorAll(ControlSelector)) {
        if (isRefusedFor(shown, "Your role, Admin, doesn't allow this."))
          refusedNames.push(nameOf(shown));
      }
      expect(refusedNames.sort()).toEqual([...(gated[missing] ?? [])].sort());
    },
  );
});

describe("AC-12: a page for creating something", () => {
  const creatingPages = [
    { path: "/hosts/new", heading: "Add host", permission: "manageMachines" },
    { path: "/settings/zones/new", heading: "New zone", permission: "manageHub" },
  ] as const;

  it.each(creatingPages)("$path says why there is no form", async ({ path, heading }) => {
    await open(Alder, path);
    expect(main().querySelector("h1")?.textContent.trim()).toBe(heading);
    expect(main().textContent).toContain(OperatorReason);
    expect(main().querySelectorAll(ControlSelector)).toHaveLength(0);
    expect(main().querySelector("[data-save-bar]")).toBeNull();
  });

  it.each(creatingPages)(
    "$path asks for the permission, not for the role",
    async ({ path, permission }) => {
      await open({ ...Birch, permissions: ["read", permission] }, path);
      expect(main().querySelector("[data-save-bar]")).not.toBeNull();
      expect(main().textContent).not.toContain("Your role");
    },
  );

  it.each(creatingPages)("$path loses its form with the role", async ({ path }) => {
    await open(Maple, path);
    main().querySelector("input")?.focus();
    await changeRole(Birch);
    expect(main().textContent).toContain(ViewerReason);
    expect(main().querySelectorAll(ControlSelector)).toHaveLength(0);
    expect(document.activeElement).toBe(main().querySelector("h1"));
  });
});

describe("AC-12: a role that changes while a page is open", () => {
  it("disables and enables a link's button, which keeps the focus", async () => {
    await open(Maple, "/hosts");
    const link = main().querySelector<HTMLElement>('a[href="/hosts/new"]');
    link?.focus();
    await changeRole(Birch);
    expect(document.activeElement).toBe(control("Add host"));
    expect(isRefusedFor(control("Add host"), ViewerReason)).toBe(true);
    await changeRole(Maple);
    expect(document.activeElement).toBe(main().querySelector('a[href="/hosts/new"]'));
  });

  it("keeps what was typed, which can only be discarded", async () => {
    await open(Maple, ZonePath);
    const name = control("Name") as HTMLInputElement;
    name.value = "Attic";
    name.dispatchEvent(new Event("input"));
    await flushPromises();
    await changeRole(Birch);
    expect(isRefusedFor(control("Save"), ViewerReason)).toBe(true);
    await press("Save");
    expect(writes()).toEqual([]);
    expect((control("Name") as HTMLInputElement).value).toBe("Attic");
    await press("Discard");
    expect((control("Name") as HTMLInputElement).value).toBe("Lab");
    expect(main().querySelector("[data-save-bar]")).toBeNull();
  });

  it("does the same in the settings of a module", async () => {
    await open(Maple, `${HostPath}?section=modules`);
    const path = control("Path") as HTMLInputElement;
    path.value = "/mnt";
    path.dispatchEvent(new Event("input"));
    await flushPromises();
    await changeRole(Alder);
    expect(isRefusedFor(control("Save"), OperatorReason)).toBe(true);
    await press("Discard");
    expect((control("Path") as HTMLInputElement).value).toBe("/srv");
  });

  it.each([
    { path: HostPath, opener: "Update agent" },
    { path: `${HostPath}?section=settings`, opener: "Issue new token" },
    { path: ZonePath, opener: "Delete zone" },
    { path: "/settings?section=developer-mode", opener: "Developer mode" },
    { path: BackupsPath, opener: "Delete" },
  ])("closes the dialog of $opener", async ({ path, opener }) => {
    await open(Maple, path);
    await press(opener);
    expect(dialog()).not.toBeNull();
    await changeRole(Birch);
    expect(dialog()).toBeNull();
    expect(isRefusedFor(control(opener), ViewerReason)).toBe(true);
    expect(writes()).toEqual([]);
  });
});

describe("AC-12: the role as the reason", () => {
  it("comes before that of a host that isn't up", async () => {
    answerReads({
      [`/machines/${MachineId}`]: machine({ ...notUp("down", NoAnswer), update: undefined }),
    });
    await open(Alder, `${HostPath}?section=modules`);
    expect(descriptionOf(control("Update agent"))).toBe("The host isn't up.");
    expect(descriptionOf(control("Retry"))).toBe(OperatorReason);
    await changeRole(Birch);
    expect(descriptionOf(control("Update agent"))).toBe(ViewerReason);
    expect(descriptionOf(control("Back up now"))).toMatch(ViewerReason);
  });

  it("comes before that of a field that isn't valid, and of what the hub is asked", async () => {
    await open(Maple, ZonePath);
    const name = control("Name") as HTMLInputElement;
    name.value = "x".repeat(65);
    name.dispatchEvent(new Event("input"));
    await flushPromises();
    expect(descriptionOf(control("Save"))).toBe("Fix the highlighted fields first.");
    hub.answers.set("DELETE /api/v1/zones/labid", () => new Promise(() => undefined));
    await press("Delete zone");
    await press("Delete zone", dialog());
    expect(descriptionOf(control("Delete zone"))).toBe("Deleting the zone…");
    await changeRole(Birch);
    expect(descriptionOf(control("Save"))).toBe(ViewerReason);
    expect(descriptionOf(control("Delete zone"))).toBe(ViewerReason);
  });
});

describe("AC-12: one's own account", () => {
  it("stays open to every role: the password and signing out", async () => {
    await open(Birch, "/account");
    expect(controlNames(true)).toEqual([]);
    for (const [label, text] of [
      ["Current password", "old words"],
      ["New password", "newer longer words"],
      ["Repeat password", "newer longer words"],
    ] as const) {
      const field = control(label) as HTMLInputElement;
      field.value = text;
      field.dispatchEvent(new Event("input"));
    }
    await press("Change password");
    expect(writes()).toEqual([ChangePasswordOperation]);

    const accountButton = document.querySelector<HTMLElement>("nav button[aria-haspopup]");
    accountButton?.click();
    await flushPromises();
    for (const button of document.querySelectorAll("button"))
      if (button.textContent.trim() === "Sign out") button.click();
    await flushPromises();
    expect(writes()).toEqual([ChangePasswordOperation, SignOutOperation]);
  });
});

describe("AC-12: a refusal that comes before the page knows of the new role", () => {
  const Refusal = "Your role doesn't allow this.";
  const typeInto = async (name: string, text: string) => {
    const field = control(name) as HTMLInputElement;
    field.value = text;
    field.dispatchEvent(new Event("input"));
    await flushPromises();
  };
  const confirmed = async (name: string, confirmLabel = name) => {
    await press(name);
    await press(confirmLabel, dialog());
  };
  const machinePath = `/api/v1/machines/${MachineId}`;
  const refusals: { operation: string; path: string; change: () => Promise<void> }[] = [
    {
      operation: "POST /api/v1/machines",
      path: "/hosts/new",
      change: async () => {
        await typeInto("Display name", "birch");
        await typeInto("Address", "192.0.2.9");
        await press("Save");
      },
    },
    {
      operation: `PATCH ${machinePath}`,
      path: `${HostPath}?section=settings`,
      change: async () => {
        await typeInto("Display name", "birch");
        await press("Save");
      },
    },
    {
      operation: `POST ${machinePath}/token`,
      path: `${HostPath}?section=settings`,
      change: () => confirmed("Issue new token"),
    },
    {
      operation: `POST ${machinePath}/update`,
      path: HostPath,
      change: () => confirmed("Update agent"),
    },
    {
      operation: `PUT ${machinePath}/modules/backup`,
      path: `${HostPath}?section=modules`,
      change: () => press("Enabled"),
    },
    {
      operation: `POST ${machinePath}/modules/backup/capabilities/run`,
      path: HostPath,
      change: () => press("Back up now"),
    },
    {
      operation: `POST ${machinePath}/modules/diagnostics/capabilities/round_trip`,
      path: `${HostPath}?section=diagnostics--section`,
      change: () => press("Measure"),
    },
    {
      operation: "POST /api/v1/zones",
      path: "/settings/zones/new",
      change: async () => {
        await typeInto("Name", "Attic");
        await press("Save");
      },
    },
    {
      operation: "PATCH /api/v1/zones/labid",
      path: ZonePath,
      change: async () => {
        await typeInto("Name", "Attic");
        await press("Save");
      },
    },
    {
      operation: "DELETE /api/v1/zones/labid",
      path: ZonePath,
      change: () => confirmed("Delete zone"),
    },
    {
      operation: "POST /api/v1/backups",
      path: BackupsPath,
      change: () => press("Back up now"),
    },
    {
      operation: "PATCH /api/v1/settings",
      path: BackupsPath,
      change: () => press("Include metric history"),
    },
    {
      operation: "DELETE /api/v1/backups/replaced-data",
      path: BackupsPath,
      change: () => confirmed("Delete"),
    },
    {
      operation: "PATCH /api/v1/settings",
      path: "/settings?section=developer-mode",
      change: () => confirmed("Developer mode", "Turn off developer mode"),
    },
  ];

  it.each(refusals)("$operation says it on the page", async ({ operation, path, change }) => {
    hub.answers.set(operation, () => problemAnswer(403, "Forbidden", { detail: Refusal }));
    await open(Maple, path);
    await change();
    expect(writes()).toEqual([operation]);
    expect(main().textContent).toContain(`The hub answered 403 Forbidden: ${Refusal}`);
  });
});
