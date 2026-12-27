//go:build integration

// Command backupprobe shows what the hub sees of the folder of its backups, and makes a backup
// there. The integration tests of cmd/elohim-hub run it in the hub's container, with the hub's
// settings, in place of the API that will show the same.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"elohim/internal/hub"
	"elohim/internal/hub/backup"
	"elohim/internal/hub/database"
	"elohim/internal/hub/vault"
	"elohim/internal/shared/version"
)

// report is what the probe prints after each look, as a line of JSON.
type report struct {
	State        backup.State `json:"state"`
	Reason       string       `json:"reason"`
	FileSystem   string       `json:"fileSystem"`
	FreeSize     int64        `json:"freeSize"`
	IsOnDataDisk bool         `json:"isOnDataDisk"`
	BackupNames  []string     `json:"backupNames"`
}

func main() {
	if probeError := probe(); probeError != nil {
		fmt.Fprintln(os.Stderr, probeError)
		os.Exit(1)
	}
}

// probe makes one backup if the first argument is "backup", and otherwise looks at the folder
// again and again until the container is stopped, in one process as the hub does.
func probe() error {
	signalContext, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stopSignals()
	config, configError := hub.LoadConfig(nil, os.Getenv, os.Stderr)
	if configError != nil {
		return configError
	}
	folder := backup.NewFolder(backup.FolderConfig{
		Path: config.BackupDirectory, DataDirectory: config.DataDirectory,
		InContainer: config.InContainer, MountTable: config.MountTable, BlockDevices: config.BlockDevices,
	})
	if len(os.Args) == 2 && os.Args[1] == "backup" {
		return makeBackup(signalContext, config, folder)
	}
	for signalContext.Err() == nil {
		view, lookError := folder.Look(signalContext)
		if lookError != nil {
			return lookError
		}
		newReport := report{
			State: view.State, FileSystem: view.FileSystem, FreeSize: view.FreeSize, IsOnDataDisk: view.IsOnDataDisk,
			BackupNames: make([]string, 0, len(view.Listing.Backups)),
		}
		if view.Reason != nil {
			newReport.Reason = view.Reason.Error()
		}
		for _, file := range view.Listing.Backups {
			newReport.BackupNames = append(newReport.BackupNames, file.Name)
		}
		if printError := json.NewEncoder(os.Stdout).Encode(newReport); printError != nil {
			return printError
		}
		time.Sleep(200 * time.Millisecond)
	}
	return nil
}

// makeBackup makes a backup of the hub, which may be running, and prints its name.
func makeBackup(ctx context.Context, config hub.Config, folder *backup.Folder) (backupError error) {
	mainDatabase, openError := database.OpenExisting(ctx, filepath.Join(config.DataDirectory, "elohim.db"))
	if openError != nil {
		return openError
	}
	defer func() { backupError = errors.Join(backupError, mainDatabase.Close()) }()
	keyVault, openVaultError := vault.OpenExisting(ctx, mainDatabase, config.MasterKeyFile)
	if openVaultError != nil {
		return openVaultError
	}
	file, fileError := folder.Backup(ctx, backup.Config{
		DataDirectory: config.DataDirectory, KeyVault: keyVault, HubVersion: version.String(), Now: time.Now,
	}, true)
	if fileError != nil {
		return fileError
	}
	_, printError := fmt.Println(file.Name)
	return printError
}
