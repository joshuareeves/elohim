import { formatMoment, formatValue } from "../screens/values";
import {
  type Backup,
  type BackupFailure,
  type BackupFolder,
  type Backups,
  type MissingSpace,
  type ReplacedData,
  ReplacedDataName,
  type RunKind,
} from "./backups";

// The words of the page for backups. The command "elohim-hub restore" says the same of the same
// things (cmd/elohim-hub/restore.go): change both.

/** A problem in the words of a banner: what it is, and what to do about it. */
export interface ProblemText {
  message: string;
  detail?: string;
}

/** A reason of the hub's, which begins in the middle of a sentence and mostly ends without a period, after a colon. */
function withReason(text: string, reason: string): string {
  return `${text}: ${reason}${reason.endsWith(".") ? "" : "."}`;
}

const NetworkFileSystems = new Map([
  ["nfs", "NFS"],
  ["nfs4", "NFS"],
  ["cifs", "SMB"],
  ["smb3", "SMB"],
]);
const DiskFileSystems = new Set([
  ...["ext2", "ext3", "ext4", "xfs", "btrfs", "zfs", "f2fs"],
  ...["vfat", "exfat", "ntfs", "ntfs3", "fuseblk"],
]);

/** What kind of folder it is, by Linux's name for its file system. One that isn't known stays as it is. */
export function fileSystemText(fileSystem: string): string {
  const protocol = NetworkFileSystems.get(fileSystem);
  if (protocol !== undefined) return `Network share (${protocol})`;
  return DiskFileSystems.has(fileSystem) ? `Disk (${fileSystem})` : fileSystem;
}

const MountAdvice = "If it's a network share or another disk, check that it's on and mounted.";

/** Why the hub's user can't use the folder, or the hub's reason. */
function causeText({ isPermissionMissing, reason }: BackupFolder, hubUserId: number, verb: string) {
  if (isPermissionMissing)
    return `The user with the number ${String(hubUserId)} has to be allowed to ${verb} it.`;
  return reason === undefined ? undefined : withReason("The reason", reason);
}

/** The sentences that there are, as one text. */
function joined(...sentences: (string | undefined)[]): string {
  const presentSentences: string[] = [];
  for (const sentence of sentences) if (sentence !== undefined) presentSentences.push(sentence);
  return presentSentences.join(" ");
}

/**
 * What is wrong with the folder of the backups, or undefined if nothing keeps the hub from
 * backing up into it. A folder that isn't set up is no problem: the page says how to do that.
 */
export function folderProblem({
  folder,
  hubUserId,
  backups,
  isHubInContainer,
}: Backups): ProblemText | undefined {
  switch (folder.state) {
    case "missing":
      return isHubInContainer
        ? {
            message:
              'The folder "backups" is missing in the folder of the machine that compose.yaml names for the backups.',
          }
        : {
            message: "The backup folder is missing.",
            detail: "If it's on another disk or a share, mount that first.",
          };
    case "unanswered":
      return {
        message: "The backup folder doesn't answer.",
        detail:
          "If it's on a network share, check that the share can be reached. If its disk was asleep, the backups show in a moment.",
      };
    case "unreadable":
      return {
        message: "The hub can't read the backup folder.",
        detail: joined(MountAdvice, causeText(folder, hubUserId, "read")),
      };
    case "readOnly":
      return {
        message: "The hub can't write to the backup folder.",
        detail: joined(
          backups.length > 0
            ? "Its backups can still be restored."
            : `${MountAdvice} The backups show again by themselves once it is.`,
          causeText(folder, hubUserId, "write to"),
        ),
      };
    case "notSetUp":
    case "writable":
      return undefined;
  }
}

/** Why the hub can't back up now because of the folder, for the button; undefined if it can. */
export function backupBlockedReason({ folder }: Backups): string | undefined {
  if (folder.isStuck) return StuckText;
  switch (folder.state) {
    case "notSetUp":
      return "The hub has no backup folder yet.";
    case "missing":
      return "The backup folder is missing.";
    case "unanswered":
      return "The backup folder doesn't answer.";
    case "unreadable":
      return "The hub can't read the backup folder.";
    case "readOnly":
      return "The hub can't write to the backup folder.";
    case "writable":
      return undefined;
  }
}

/** Said while an earlier backup or restore that was given up still waits for the folder. */
export const StuckText =
  "An earlier backup or restore is still waiting for the backup folder. Until that has ended, no other one can use it.";

