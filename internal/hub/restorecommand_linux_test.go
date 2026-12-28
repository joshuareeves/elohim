package hub

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"elohim/internal/hub/backup"
	"elohim/internal/hub/restore"
	"elohim/internal/hub/vault"
)

// Tests for spec m2/backup, ACs 7 to 9 and 11: what the command "restore" does, with a share that
// hangs and in a container that a test can only pretend. AC numbers refer to the spec.
// cmd/elohim-hub has the tests of the command itself.

// testConsole is a RestoreConsole whose user gives key, or has none if it's nil.
type testConsole struct {
	key                  *vault.Vault
	askedIDs             []string
	finishedRestoreCount int
}

func (console *testConsole) ReportFinishedRestore() { console.finishedRestoreCount++ }

func (console *testConsole) AskForMasterKey(_ context.Context, masterKeyID string) (*vault.Vault, error) {
	console.askedIDs = append(console.askedIDs, masterKeyID)
	if console.key == nil {
		return nil, errors.New("no key")
	}
	return console.key, nil
}

// slowShare stands in for a share: each file operation on it takes duration, and the one with the
// number hangsFrom, from 1, hangs with all later ones until answers is closed.
type slowShare struct {
	duration       time.Duration
	hangsFrom      atomic.Int64
	answers        chan struct{}
	operationCount atomic.Int64
}

func (share *slowShare) beforeOperation() {
	operationNumber := share.operationCount.Add(1)
	time.Sleep(share.duration)
	if hangsFrom := share.hangsFrom.Load(); hangsFrom > 0 && operationNumber >= hangsFrom {
		<-share.answers
	}
}

// newHangingShare returns a slowShare without a delay. It hangs from the operation with the number
// hangsFrom until answers is closed.
func newHangingShare(hangsFrom int64, answers chan struct{}) *slowShare {
	share := &slowShare{answers: answers}
	share.hangsFrom.Store(hangsFrom)
	return share
}

// folderOn returns the folder of the backups for config, which lies on share.
func folderOn(config Config, share *slowShare) *backup.Folder {
	return backup.NewFolder(backup.FolderConfig{
		Path: config.BackupDirectory, DataDirectory: config.DataDirectory, MountTable: config.MountTable, BlockDevices: config.BlockDevices,
		BeforeOperation: share.beforeOperation,
	})
}

// longestWait is the most that the command waits for a share that has stopped answering, whatever
// it was doing: the look at the folder and the file operation that hangs, in each of the two uses
// of the folder.
const longestWait = 2 * (3*time.Second + time.Minute)

// Decision "A share that hangs never holds up the hub", AC-8: at whatever file operation the share
// hangs, the command gives up, and nothing has changed. It doesn't wait for the share to answer.
func TestRestoreFromAShareThatHangs(test *testing.T) {
	restored := newRestoredHub(test)
	hangCount := 0
	for hangsFrom, hasEnded := int64(1), false; !hasEnded; hangsFrom++ {
		// The keys are the same, and what a restore changes in the data is another test's.
		namesBefore := folderNames(test, restored.config.DataDirectory)
		synctest.Test(test, func(test *testing.T) {
			share := newHangingShare(hangsFrom, make(chan struct{}))
			startedAt := time.Now()
			_, restoreError := restoreData(context.Background(), RestoreConfig{Hub: restored.config, Name: restored.backup.Name}, folderOn(restored.config, share),
				&testConsole{}, slog.New(slog.DiscardHandler))
			if duration := time.Since(startedAt); duration > longestWait {
				test.Errorf("operation %d hangs: the command takes %s, want at most %s", hangsFrom, duration, longestWait)
			}
			if hasEnded = restoreError == nil; !hasEnded {
				hangCount++
				if !errors.Is(restoreError, backup.ErrUnanswered) && !errors.Is(restoreError, backup.ErrUnusable) {
					test.Errorf("operation %d hangs: the error is %v, want that the folder doesn't answer", hangsFrom, restoreError)
				}
				if _, unfinishedError := os.Stat(filepath.Join(restored.config.DataDirectory, restore.ReplacedDataName)); !errors.Is(unfinishedError, os.ErrNotExist) {
					test.Errorf("operation %d hangs: there is replaced data (%v), want none", hangsFrom, unfinishedError)
				}
			}
			close(share.answers)
			synctest.Wait()
		})
		if names := folderNames(test, restored.config.DataDirectory); !hasEnded && !slices.Equal(names, namesBefore) {
			// What was being read is deleted by the next run or start.
			names = slices.DeleteFunc(names, func(name string) bool { return strings.HasPrefix(name, "restoring-") })
			if !slices.Equal(names, namesBefore) {
				test.Errorf("operation %d hung: the data folder has %v, want %v", hangsFrom, names, namesBefore)
			}
		}
	}
	if hangCount < 20 {
		test.Errorf("the share hung at %d operations, so the test shows little", hangCount)
	}
}

