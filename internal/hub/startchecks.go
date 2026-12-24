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

	"elohim/internal/hub/database"
	"elohim/internal/hub/vault"
)

// checkStart checks what a start relies on, and returns whether the hub has a main
// database already. Run calls it before it migrates anything and before it logs or
// audits a new master key, since a new version that migrates and then refuses to start
// leaves a database that the old version refuses too. In the container it has also
// created nothing yet when it refuses the volumes. The one thing that it leaves behind
// is a missing data folder, which it creates.
func checkStart(ctx context.Context, config Config, logger *slog.Logger) (hasMainDatabase bool, checkError error) {
	var volumes containerVolumes
	if config.InContainer {
		var volumesError error
		if volumes, volumesError = findContainerVolumes(config); volumesError != nil {
			return false, volumesError
		}
	}
	directoryError := checkDataDirectory(config.DataDirectory)
	isDirectoryMissing := errors.Is(directoryError, os.ErrNotExist)
	if directoryError != nil && !isDirectoryMissing {
		return false, directoryError
	}
	hasMainDatabase, inspectError := fileExists(mainDatabasePath(config.DataDirectory))
	if inspectError != nil {
		return false, inspectError
	}
	if config.InContainer && !hasMainDatabase {
		if leftoverKeyError := checkNoLeftoverKey(config, volumes, logger); leftoverKeyError != nil {
			return false, leftoverKeyError
		}
	}

	if isDirectoryMissing {
		if createDirectoryError := os.MkdirAll(config.DataDirectory, 0o700); createDirectoryError != nil {
			return false, fmt.Errorf("creating ELOHIM_DATA_DIR %s: %w", config.DataDirectory, createDirectoryError)
		}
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
	data, masterKey mount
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
	mounts, parseError := parseMounts(string(mountTable))
	if parseError != nil {
		return containerVolumes{}, fmt.Errorf("reading what is mounted in the container: %w", parseError)
	}
	dataMount, _, dataError := mountHolding(mounts, config.DataDirectory)
	if dataError != nil {
		return containerVolumes{}, dataError
	}
	keyMount, isKeyFileMounted, keyError := mountHolding(mounts, config.MasterKeyFile)
	if keyError != nil {
		return containerVolumes{}, keyError
	}

	keyFolder := filepath.Dir(config.MasterKeyFile)
	var losses, missingLines []string
	if reason := dataMount.lossReason(); reason != "" {
		losses = append(losses, fmt.Sprintf("the data folder %s %s", config.DataDirectory, reason))
		missingLines = append(missingLines, volumeLine(config.DataDirectory))
	}
	// Whoever mounts the key file itself brings it along at each start, also from memory:
	// Swarm does with its secrets, and so do tools that decrypt a key into /run. If it's
	// missing once, the hub refuses to start.
	isKeyBroughtAlong := isKeyFileMounted && keyMount.isInMemory()
	// By default the key is in the data folder, which needs only one line then.
	if reason := keyMount.lossReason(); reason != "" && !isKeyBroughtAlong && (len(losses) == 0 || keyFolder != config.DataDirectory) {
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

// mountHolding returns the mount that path, an absolute one, lies on or, if there is
// nothing at path yet, would lie on, and whether path is itself what is mounted.
func mountHolding(mounts []mount, path string) (holder mount, isMounted bool, holderError error) {
	resolvedPath, resolveError := withoutSymbolicLinks(path)
	if resolveError != nil {
		return mount{}, false, resolveError
	}
	holder, holderError = mountOf(mounts, resolvedPath)
	return holder, holder.point == resolvedPath, holderError
}

// keyLiesWithData reports whether a copy of what is mounted for the data has the
// master key too.
func (volumes containerVolumes) keyLiesWithData() bool {
	return volumes.masterKey.device == volumes.data.device && isWithin(volumes.masterKey.root, volumes.data.root)
}

// checkNoLeftoverKey returns an error if a hub without a main database has a master
// key: the volume of the data is then probably another one than before, and an empty hub
// would look as if everything were lost. If the key file is itself mounted, the first
// start looks the same, so that only gives a warning.
func checkNoLeftoverKey(config Config, volumes containerVolumes, logger *slog.Logger) error {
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
