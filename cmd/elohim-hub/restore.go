package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	"unicode"

	"elohim/internal/hub"
	"elohim/internal/hub/backup"
	"elohim/internal/hub/restore"
	"elohim/internal/hub/vault"
)

// lastWorkingWarning is for replaced data that may be the only copy that works
// (restore.ReplacedData.IsLastWorking).
const lastWorkingWarning = "The hub hasn't started with its current data yet, so it isn't known whether that works. " +
	"The replaced data is the last that the hub has worked with: deleting it could delete the only copy that works. Start the hub first, and see whether it works."

// restoreCommand is a run of the command "restore". It's also the hub.RestoreConsole.
type restoreCommand struct {
	config                        hub.RestoreConfig
	standardInput                 *os.File
	standardOutput, standardError io.Writer
	// hasFinishedRestore is whether ReportFinishedRestore was called.
	hasFinishedRestore bool
}

// runRestore is the command "restore", with arguments after its name. It returns the exit code: 0
// once the list is printed, or the data is restored or deleted (or for -help), and 1 for an error,
// also if the folder of the backups can't be read. What restores and deletes nothing writes nothing
// to standardOutput, but for the list.
func runRestore(
	ctx context.Context, arguments []string, lookupEnvironment func(string) string, standardInput *os.File, standardOutput, standardError io.Writer,
) int {
	config, configError := hub.LoadRestoreConfig(arguments, lookupEnvironment, standardError)
	if errors.Is(configError, flag.ErrHelp) {
		writeStandardError(standardError, "\n"+inParagraphs(
			"If the data needs another master key than the hub's, the command asks for it and doesn't show it. It can also read the key from a file or a pipe on standard input, "+
				"which with Docker takes -T after \"docker compose run --rm\". Don't type the key then: with -T, what you type is shown."))
		return 0
	}
	command := &restoreCommand{config: config, standardInput: standardInput, standardOutput: standardOutput, standardError: standardError}
	if configError != nil {
		command.printError(fmt.Sprintf("elohim-hub restore: %v\n", configError))
		return 1
	}
	// Otherwise a broken pipe ends the program before it can say what it has done.
	signal.Ignore(syscall.SIGPIPE)
	defer signal.Reset(syscall.SIGPIPE)
	logger := slog.New(slog.NewTextHandler(standardError, nil))
	switch {
	case config.DeletesReplacedData:
		return command.deleteReplacedData(ctx, logger)
	case config.Name == "":
		return command.list(ctx)
	}
	return command.restore(ctx, logger)
}

// list prints what the hub can be restored from.
func (command *restoreCommand) list(ctx context.Context) int {
	restorable, listError := hub.ListRestorable(ctx, command.config)
	if listError != nil {
		command.printError(fmt.Sprintf("elohim-hub restore: %v\n", listError))
		return 1
	}
	text, isComplete := command.listText(restorable)
	if printError := command.print(text); printError != nil {
		command.printError(fmt.Sprintf("elohim-hub restore: printing the list: %v\n", printError))
		return 1
	}
	if !isComplete {
		return 1
	}
	return 0
}

// listText returns what list prints. isComplete is false if the folder of the backups, or the
// replaced data, couldn't be read.
func (command *restoreCommand) listText(restorable hub.Restorable) (text string, isComplete bool) {
	problem := command.folderProblem(restorable.Folder)
	listing := restorable.Folder.Listing
	hasBackups := problem == "" && len(listing.Backups) > 0
	parts := make([]string, 0, 8)
	switch {
	case problem != "":
		parts = append(parts, inParagraphs(problem))
	case !hasBackups && len(listing.Unreadable) == 0:
		parts = append(parts, inParagraphs("There are no backups in the folder. One that was renamed isn't listed."))
	case hasBackups:
		parts = append(parts, "The backups in the folder, the newest first:\n", backupRows(listing.Backups, restorable.MasterKeyID))
	}
	if problem == "" && len(listing.Unreadable) > 0 {
		parts = append(parts, "The hub can't read these files:\n", unreadableRows(listing.Unreadable))
	}
	if problem == "" && listing.HasMore {
		parts = append(parts, inParagraphs(fmt.Sprintf(
			"The list ends here, at the newest %d. There are older ones in the folder, which can be restored by their names too.", backup.MaximumListedFiles)))
	}
	switch {
	case restorable.IsUnfinished:
		parts = append(parts, inParagraphs("A restore is under way, or was interrupted. The next start of the hub finishes one that was interrupted, and so does this command before it restores something. "+
			"Afterwards, replaced-data is the data that the hub had before that restore. It isn't listed until then."))
	case restorable.ReplacedError != nil:
		parts = append(parts, inParagraphs(fmt.Sprintf("The hub can't use the data that the last restore replaced: %v.", restorable.ReplacedError)))
	case restorable.ReplacedData != nil:
		parts = append(parts, "The data that the last restore replaced:\n", fmt.Sprintf("  %s\n      the hub's data until %s, %s\n",
			restore.ReplacedDataName, timeText(restorable.ReplacedData.ReplacedAt), sizeText(restorable.ReplacedData.Size)))
		if restorable.ReplacedData.IsLastWorking {
			parts = append(parts, inParagraphs(lastWorkingWarning))
		}
	}
	if hasBackups || restorable.ReplacedData != nil {
		parts = append(parts, command.howToRestore())
	}
	isComplete = (problem == "" || restorable.Folder.State == backup.StateNotSetUp) && restorable.ReplacedError == nil
	return strings.Join(parts, "\n"), isComplete
}

