import type { components } from "../api/openapi.gen";
import { resolvePointer } from "../screens/pointer";
import { asFiniteNumber, asMoment, asText } from "../screens/values";

type Schemas = components["schemas"];

/** How the folder of the backups stands. */
export type FolderState = Schemas["BackupFolder"]["state"];
/** Why a backup can't be restored by this hub. */
export type BackupProblem = NonNullable<Schemas["Backup"]["problem"]>;
/** Why this hub can't restore its replaced data with the button. `other` is for the reason. */
export type ReplacedDataProblem = NonNullable<Schemas["ReplacedData"]["problem"]>;
/** What the hub is at: a backup or a restore. */
export type RunKind = Schemas["BackupRunKind"];

/** What the hub sees of the folder that the backups are in (the API's `BackupFolder`). */
export type BackupFolder = Schemas["BackupFolder"];
/** What the replaced data has to do with a restore that had too little space. */
export type MissingSpace = Schemas["MissingSpace"];

/** The API's `TSchema` with its times in Unix milliseconds. */
type WithMoments<TSchema, TTime extends keyof TSchema> = Omit<TSchema, TTime> &
  Record<TTime, number>;

/** A backup in the folder. */
export type Backup = WithMoments<Schemas["Backup"], "createdAt">;
/** A file with the name of a backup that the hub can't read. */
export type UnreadableBackup = Schemas["UnreadableBackup"];
/** The hub's data from before the last restore. */
export type ReplacedData = WithMoments<Schemas["ReplacedData"], "replacedAt">;
/** The backup or restore that runs. */
export type BackupRun = WithMoments<Schemas["BackupRun"], "startedAt">;
/** The last backup or restore, if it has failed. */
export type BackupFailure = Omit<Schemas["BackupFailure"], "startedAt" | "failedAt"> & {
  failedAt: number;
};

/** How the backups stand, as the hub last said it (the API's `Backups`). */
export interface Backups {
  isHubInContainer: boolean;
  hubUserId: number;
  folder: BackupFolder;
  /** The newest first, as the unreadable files are. */
  backups: Backup[];
  unreadableFiles: UnreadableBackup[];
  hasMoreBackups: boolean;
  isListOld: boolean;
  lastBackupAt?: number;
  metricHistorySize: number;
  current?: BackupRun;
  lastFailure?: BackupFailure;
  replacedData?: ReplacedData;
  replacedDataProblem?: string;
}

/** The name that restoring the replaced data is asked for with. */
export const ReplacedDataName = "replaced-data";

const FolderStates: Record<FolderState, true> = {
  notSetUp: true,
  missing: true,
  unanswered: true,
  unreadable: true,
  readOnly: true,
  writable: true,
};
const BackupProblems: Record<BackupProblem, true> = {
  newerVersion: true,
  incomplete: true,
  otherMasterKey: true,
};
const ReplacedDataProblems: Record<ReplacedDataProblem, true> = {
  newerVersion: true,
  otherMasterKey: true,
  masterKeyFileMounted: true,
  other: true,
};
const MetricHistories: Record<Backup["metricHistory"], true> = {
  included: true,
  notIncluded: true,
  unknown: true,
};
const RunKinds: Record<RunKind, true> = { backup: true, restore: true };

function isOneOf<TWord extends string>(words: Record<TWord, true>, value: unknown): value is TWord {
  return typeof value === "string" && Object.hasOwn(words, value);
}

/** One of the API's times, in Unix milliseconds. */
export function readTime(value: unknown): number | undefined {
  return typeof value === "string" ? asMoment(Date.parse(value)) : undefined;
}

/** A text with something in it. An empty one is none: the page would show a sentence with a gap. */
function readWords(value: unknown): string | undefined {
  const text = asText(value);
  return text === "" ? undefined : text;
}

function readFolder(value: unknown): BackupFolder | undefined {
  const state = resolvePointer(value, "/state");
  if (!isOneOf(FolderStates, state)) return undefined;
  return {
    state,
    reason: readWords(resolvePointer(value, "/reason")),
    isPermissionMissing: resolvePointer(value, "/isPermissionMissing") === true,
    fileSystem: readWords(resolvePointer(value, "/fileSystem")),
    freeSize: asFiniteNumber(resolvePointer(value, "/freeSize")),
    isOnDataDisk: resolvePointer(value, "/isOnDataDisk") === true,
    isStuck: resolvePointer(value, "/isStuck") === true,
  };
}

function readBackup(value: unknown): Backup | undefined {
  const name = readWords(resolvePointer(value, "/name"));
  const createdAt = readTime(resolvePointer(value, "/createdAt"));
  const hubVersion = readWords(resolvePointer(value, "/hubVersion"));
  const size = asFiniteNumber(resolvePointer(value, "/size"));
  const metricHistory = resolvePointer(value, "/metricHistory");
  const problem = resolvePointer(value, "/problem");
  if (
    name === undefined ||
    createdAt === undefined ||
    hubVersion === undefined ||
    size === undefined ||
    !isOneOf(MetricHistories, metricHistory) ||
    (problem !== undefined && !isOneOf(BackupProblems, problem))
  )
    return undefined;
  const masterKeyId = readWords(resolvePointer(value, "/masterKeyId"));
  return { name, createdAt, hubVersion, size, metricHistory, problem, masterKeyId };
}

