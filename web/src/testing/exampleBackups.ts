import type { components } from "../api/openapi.gen";

type Schemas = components["schemas"];

/** What the hub answers about its backups. */
export type BackupsAnswer = Schemas["Backups"];

/** The name of the backup of 20 Dec 2026, which the hub can restore. */
export const ExampleBackupName = "elohim-backup-20261220T184000Z-v0.1.0-beta.1.tar";

const MebibyteSize = 1024 * 1024;

/** A backup that the hub can restore, with what is different about it. */
export function exampleBackup(changes: Partial<Schemas["Backup"]> = {}): Schemas["Backup"] {
  return {
    name: ExampleBackupName,
    createdAt: "2026-12-20T18:40:00Z",
    hubVersion: "v0.1.0-beta.1",
    size: 371 * MebibyteSize,
    metricHistory: "included",
    ...changes,
  };
}

/** The hub's data from before a restore on 21 Dec 2026, with what is different about it. */
export function exampleReplacedData(
  changes: Partial<Schemas["ReplacedData"]> = {},
): Schemas["ReplacedData"] {
  return {
    replacedAt: "2026-12-21T10:15:00Z",
    hubVersion: "v0.1.0-beta.1",
    size: 398 * MebibyteSize,
    isLastWorking: false,
    ...changes,
  };
}

/** What a hub in a container with a network share and three backups answers, with what is different about it. */
export function exampleBackups(changes: Partial<BackupsAnswer> = {}): BackupsAnswer {
  return {
    isHubInContainer: true,
    hubUserId: 10443,
    folder: {
      state: "writable",
      isPermissionMissing: false,
      fileSystem: "nfs4",
      freeSize: 1843 * 1024 * MebibyteSize,
      isOnDataDisk: false,
      isStuck: false,
    },
    backups: [
      exampleBackup({
        name: "elohim-backup-20261227T091200Z-v0.1.0-beta.1.tar",
        createdAt: "2026-12-27T09:12:00Z",
        size: 403 * MebibyteSize,
      }),
      exampleBackup(),
      exampleBackup({
        name: "elohim-backup-20261214T210500Z-v0.1.0-beta.1.tar",
        createdAt: "2026-12-14T21:05:00Z",
        size: 6 * MebibyteSize,
        metricHistory: "notIncluded",
      }),
    ],
    unreadableFiles: [],
    hasMoreBackups: false,
    isListOld: false,
    lastBackupAt: "2026-12-27T09:12:00Z",
    metricHistorySize: 386 * MebibyteSize,
    ...changes,
  };
}

/** The same without any backup, and with the folder in another state. */
export function exampleBackupsWithoutAny(
  folder: Partial<Schemas["BackupFolder"]> = {},
): BackupsAnswer {
  return exampleBackups({
    folder: {
      state: "writable",
      isPermissionMissing: false,
      isOnDataDisk: false,
      isStuck: false,
      ...folder,
    },
    backups: [],
    lastBackupAt: undefined,
  });
}