// howToRestore says how to restore something from the list.
func (command *restoreCommand) howToRestore() string {
	if command.config.Hub.InContainer {
		return "To restore one, stop the hub and give its name:\n\n  docker compose stop\n" + command.commandLine("<name>")
	}
	return command.withCommand("To restore one, stop the hub and give its name", "<name>")
}

// withCommand returns introduction as a paragraph, and after it the line with which the user runs this
// command with arguments. Outside the container that needs the settings that the command has now,
// some of which can be flags.
func (command *restoreCommand) withCommand(introduction string, arguments ...string) string {
	if !command.config.Hub.InContainer {
		introduction += ", with the same settings"
	}
	return inParagraphs(introduction+":") + "\n" + command.commandLine(arguments...)
}

// commandLine returns the line with which the user runs this command with arguments.
func (command *restoreCommand) commandLine(arguments ...string) string {
	program := "elohim-hub"
	if command.config.Hub.InContainer {
		program = "docker compose run --rm elohim-hub"
	}
	return fmt.Sprintf("  %s\n", strings.Join(append([]string{program, "restore"}, arguments...), " "))
}

// folderProblem says why there is no list of the backups and what to do about it, or is empty if
// there is one.
func (command *restoreCommand) folderProblem(view backup.View) string {
	switch view.State {
	case backup.StateNotSetUp:
		if command.config.Hub.InContainer {
			return "No folder for backups is set up. In compose.yaml, take away the # in front of the line with /var/lib/elohim-hub-backup."
		}
		return "No folder for backups is set up. Name it with --backup-dir or ELOHIM_BACKUP_DIR."
	case backup.StateMissing:
		if command.config.Hub.InContainer {
			return `The folder "backups" is missing in the folder of the machine that compose.yaml names for the backups, so usually /mnt/elohim/backups. If the backups are on another disk or a share, mount that there.`
		}
		return "The folder of the backups is missing. If it's on another disk or a share, mount that first."
	case backup.StateUnanswered:
		return "The folder of the backups doesn't answer. If it's on a share, check that the share can be reached. If its disk was asleep, try again."
	case backup.StateUnreadable:
		problem := fmt.Sprintf("The folder of the backups can't be read: %v.", view.Reason)
		if errors.Is(view.Reason, fs.ErrPermission) {
			problem += fmt.Sprintf(" The user with the number %d has to be allowed to read it.", os.Geteuid())
		}
		return problem
	}
	if view.IsListingOld {
		return "The folder of the backups is too slow to list what is in it. A backup whose name you know can still be restored."
	}
	return ""
}

// backupRows returns the rows of the backups in the list. masterKeyID is that of the hub, or empty.
func backupRows(files []backup.File, masterKeyID string) string {
	var rows strings.Builder
	for _, file := range files {
		// Until a backup is restored, all of this is only what its file claims.
		fmt.Fprintf(&rows, "  %s\n      %s, %s, %s", file.Name, timeText(file.Manifest.CreatedAt), file.Manifest.HubVersion, sizeText(file.Size))
		checkError := file.CheckRestorable(masterKeyID)
		isNewer := errors.Is(checkError, backup.ErrNewer)
		switch {
		case file.Manifest.HasHistory():
			rows.WriteString(", with the metric history")
		case !isNewer: // of a newer one, it may not be known
			rows.WriteString(", without the metric history")
		}
		rows.WriteString("\n")
		switch {
		case isNewer:
			rows.WriteString("      can't be restored here: it's from a newer version of the hub\n")
		case errors.Is(checkError, backup.ErrOtherKey):
			fmt.Fprintf(&rows, "      needs the master key with the ID %s, which the hub doesn't have\n", file.Manifest.MasterKeyID)
		case checkError != nil:
			fmt.Fprintf(&rows, "      can't be restored: %v\n", checkError)
		}
	}
	return rows.String()
}

func unreadableRows(files []backup.UnreadableFile) string {
	var rows strings.Builder
	for _, file := range files {
		fmt.Fprintf(&rows, "  %s\n      %v\n", file.Name, file.ReadError)
	}
	return rows.String()
}