// AC-7: the list says of a folder that hangs that it doesn't answer, and of one that is too slow
// that there is no list. It waits for one that is only slow. It has the replaced data in each case.
func TestListOfASlowShare(test *testing.T) {
	restored := newRestoredHub(test)
	restored.restoreInto(test, restored.config, restore.Order{})
	crowdedConfig := restored.config
	crowdedConfig.BackupDirectory = test.TempDir()
	for fileNumber := range 500 {
		// Each is a file that has to be opened, but none is a backup.
		path := filepath.Join(crowdedConfig.BackupDirectory, fmt.Sprintf("elohim-backup-20261220T184000Z-v0.1.%d.tar", fileNumber))
		if writeError := os.WriteFile(path, nil, 0o600); writeError != nil {
			test.Fatal(writeError)
		}
	}
	for _, testCase := range []struct {
		name                     string
		config                   Config
		share                    *slowShare
		wantState                backup.State
		isListed                 bool
		minimumWait, maximumWait time.Duration
	}{
		{"hangs at once", restored.config, newHangingShare(1, nil), backup.StateUnanswered, false, 0, 3 * time.Second},
		{"hangs later", restored.config, newHangingShare(5, nil), backup.StateUnanswered, false, 0, 3 * time.Second},
		{"slow", restored.config, &slowShare{duration: 400 * time.Millisecond}, backup.StateUsable, true, 3 * time.Second, slowListLimit},
		{"too slow", crowdedConfig, &slowShare{duration: 400 * time.Millisecond}, backup.StateUsable, false, slowListLimit, slowListLimit + 3*time.Second},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			synctest.Test(test, func(test *testing.T) {
				testCase.share.answers = make(chan struct{})
				startedAt := time.Now()

				restorable, listError := listRestorable(context.Background(), testCase.config, folderOn(testCase.config, testCase.share))

				if duration := time.Since(startedAt); listError != nil || duration < testCase.minimumWait || duration > testCase.maximumWait {
					test.Errorf("the list took %s (%v), want %s to %s", duration, listError, testCase.minimumWait, testCase.maximumWait)
				}
				if view := restorable.Folder; view.State != testCase.wantState || (len(view.Listing.Backups) == 1) != testCase.isListed || view.IsListingOld != (testCase.name == "too slow") {
					test.Errorf("the folder is %+v, want the state %s, and the backup: %t", view, testCase.wantState, testCase.isListed)
				}
				if restorable.ReplacedData == nil {
					test.Error("the list doesn't have the replaced data")
				}
				close(testCase.share.answers)
				time.Sleep(time.Hour) // in which the look ends
			})
		})
	}
}

// AC-9: a hub without a key, or with another, asks for the one of the backup by its ID. The one
// that is given has to fit, and nothing has changed as long as it doesn't. With its own key the hub
// asks for none.
func TestRestoreAsksOnlyForAKeyThatItNeeds(test *testing.T) {
	restored, current := newRestoredHub(test), newRestoredHub(test)
	wantID := restored.keyVault.MasterKeyID()
	emptyConfig := testConfig(ownerOnlyDirectory(test), "127.0.0.1:0")
	emptyConfig.MountTable, emptyConfig.BlockDevices = linuxMountTable, linuxBlockDevices
	for _, testCase := range []struct {
		name      string
		config    Config
		key       *vault.Vault
		wantIDs   []string
		wantError error
	}{
		{"another key, and a wrong one given", current.config, current.keyVault, []string{wantID}, backup.ErrOtherKey},
		{"no key, and a wrong one given", emptyConfig, current.keyVault, []string{wantID}, backup.ErrOtherKey},
		{"no key", emptyConfig, restored.keyVault, []string{wantID}, nil},
		{"another key", current.config, restored.keyVault, []string{wantID}, nil},
		{"by now its own", current.config, nil, nil, nil},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			config, console := testCase.config, &testConsole{key: testCase.key}
			config.BackupDirectory = restored.config.BackupDirectory
			namesBefore := folderNames(test, config.DataDirectory)

			result, restoreError := RestoreData(context.Background(), RestoreConfig{Hub: config, Name: restored.backup.Name}, console, slog.New(slog.DiscardHandler))

			if !errors.Is(restoreError, testCase.wantError) || !slices.Equal(console.askedIDs, testCase.wantIDs) {
				test.Fatalf("the error is %v, want %v, and the command asked for %v, want %v", restoreError, testCase.wantError, console.askedIDs, testCase.wantIDs)
			}
			if restoreError != nil {
				names := slices.DeleteFunc(folderNames(test, config.DataDirectory), func(name string) bool { return name == "hub.lock" })
				if want := slices.DeleteFunc(namesBefore, func(name string) bool { return name == "hub.lock" }); !slices.Equal(names, want) {
					test.Errorf("the data folder has %v, want %v", names, want)
				}
				return
			}
			checkRestoredKeys(test, config, wantID, storedTLSCertificate(test, restored.config.DataDirectory))
			if result.Content.BackupName != restored.backup.Name || result.IsKeyFileMounted {
				test.Errorf("the command says that it has restored %+v", result)
			}
		})
	}
}