function readUnreadableBackup(value: unknown): UnreadableBackup | undefined {
  const name = readWords(resolvePointer(value, "/name"));
  const reason = readWords(resolvePointer(value, "/reason"));
  return name === undefined || reason === undefined ? undefined : { name, reason };
}

/** The items of a list, or undefined if any of them can't be read: a list with a gap would look whole. */
function readList<TItem>(
  value: unknown,
  readItem: (item: unknown) => TItem | undefined,
): TItem[] | undefined {
  if (!Array.isArray(value)) return undefined;
  const items: TItem[] = [];
  for (const unreadItem of value as unknown[]) {
    const item = readItem(unreadItem);
    if (item === undefined) return undefined;
    items.push(item);
  }
  return items;
}

function readRun(value: unknown): BackupRun | undefined {
  const kind = resolvePointer(value, "/kind");
  const startedAt = readTime(resolvePointer(value, "/startedAt"));
  if (!isOneOf(RunKinds, kind) || startedAt === undefined) return undefined;
  return { kind, startedAt, restoredName: readWords(resolvePointer(value, "/restoredName")) };
}

function readMissingSpace(value: unknown): MissingSpace | undefined {
  const replacedDataSize = asFiniteNumber(resolvePointer(value, "/replacedDataSize"));
  if (replacedDataSize === undefined) return undefined;
  return {
    replacedDataSize,
    // Whatever isn't a plain no counts as one that may be the only copy.
    isReplacedDataLastWorking: resolvePointer(value, "/isReplacedDataLastWorking") !== false,
    deletionProblem: readWords(resolvePointer(value, "/deletionProblem")),
  };
}

function readFailure(value: unknown): BackupFailure | undefined {
  const kind = resolvePointer(value, "/kind");
  const failedAt = readTime(resolvePointer(value, "/failedAt"));
  const reason = readWords(resolvePointer(value, "/reason"));
  if (!isOneOf(RunKinds, kind) || failedAt === undefined || reason === undefined) return undefined;
  return {
    kind,
    failedAt,
    reason,
    restoredName: readWords(resolvePointer(value, "/restoredName")),
    missingSpace: readMissingSpace(resolvePointer(value, "/missingSpace")),
  };
}

function readReplacedData(value: unknown): ReplacedData | undefined {
  const replacedAt = readTime(resolvePointer(value, "/replacedAt"));
  const hubVersion = readWords(resolvePointer(value, "/hubVersion"));
  const size = asFiniteNumber(resolvePointer(value, "/size"));
  const problem = resolvePointer(value, "/problem");
  if (
    replacedAt === undefined ||
    hubVersion === undefined ||
    size === undefined ||
    (problem !== undefined && !isOneOf(ReplacedDataProblems, problem))
  )
    return undefined;
  return {
    replacedAt,
    hubVersion,
    size,
    isLastWorking: resolvePointer(value, "/isLastWorking") !== false,
    problem,
    masterKeyId: readWords(resolvePointer(value, "/masterKeyId")),
    reason: readWords(resolvePointer(value, "/reason")),
  };
}

/**
 * Reads the API's answer about the backups; undefined for one that isn't whole. What is there
 * only sometimes, such as a run, makes it unreadable too if it's there and can't be read: the
 * page would say that nothing runs.
 */
export function readBackups(answer: unknown): Backups | undefined {
  const isUnreadable = (pointer: string, part: unknown) =>
    part === undefined && resolvePointer(answer, pointer) !== undefined;
  const folder = readFolder(resolvePointer(answer, "/folder"));
  const backups = readList(resolvePointer(answer, "/backups"), readBackup);
  const unreadableFiles = readList(
    resolvePointer(answer, "/unreadableFiles"),
    readUnreadableBackup,
  );
  const hubUserId = asFiniteNumber(resolvePointer(answer, "/hubUserId"));
  const metricHistorySize = asFiniteNumber(resolvePointer(answer, "/metricHistorySize"));
  const current = readRun(resolvePointer(answer, "/current"));
  const lastFailure = readFailure(resolvePointer(answer, "/lastFailure"));
  const replacedData = readReplacedData(resolvePointer(answer, "/replacedData"));
  const lastBackupAt = readTime(resolvePointer(answer, "/lastBackupAt"));
  if (
    folder === undefined ||
    backups === undefined ||
    unreadableFiles === undefined ||
    hubUserId === undefined ||
    metricHistorySize === undefined ||
    isUnreadable("/lastBackupAt", lastBackupAt) ||
    isUnreadable("/current", current) ||
    isUnreadable("/lastFailure", lastFailure) ||
    isUnreadable("/replacedData", replacedData)
  )
    return undefined;
  return {
    isHubInContainer: resolvePointer(answer, "/isHubInContainer") === true,
    hubUserId,
    folder,
    backups,
    unreadableFiles,
    hasMoreBackups: resolvePointer(answer, "/hasMoreBackups") === true,
    isListOld: resolvePointer(answer, "/isListOld") === true,
    lastBackupAt,
    metricHistorySize,
    current,
    lastFailure,
    replacedData,
    replacedDataProblem: readWords(resolvePointer(answer, "/replacedDataProblem")),
  };
}