// timeText returns a time as the command prints it: in UTC, as the names of backups have it.
func timeText(moment time.Time) string {
	return moment.UTC().Format("2006-01-02 15:04 UTC")
}

// sizeText returns a size in the units that the rest of the hub uses.
func sizeText(size int64) string {
	const mebibyte = 1 << 20
	return fmt.Sprintf("%.1f MiB", float64(size)/mebibyte)
}

// restore puts the data with the name that was given in the place of the hub's.
func (command *restoreCommand) restore(ctx context.Context, logger *slog.Logger) int {
	restored, restoreError := hub.RestoreData(ctx, command.config, command, logger)
	if restoreError != nil {
		return command.reportFailure(restoreError)
	}
	if printError := command.print(command.restoredText(restored)); printError != nil {
		command.printError(fmt.Sprintf("elohim-hub restore: the data is restored, but printing that failed: %v\nStart the hub now.\n", printError))
		return 1
	}
	return 0
}

// restoredText returns what restore prints.
func (command *restoreCommand) restoredText(restored hub.RestoredData) string {
	createdAt := timeText(restored.Content.CreatedAt)
	source := fmt.Sprintf("The hub's data is now that of the backup %s, from %s.", restored.Content.BackupName, createdAt)
	if restored.Content.BackupName == restore.ReplacedDataName {
		source = fmt.Sprintf("The hub's data is now the one that it had until %s.", createdAt)
	}
	parts := make([]string, 0, 7)
	parts = append(parts, inParagraphs(source))
	if replacedData := restored.ReplacedData; replacedData != nil {
		parts = append(parts, command.withCommand(fmt.Sprintf(
			"The data that it had until %s is kept, until the next restore has worked. It takes up %s. To go back to it, stop the hub and run this",
			timeText(replacedData.ReplacedAt), sizeText(replacedData.Size)), restore.ReplacedDataName))
		if restored.IsKeyFileMounted {
			parts = append(parts, inParagraphs("It needs the master key that the hub had then. If you put another one in its place for this restore, keep the old one for as long as this data."))
		}
	}
	parts = append(parts, inParagraphs(
		"If a hub with the same data runs elsewhere, for example on the old machine, stop it for good before you start this one. Otherwise the two lock each other out of the agents."))
	if command.config.Hub.InContainer {
		return strings.Join(append(parts, "Start the hub now:\n", "  docker compose up -d\n"), "\n")
	}
	return strings.Join(append(parts, "Start the hub now.\n"), "\n")
}

// deleteReplacedData deletes the replaced data.
func (command *restoreCommand) deleteReplacedData(ctx context.Context, logger *slog.Logger) int {
	if deleteError := hub.DeleteReplacedData(ctx, command.config, command, logger); deleteError != nil {
		return command.reportFailure(deleteError)
	}
	if printError := command.print("The replaced data is deleted.\n"); printError != nil {
		command.printError(fmt.Sprintf("elohim-hub restore: the replaced data is deleted, but printing that failed: %v\n", printError))
		return 1
	}
	return 0
}

// reportFailure says on standardError why nothing was restored or deleted, and what to do, and
// returns the exit code.
func (command *restoreCommand) reportFailure(failure error) int {
	reason, advice := command.explain(failure)
	parts := append([]string{fmt.Sprintf("elohim-hub restore: %s\n", reason)}, advice...)
	outcome := "Nothing was changed.\n"
	if command.hasFinishedRestore {
		outcome = "Nothing else was changed.\n"
	}
	isUnfinished := errors.Is(failure, restore.ErrUnfinished)
	// Deleting can fail in the middle. What has begun can't be stopped any more.
	mayBeDeleted := command.config.DeletesReplacedData && !errors.Is(failure, restore.ErrNoReplacedData) && !errors.Is(failure, restore.ErrInUse)
	if !isUnfinished && !mayBeDeleted {
		parts = append(parts, outcome)
	}
	command.printError(strings.Join(parts, "\n"))
	return 1
}

