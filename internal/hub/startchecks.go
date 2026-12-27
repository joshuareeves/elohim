package hub

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"elohim/internal/hub/database"
	"elohim/internal/hub/mounts"
	"elohim/internal/hub/restore"
	"elohim/internal/hub/vault"
	"elohim/internal/shared/version"
)

// openHubData checks the hub's folders and returns its data, locked for this process, and what is
// mounted for it if the hub runs in its container. The caller closes the data once nothing works
// with it any more. In the container, nothing has been created when it refuses the folders.
// Otherwise it leaves the data folder, if that was missing, and the file with the lock in it.
func openHubData(ctx context.Context, config Config, logger *slog.Logger) (data *restore.HubData, volumes containerVolumes, openError error) {
	if config.InContainer {
		var volumesError error
		if volumes, volumesError = findContainerVolumes(config); volumesError != nil {
			return nil, containerVolumes{}, volumesError
		}
	}
	directoryError := checkDataDirectory(config.DataDirectory)
	isDirectoryMissing := errors.Is(directoryError, os.ErrNotExist)
	if directoryError != nil && !isDirectoryMissing {
		return nil, containerVolumes{}, directoryError
	}
	if config.InContainer {
		if leftoverKeyError := checkNoLeftoverKey(config, volumes, logger); leftoverKeyError != nil {
			return nil, containerVolumes{}, leftoverKeyError
		}
	}
	if isDirectoryMissing {
		if createDirectoryError := os.MkdirAll(config.DataDirectory, 0o700); createDirectoryError != nil {
			return nil, containerVolumes{}, fmt.Errorf("creating ELOHIM_DATA_DIR %s: %w", config.DataDirectory, createDirectoryError)
		}
	}
	data, openError = restore.Open(ctx, restore.Config{
		DataDirectory: config.DataDirectory, MasterKeyFile: config.MasterKeyFile, HubVersion: version.String(), Now: time.Now,
	})
	if openError != nil {
		return nil, containerVolumes{}, fmt.Errorf("opening ELOHIM_DATA_DIR %s: %w", config.DataDirectory, openError)
	}
	return data, volumes, nil
}

// checkStart checks what a start relies on, and returns whether the hub has a main
// database already. Run calls it before it migrates anything and before it logs or
// audits a new master key, since a new version that migrates and then refuses to start
// leaves a database that the old version refuses too. volumes are those of openHubData.
func checkStart(ctx context.Context, config Config, volumes containerVolumes, logger *slog.Logger) (hasMainDatabase bool, checkError error) {
	hasMainDatabase, inspectError := fileExists(mainDatabasePath(config.DataDirectory))
	if inspectError != nil {
		return false, inspectError
	}
	if databasesError := checkDatabasesWritable(config.DataDirectory); databasesError != nil {
		return false, databasesError
	}
	if masterKeyError := checkMasterKey(ctx, config, hasMainDatabase); masterKeyError != nil {
		return false, masterKeyError
	}
	if config.InContainer && volumes.keyLiesWithData() {
		logger.Warn("the master key lies on the same volume or in the same folder as the hub's data, so a copy of the data gives away the hub's secrets: give the key a volume of its own",
			"data_directory", config.DataDirectory, "master_key_file", config.MasterKeyFile)
	}
	return hasMainDatabase, nil
}

// containerVolumes is where the hub's data and its master key lie in the container.
type containerVolumes struct {
	data, masterKey mounts.Mount
	// isKeyFileMounted is whether the master key file is itself what is mounted, as a
	// Docker secret is, and not only its folder.
	isKeyFileMounted bool
}

// findContainerVolumes returns what is mounted for the data folder and for the master
// key. It returns one error for both if either isn't on a volume with a name or a
// folder of the machine, and says what to add to the compose file. A master key file
// that is itself mounted may also come from memory.
func findContainerVolumes(config Config) (containerVolumes, error) {
	mountTable, readError := os.ReadFile(filepath.Clean(config.MountTable))
	if readError != nil {
		return containerVolumes{}, fmt.Errorf("reading what is mounted in the container: %w", readError)
	}
	mountedFileSystems, parseError := mounts.Parse(string(mountTable))
	if parseError != nil {
		return containerVolumes{}, fmt.Errorf("reading what is mounted in the container: %w", parseError)
	}
	dataMount, _, dataError := mounts.Holding(mountedFileSystems, config.DataDirectory)
	if dataError != nil {
		return containerVolumes{}, dataError
	}
	keyMount, isKeyFileMounted, keyError := mounts.Holding(mountedFileSystems, config.MasterKeyFile)
	if keyError != nil {
		return containerVolumes{}, keyError
	}

	keyFolder := filepath.Dir(config.MasterKeyFile)
	var losses, missingLines []string
	if reason := dataMount.LossReason(); reason != "" {
		losses = append(losses, fmt.Sprintf("the data folder %s %s", config.DataDirectory, reason))
		missingLines = append(missingLines, volumeLine(config.DataDirectory))
	}
	// Whoever mounts the key file itself brings it along at each start, also from memory:
	// Swarm does with its secrets, and so do tools that decrypt a key into /run. If it's
	// missing once, the hub refuses to start.
	isKeyBroughtAlong := isKeyFileMounted && keyMount.IsInMemory()
	// By default the key is in the data folder, which needs only one line then.
	if reason := keyMount.LossReason(); reason != "" && !isKeyBroughtAlong && (len(losses) == 0 || keyFolder != config.DataDirectory) {
		losses = append(losses, fmt.Sprintf("the master key's folder %s %s", keyFolder, reason))
		missingLines = append(missingLines, volumeLine(keyFolder))
	}
	if len(losses) > 0 {
		return containerVolumes{}, fmt.Errorf("the hub would lose what it stores: %s. In the compose file, add to the volumes of the hub's service: %s. In front of the colon goes the name of a volume or a folder of the machine",
			strings.Join(losses, ", and "), strings.Join(missingLines, " and "))
	}
	return containerVolumes{data: dataMount, masterKey: keyMount, isKeyFileMounted: isKeyFileMounted}, nil
}