// Decision "If the key is a Docker secret", AC-9: a key file that is mounted can't be replaced, so
// the command doesn't ask for a key. It says which one has to be put there.
func TestRestoreAsksForNoKeyThatItCannotStore(test *testing.T) {
	restored, current := newRestoredHub(test), newRestoredHub(test)
	config, console := current.config, &testConsole{key: restored.keyVault}
	config.BackupDirectory, config.MasterKeyFile = restored.config.BackupDirectory, "/proc"
	_, restoreError := RestoreData(context.Background(), RestoreConfig{Hub: config, Name: restored.backup.Name}, console, slog.New(slog.DiscardHandler))
	if !errors.Is(restoreError, restore.ErrKeyFileMounted) || !strings.Contains(restoreError.Error(), restored.keyVault.MasterKeyID()) || len(console.askedIDs) != 0 {
		test.Errorf("the error is %v, and the command asked for %v; want that the key file is mounted, with the key's ID, and no question", restoreError, console.askedIDs)
	}
}

// AC-7, decision "The command": as at the hub's start, both folders have to be on volumes in the
// container, and only the owner of the data folder may restore, who has it for himself. Neither the
// list nor a restore nor a deletion does anything otherwise.
func TestRestoreChecksTheFolders(test *testing.T) {
	restored := newRestoredHub(test)
	inContainer := func(mountLines ...string) Config {
		config := containerConfig(test, restored.config.DataDirectory, restored.config.MasterKeyFile, mountLines...)
		config.BackupDirectory = restored.config.BackupDirectory
		return config
	}
	openDirectory, foreignConfig := filepath.Join(test.TempDir(), "open"), restored.config
	if createError := os.Mkdir(openDirectory, 0o700); createError != nil {
		test.Fatal(createError)
	}
	//nolint:gosec // G302: too loose on purpose, which the command has to refuse
	if modeError := os.Chmod(openDirectory, 0o755); modeError != nil {
		test.Fatal(modeError)
	}
	openConfig, missingConfig := restored.config, restored.config
	openConfig.DataDirectory, missingConfig.DataDirectory, foreignConfig.DataDirectory = openDirectory, filepath.Join(openDirectory, "missing"), "/"
	for _, testCase := range []struct {
		name      string
		config    Config
		wantTexts []string
	}{
		{"no volume", inContainer(), []string{restored.config.DataDirectory, "volume"}},
		{"another user's folder", foreignConfig, []string{"belongs to the user with the number 0", fmt.Sprintf("the one with the number %d", os.Geteuid())}},
		{"a folder that is open to others", openConfig, []string{"0700"}},
		{"a missing folder", missingConfig, []string{"doesn't exist"}},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			if testCase.config.DataDirectory == "/" && os.Geteuid() == 0 {
				test.Skip("root owns the folder")
			}
			console, logger := &testConsole{}, slog.New(slog.DiscardHandler)
			_, listError := ListRestorable(context.Background(), RestoreConfig{Hub: testCase.config})
			_, restoreError := RestoreData(context.Background(), RestoreConfig{Hub: testCase.config, Name: restored.backup.Name}, console, logger)
			deleteError := DeleteReplacedData(context.Background(), RestoreConfig{Hub: testCase.config, DeletesReplacedData: true}, console, logger)
			for _, refusal := range []error{listError, restoreError, deleteError} {
				if refusal == nil {
					test.Fatalf("the list gives %v, the restore %v and the deletion %v, want errors", listError, restoreError, deleteError)
				}
				checkContains(test, refusal.Error(), testCase.wantTexts...)
			}
		})
	}
	volumes := []string{mountLine(dataVolumeRoot, restored.config.DataDirectory)}
	if _, restoreError := RestoreData(context.Background(), RestoreConfig{Hub: inContainer(volumes...), Name: "unknown"}, &testConsole{}, slog.New(slog.DiscardHandler)); !errors.Is(restoreError, ErrUnknownBackup) {
		test.Errorf("with volumes the error is %v, want %v", restoreError, ErrUnknownBackup)
	}
}