// explain returns why something failed, and what to do about it, in paragraphs. reason is all of
// failure: other errors can be joined to the one that the advice is for, such as one about what
// couldn't be deleted.
func (command *restoreCommand) explain(failure error) (reason string, advice []string) {
	spaceError, isWithoutSpace := errors.AsType[*restore.NoSpaceError](failure)
	switch {
	case errors.Is(failure, context.Canceled):
		return fmt.Sprintf("it was interrupted: %v", failure), nil
	case errors.Is(failure, restore.ErrInUse):
		if command.config.Hub.InContainer {
			return failure.Error(), []string{"Stop the hub first:\n", "  docker compose stop\n"}
		}
		return failure.Error(), []string{"Stop the hub first.\n"}
	case errors.Is(failure, hub.ErrReplacedDataChanged):
		return failure.Error(), []string{command.withCommand("This says what replaced-data is now")}
	case errors.Is(failure, hub.ErrUnknownBackup), errors.Is(failure, backup.ErrUnusable):
		return failure.Error(), []string{command.withCommand("This lists the backups, or says what to do about the folder")}
	case errors.Is(failure, restore.ErrKeyFileMounted):
		return failure.Error(), []string{inParagraphs(
			"Put that key into the file that is mounted there, such as the one of a Docker secret, and run this again. " +
				"If the hub has data already, keep the old key for as long as the data that this restore replaces: going back to that needs it.")}
	case isWithoutSpace && spaceError.ReplacedSize > 0:
		sizeSentence := fmt.Sprintf("The data that the last restore replaced takes up %s.", sizeText(spaceError.ReplacedSize))
		if spaceError.IsReplacedLastWorking {
			sizeSentence = fmt.Sprintf("%s %s", sizeSentence, lastWorkingWarning)
		}
		if spaceError.DeletionError != nil {
			return failure.Error(), []string{inParagraphs(sizeSentence, fmt.Sprintf("This command can't delete it: %v.", spaceError.DeletionError))}
		}
		return failure.Error(), []string{inParagraphs(sizeSentence), command.withCommand("If you don't need the replaced data any more, this deletes it for good", "--delete-replaced")}
	}
	return failure.Error(), nil
}

// ReportFinishedRestore implements hub.RestoreConsole.
func (command *restoreCommand) ReportFinishedRestore() {
	command.hasFinishedRestore = true
	command.printError("An earlier restore was interrupted. It's finished now.\n\n")
}

// AskForMasterKey implements hub.RestoreConsole. It reads the key from standard input, which
// doesn't show it if it's a terminal. For anything else, it can't tell whether what is typed is
// shown: with docker compose run -T, the terminal is on the other side of a pipe.
func (command *restoreCommand) AskForMasterKey(ctx context.Context, masterKeyID string) (_ *vault.Vault, askError error) {
	need := fmt.Sprintf("This data needs the master key with the ID %s, which the hub doesn't have.", masterKeyID)
	if masterKeyID == "" {
		need = "The hub had no usable master key when this data was replaced, so it isn't known which one the data needs. The hub's next start checks the one that you give."
	}
	show, isTerminal, hideError := hideInput(command.standardInput)
	if hideError != nil {
		return nil, hideError
	}
	prompt := func() {}
	if isTerminal {
		defer func() {
			askError = errors.Join(askError, show())
			command.printError("\n\n") // the terminal hasn't shown the end of the line either
		}()
		command.printError(inParagraphs(need, "Paste the whole line that you saved, which begins with elohim-master-key-v1:, and press Enter. It isn't shown.") + "\n")
		prompt = func() { command.printError("Master key: ") }
	} else {
		source := "The key is read from standard input. If you type it, it can be shown."
		if command.config.Hub.InContainer {
			source = "The key is read from standard input. With -T, a key that you type is shown. Without -T, this command asks for it and doesn't show it."
		}
		command.printError(inParagraphs(need, source) + "\n")
	}
	line, readError := readLine(ctx, command.standardInput, prompt)
	if errors.Is(readError, io.EOF) {
		if command.config.Hub.InContainer {
			return nil, errors.New("no master key was given: run this in a terminal without -T, or give the key in a file or a pipe on standard input")
		}
		return nil, errors.New("no master key was given: run this in a terminal, or give the key in a file or a pipe on standard input")
	}
	if readError != nil {
		return nil, fmt.Errorf("reading the master key: %w", readError)
	}
	typedKey, parseError := vault.ParseMasterKey(line)
	// Without parseError, which is about a file.
	if errors.Is(parseError, vault.ErrMasterKeyVersion) {
		return nil, errors.New("this hub can't read this version of a master key: it reads only lines with elohim-master-key-v1: at their start")
	}
	if parseError != nil {
		return nil, errors.New("this isn't a master key: give the whole line that you saved, with elohim-master-key-v1: at its start")
	}
	return typedKey, nil
}

// print writes text to standard output.
func (command *restoreCommand) print(text string) error {
	_, printError := io.WriteString(command.standardOutput, printable(text))
	return printError
}

func (command *restoreCommand) printError(text string) {
	writeStandardError(command.standardError, printable(text))
}

// printable returns text with a question mark in place of every character that a terminal could
// take for a command, or that doesn't show. Names and texts from the folder of the backups are
// checked where they are read. This is for what a check there may miss.
func printable(text string) string {
	return strings.Map(func(character rune) rune {
		if character == '\n' || unicode.IsPrint(character) {
			return character
		}
		return '?'
	}, text)
}