/** Said of a folder that is on the disk that the hub's data is on, too. */
export const SameDiskWarning: ProblemText = {
  message: "This folder is on the same disk as the hub's data. If that disk fails, both are lost.",
  detail: "If it should be a network share or another disk, that isn't mounted.",
};

/** What the hub's replaced data is called: the user knows the restore. */
export function replacedDataTitle({ replacedAt }: ReplacedData): string {
  return `Data from before the restore on ${formatMoment(replacedAt)}`;
}

/** Said of replaced data that may be the only copy that works. */
export const LastWorkingWarning =
  "The hub hasn't started properly with its current data yet, so it isn't known whether that works. Deleting the replaced data could delete the only copy that works.";

// As the hub says it when it refuses such a restore (internal/hub/httpserver/backups.go).
const CommandAdvice = "The command elohim-hub restore can restore it: it asks for that key.";

/** The key that some data needs. A hub that doesn't know which has no ID of it. */
function neededKeyText(masterKeyId: string | undefined): string {
  return masterKeyId === undefined
    ? "another master key"
    : `the master key with the ID ${masterKeyId}`;
}

/** Why this hub can't restore a backup, or undefined if nothing shows that. */
export function backupProblemText({ problem, masterKeyId }: Backup): string | undefined {
  switch (problem) {
    case "newerVersion":
      return "Can't be restored here: it's from a newer version of the hub.";
    case "incomplete":
      return "Can't be restored: it's incomplete.";
    case "otherMasterKey":
      return `Can't be restored here: it needs ${neededKeyText(masterKeyId)}, which the hub doesn't have. ${CommandAdvice}`;
    case undefined:
      return undefined;
  }
}

const HistoryTexts: Record<Backup["metricHistory"], string> = {
  included: "Included",
  notIncluded: "Not included",
  unknown: "Unknown",
};

/** Whether the metric history is in a backup, in a word or two. */
export function historyText({ metricHistory }: Backup): string {
  return HistoryTexts[metricHistory];
}

const BriefProblems: Record<NonNullable<Backup["problem"]>, string> = {
  newerVersion: "from a newer version",
  incomplete: "incomplete",
  otherMasterKey: "needs another master key",
};

const HoursPerDay = 24;

/**
 * How long the hub keeps the metric history that a backup can have, after "last": in days,
 * unless the setting isn't a number of whole days, or is a single one.
 */
export function historyLengthText(retentionHours: number): string {
  return retentionHours > HoursPerDay && retentionHours % HoursPerDay === 0
    ? `${String(retentionHours / HoursPerDay)} days`
    : `${String(retentionHours)} hours`;
}

/** Why nothing else can begin while something runs, or undefined if nothing does. */
export function runningReason(kind: RunKind | undefined): string | undefined {
  return kind === undefined ? undefined : `A ${kind} is running.`;
}

/** Why this hub can't restore its replaced data with the button, or undefined if nothing shows that. */
export function replacedDataRefusal({
  hubVersion,
  problem,
  masterKeyId,
  reason,
}: ReplacedData): string | undefined {
  switch (problem) {
    case "otherMasterKey":
      return `Can't be restored here: it needs ${neededKeyText(masterKeyId)}, which the hub doesn't have. ${CommandAdvice}`;
    case "masterKeyFileMounted":
      return `Can't be restored here: it needs ${neededKeyText(masterKeyId)}, and the hub's key file is mounted from outside, such as a Docker secret. Put that key there, and then restore this data with the command elohim-hub restore.`;
    case "newerVersion":
      return `Can't be restored here: it's from ${hubVersion}, which is newer than this hub. The command elohim-hub restore can restore it. Then start ${hubVersion} again.`;
    case "other":
      return reason === undefined
        ? "Can't be restored here."
        : withReason("Can't be restored here", reason);
    case undefined:
      return undefined;
  }
}

/** Something in the list to restore the hub from. */
export interface RestoreChoice {
  /** The name to restore it by. */
  name: string;
  /** All that the list says of it. */
  label: string;
  /** What it is, after "Restore". */
  subject: string;
  isReplacedData: boolean;
  /** Whether it can't be restored here, which the label says too. */
  isRefused: boolean;
}

function backupSubject(createdAt: number): string {
  return `the backup of ${formatMoment(createdAt)}`;
}