// volumeLine is a line for the volumes of a service in a compose file, for folder in
// the container.
func volumeLine(folder string) string {
	return fmt.Sprintf("- <volume or folder>:%s", folder)
}

// keyLiesWithData reports whether a copy of what is mounted for the data has the
// master key too.
func (volumes containerVolumes) keyLiesWithData() bool {
	return volumes.masterKey.Device == volumes.data.Device && mounts.IsWithin(volumes.masterKey.Root, volumes.data.Root)
}

// checkNoLeftoverKey returns an error if a hub without a main database has a master
// key: the volume of the data is then probably another one than before, and an empty hub
// would look as if everything were lost. If the key file is itself mounted, the first
// start looks the same, so that only gives a warning. While a restore is unfinished, the main
// database can be elsewhere in the data folder, so nothing is said then.
func checkNoLeftoverKey(config Config, volumes containerVolumes, logger *slog.Logger) error {
	// In this order, since another hub can be finishing the restore: the database is in its place
	// before the restore counts as finished.
	isUnfinished, unfinishedError := restore.IsUnfinished(config.DataDirectory)
	if unfinishedError != nil {
		return fmt.Errorf("looking into ELOHIM_DATA_DIR %s: %w", config.DataDirectory, unfinishedError)
	}
	if isUnfinished {
		return nil
	}
	hasMainDatabase, databaseError := fileExists(mainDatabasePath(config.DataDirectory))
	if databaseError != nil || hasMainDatabase {
		return databaseError
	}
	hasMasterKey, inspectError := fileExists(config.MasterKeyFile)
	if inspectError != nil || !hasMasterKey {
		return inspectError
	}
	if volumes.isKeyFileMounted {
		logger.Warn("there is a master key but no main database, so the hub starts empty; if it had data before, stop it and correct the line for the data folder in the compose file",
			"data_directory", config.DataDirectory, "master_key_file", config.MasterKeyFile)
		return nil
	}
	return fmt.Errorf("there is a master key, %s, but no main database in %s: the data folder is probably the wrong one. In the compose file, check which volume or folder is in front of :%s. To start over with an empty hub instead, also remove the volume or folder that holds the master key",
		config.MasterKeyFile, config.DataDirectory, config.DataDirectory)
}

// checkDatabasesWritable returns an error if a database that is there already can't be
// written to, which SQLite would only report as one that can't be opened.
func checkDatabasesWritable(dataDirectory string) error {
	for _, path := range []string{mainDatabasePath(dataDirectory), auditDatabasePath(dataDirectory), metricsDatabasePath(dataDirectory)} {
		file, openError := os.OpenFile(filepath.Clean(path), os.O_RDWR, 0)
		if errors.Is(openError, os.ErrNotExist) {
			continue
		}
		if openError != nil {
			return fmt.Errorf("checking that the hub can write to its database: %w", openError)
		}
		if closeError := file.Close(); closeError != nil {
			return fmt.Errorf("closing %s: %w", path, closeError)
		}
	}
	return nil
}

// checkMasterKey returns an error if the hub couldn't use its master key, or couldn't
// create one where it has to.
func checkMasterKey(ctx context.Context, config Config, hasMainDatabase bool) (checkError error) {
	var mainDatabase *sql.DB
	if hasMainDatabase {
		path := mainDatabasePath(config.DataDirectory)
		var openError error
		if mainDatabase, openError = database.OpenExisting(ctx, path); openError != nil {
			return openError
		}
		defer func() {
			if closeError := mainDatabase.Close(); closeError != nil {
				checkError = errors.Join(checkError, fmt.Errorf("closing %s: %w", path, closeError))
			}
		}()
		currentVersion, newestVersion, versionsError := database.SchemaVersions(ctx, mainDatabase, database.MainMigrations())
		if versionsError != nil {
			return fmt.Errorf("checking %s: %w", path, versionsError)
		}
		if currentVersion > newestVersion {
			// database.MigrateMain refuses it and says why. A newer hub may store secrets
			// in a way that this one can't check.
			return nil
		}
	}
	if keyError := vault.CheckMasterKey(ctx, mainDatabase, config.MasterKeyFile); keyError != nil {
		return fmt.Errorf("checking the master key: %w", keyError)
	}
	return nil
}

// namingHubUser returns checkError and, if it's about who may use a folder or a file,
// adds the number of the user that the hub runs as: in a container that user has no
// name that the machine knows.
func namingHubUser(checkError error) error {
	if errors.Is(checkError, fs.ErrPermission) || errors.Is(checkError, errOpenToOthers) || errors.Is(checkError, vault.ErrMasterKeyPermissions) {
		return fmt.Errorf("%w; the hub runs as the user with the number %d, to whom its folders and the files in them have to belong", checkError, os.Geteuid())
	}
	return checkError
}