// AC-11: as long as an interrupted restore can't be finished, the command does nothing else, and
// says that the restore counts.
func TestRestoreThatCannotFinishAnInterruptedOne(test *testing.T) {
	restored, current := newRestoredHub(test), newRestoredHub(test)
	config := current.config
	config.BackupDirectory = restored.config.BackupDirectory
	obstacle := fmt.Sprintf("%s.replaced-%s", config.MasterKeyFile, current.keyVault.MasterKeyID())
	if createError := os.MkdirAll(filepath.Join(obstacle, "something"), 0o700); createError != nil {
		test.Fatal(createError)
	}
	console, logger := &testConsole{key: restored.keyVault}, slog.New(slog.DiscardHandler)
	for _, name := range []string{restored.backup.Name, restore.ReplacedDataName} {
		if _, restoreError := RestoreData(context.Background(), RestoreConfig{Hub: config, Name: name}, console, logger); !errors.Is(restoreError, restore.ErrUnfinished) {
			test.Errorf("%s: the error is %v, want %v", name, restoreError, restore.ErrUnfinished)
		}
	}
	if removeError := os.RemoveAll(obstacle); removeError != nil {
		test.Fatal(removeError)
	}
	if _, restoreError := RestoreData(context.Background(), RestoreConfig{Hub: config, Name: restore.ReplacedDataName}, console, logger); restoreError != nil || console.finishedRestoreCount != 1 {
		test.Errorf("without the obstacle the error is %v, and the command said %d times that it finished the restore, want none and once", restoreError, console.finishedRestoreCount)
	}
	checkRestoredKeys(test, config, current.keyVault.MasterKeyID(), storedTLSCertificate(test, config.DataDirectory))
}

// AC-7, AC-11: the flags and the name of "restore", in any order, over the variables. An error never
// repeats what was typed, which may be a key.
func TestLoadRestoreConfig(test *testing.T) {
	variables := map[string]string{
		"ELOHIM_DATA_DIR": "/srv/elohim", "ELOHIM_MASTER_KEY_FILE": "/run/secrets/key", "ELOHIM_BACKUP_DIR": "/srv/backups", "ELOHIM_PACKAGING": "container",
		"ELOHIM_LISTEN": "nowhere", "ELOHIM_LOG_LEVEL": "loud",
	}
	hub := Config{
		DataDirectory: "/srv/elohim", MasterKeyFile: "/run/secrets/key", BackupDirectory: "/srv/backups", InContainer: true, MountTable: linuxMountTable, BlockDevices: linuxBlockDevices,
	}
	otherHub := hub
	otherHub.DataDirectory, otherHub.MasterKeyFile, otherHub.BackupDirectory = "/srv/flag", "/run/flag", "/mnt/flag"
	folderFlags := []string{"--data-dir", "/srv/flag/", "--master-key-file=/run/flag", "--backup-dir", "/mnt/flag"}
	for _, testCase := range []struct {
		name      string
		arguments []string
		want      RestoreConfig
	}{
		{"nothing", nil, RestoreConfig{Hub: hub}},
		{"a name", []string{"replaced-data"}, RestoreConfig{Hub: hub, Name: "replaced-data"}},
		{"flags before the name", append(slices.Clone(folderFlags), "a name"), RestoreConfig{Hub: otherHub, Name: "a name"}},
		{"flags after the name", append([]string{"a name"}, folderFlags...), RestoreConfig{Hub: otherHub, Name: "a name"}},
		{"deleting", []string{"--delete-replaced"}, RestoreConfig{Hub: hub, DeletesReplacedData: true}},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			config, loadError := LoadRestoreConfig(testCase.arguments, environment(variables), io.Discard)
			if loadError != nil || config != testCase.want {
				test.Errorf("config %+v (%v), want %+v", config, loadError, testCase.want)
			}
		})
	}
	const pasted = "elohim-master-key-v1:pasted"
	for _, arguments := range [][]string{
		{"a name", pasted}, {"--" + pasted}, {"a name", "-" + pasted}, {"--delete-replaced", pasted}, {pasted, "--delete-replaced"}, {"--delete-replaced=" + pasted}, {"--data-dir"},
	} {
		var usage bytes.Buffer
		if _, loadError := LoadRestoreConfig(arguments, environment(variables), &usage); loadError == nil || !strings.Contains(loadError.Error(), "give one name") ||
			strings.Contains(loadError.Error()+usage.String(), "pasted") {
			test.Errorf("%q gives %v and %q, want an error that doesn't repeat it", arguments, loadError, &usage)
		}
	}
	if _, loadError := LoadRestoreConfig(nil, environment(nil), io.Discard); loadError == nil || !strings.Contains(loadError.Error(), "ELOHIM_DATA_DIR") {
		test.Errorf("without a data folder the error is %v, want one that names the setting", loadError)
	}
}