function replacedDataSubject({ replacedAt }: ReplacedData): string {
  return `the data from before the restore on ${formatMoment(replacedAt)}`;
}

/** All that is in the list to restore from: the backups, the files that can't be read, and the replaced data. */
export function restoreChoices({
  backups,
  unreadableFiles,
  replacedData,
}: Backups): RestoreChoice[] {
  const choices: RestoreChoice[] = [];
  for (const { name, createdAt, hubVersion, size, metricHistory, problem } of backups) {
    const facts = [formatMoment(createdAt), hubVersion, formatValue(size, "bytes")];
    if (metricHistory === "notIncluded") facts.push("no metric history");
    if (problem !== undefined) facts.push(`can't be restored here: ${BriefProblems[problem]}`);
    choices.push({
      name,
      label: facts.join(" · "),
      subject: backupSubject(createdAt),
      isReplacedData: false,
      isRefused: problem !== undefined,
    });
  }
  for (const { name } of unreadableFiles) {
    choices.push({
      name,
      label: `${name} · can't be read`,
      subject: name,
      isReplacedData: false,
      isRefused: true,
    });
  }
  if (replacedData !== undefined) {
    const { replacedAt, hubVersion, size, problem } = replacedData;
    const facts = [
      `Before the restore on ${formatMoment(replacedAt)}`,
      hubVersion,
      formatValue(size, "bytes"),
    ];
    if (problem !== undefined) facts.push("can't be restored here");
    choices.push({
      name: ReplacedDataName,
      label: facts.join(" · "),
      subject: replacedDataSubject(replacedData),
      isReplacedData: true,
      isRefused: problem !== undefined,
    });
  }
  return choices;
}

/** What a running restore restores, by the name that it was asked for with, if that is known. */
export function restoredSubject(
  { backups, replacedData }: Backups,
  restoredName: string | undefined,
): string {
  if (restoredName === ReplacedDataName && replacedData !== undefined)
    return replacedDataSubject(replacedData);
  for (const { name, createdAt } of backups)
    if (name === restoredName) return backupSubject(createdAt);
  return restoredName ?? "the hub";
}

function spaceAdvice({
  replacedDataSize,
  isReplacedDataLastWorking,
  deletionProblem,
}: MissingSpace): string | undefined {
  if (replacedDataSize === 0) return undefined;
  return joined(
    `The data that the last restore replaced takes up ${formatValue(replacedDataSize, "bytes")}.`,
    isReplacedDataLastWorking ? LastWorkingWarning : undefined,
    deletionProblem === undefined
      ? "If you don't need it any more, delete it below and try again."
      : withReason("The hub can't delete it", deletionProblem),
  );
}

/** Why the last backup or restore failed. */
export function failureText({ kind, failedAt, reason, missingSpace }: BackupFailure): ProblemText {
  const time = formatMoment(failedAt);
  if (kind === "backup") return { message: withReason(`The backup failed on ${time}`, reason) };
  return {
    message: withReason(`The restore failed on ${time}`, reason),
    detail: joined(
      "The hub's data is as it was.",
      missingSpace === undefined ? undefined : spaceAdvice(missingSpace),
    ),
  };
}

/** Why the hub can neither restore nor delete the replaced data. */
export function replacedDataProblemText(problem: string): string {
  return withReason("The hub can't use the data that the last restore replaced", problem);
}

/** The line for compose.yaml that gives the hub a backup folder, as deploy/compose.yaml has it. */
export const ComposeLine = '      - "/mnt/elohim:/var/lib/elohim-hub-backup:rslave"';

/** The command that makes an ordinary folder for the backups, which the hub's user may write to. */
export function folderCommand(hubUserId: number): string {
  const userId = String(hubUserId);
  return `install -d -o ${userId} -g ${userId} -m 0700 /mnt/elohim/backups`;
}

const ReleaseVersionPattern = /^v[0-9][0-9A-Za-z.-]*$/;

/**
 * The address of the page for users about backing up the hub, docs/backing-up-the-hub.md, in
 * the hub's version. Without one, as in development or until it's known, it's the newest.
 */
export function guideUrl(hubVersion: string | undefined): string {
  const revision =
    hubVersion !== undefined && ReleaseVersionPattern.test(hubVersion) ? hubVersion : "main";
  return `https://github.com/joshuareeves/elohim/blob/${revision}/docs/backing-up-the-hub.md`;
}
