package hub

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"elohim/internal/hub/backup"
	"elohim/internal/hub/database"
	"elohim/internal/hub/restore"
)

// withWayBack returns migrateError, an error of database.MigrateMain. If that has refused the data of a
// newer hub, it adds which version that was, and how the user gets a working hub again: with that
// version, or with the command that goes back to the newest snapshot that this version can use.
func withWayBack(ctx context.Context, config Config, migrateError error) error {
	newerError, isNewer := errors.AsType[*database.NewerSchemaError](migrateError)
	if !isNewer {
		return migrateError
	}
	newerVersion := "a newer version"
	if backup.IsHubVersion(newerError.MigratingVersion) {
		newerVersion = fmt.Sprintf("version %s", newerError.MigratingVersion)
	}
	refusal := fmt.Errorf("%w, because %s of the hub has changed it. This version has changed nothing", migrateError, newerVersion)
	snapshots, findError := restore.FindUpdateSnapshots(ctx, config.DataDirectory)
	switch {
	case findError != nil:
		return fmt.Errorf("%w. To go on, start %s again. Whether there is data from before the update isn't known: %w", refusal, newerVersion, findError)
	case len(snapshots.Usable) == 0:
		return fmt.Errorf("%w. There is no data from before the update that it could go back to, so start %s again", refusal, newerVersion)
	}
	newestSnapshot := snapshots.Usable[0]
	settings := ""
	if !config.InContainer {
		settings = " with the hub's settings"
	}
	// The command comes last, so that nothing after it is taken for a part of the name.
	return fmt.Errorf("%w. To go on with the data as it is, start %s again. To go back to the data from before the update from %s, stop the hub and run this command%s; without the name, it lists everything that can be restored: %s",
		refusal, newerVersion, newestSnapshot.HubVersion, settings, RestoreCommandLine(config.InContainer, newestSnapshot.Name))
}

// RestoreCommandLine returns the line with which the user runs the command "restore" with arguments.
func RestoreCommandLine(inContainer bool, arguments ...string) string {
	program := "elohim-hub"
	if inContainer {
		program = "docker compose run --rm elohim-hub"
	}
	return strings.Join(append([]string{program, "restore"}, arguments...), " ")
}
