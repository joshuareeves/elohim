package restore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"syscall"
	"testing"
	"time"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
	"elohim/internal/hub/vault"
)

// testBackup is what the backup that is restored in these tests says about itself, testRestoredID
// the ID in the name of the folder that it was read into, and testEarlierID that of an earlier
// restore.
var testBackup = Content{BackupName: "elohim-backup-20261220T000000Z-v0.1.0.tar", CreatedAt: time.Date(2026, time.December, 20, 0, 0, 0, 0, time.UTC), HubVersion: "v0.1.0"}

const (
	testRestoredID = "abcdefghijklmnopqrstuvwxyz"
	testEarlierID  = "earlierearlierearlierearli"
)

// testOrder is a restore from the page.
var testOrder = Order{Caller: &audit.Caller{UserID: "one", Username: "maple", SessionID: "two", SourceIP: "192.0.2.7"}, CodeStep: 42}

// swapCase is a state of a hub, and what a restore makes of it.
type swapCase struct {
	name          string
	isKeyWithData bool
	// initial is what there is before the restore, but for the folder of the restored backup.
	initial tree
	// restoresReplaced is whether the replaced data is restored, and not a backup.
	restoresReplaced bool
	// snapshotName is the name of the UpdateSnapshot that is restored, or empty for other data.
	snapshotName string
	// backupKey is the vault that the backup was read with.
	backupKey *vault.Vault
	// want is what there is once the restore is finished.
	want tree
}

// swapCases returns the cases, and the keys in them.
func swapCases(test *testing.T) (cases []swapCase, keys []testKey) {
	test.Helper()
	hubKey, otherKey, oldestKey := newTestKey(test, "KEY-OF-HUB"), newTestKey(test, "KEY-OF-BACKUP"), newTestKey(test, "KEY-FROM-BEFORE")
	replacedFolder, outdatedFolder, earlierFolder := folderInData(ReplacedDataName), folderInData(outdatedPrefix+"<ID>"), folderInData(outdatedPrefix+testEarlierID)
	const keyFile = keyFolder + "master.key"
	// asWanted is the same as the trees that readable returns have it.
	asWanted := func(files tree) tree { return files.readable(hubKey, otherKey, oldestKey) }
	awaited := func(restored plan) tree {
		restored.ID, restored.RestoredAt = testRestoredID, testTime
		if !IsUpdateSnapshotName(restored.Content.BackupName) { // which only the command restores
			restored.Order = testOrder
		}
		document, encodeError := json.Marshal(restored)
		if encodeError != nil {
			test.Fatal(encodeError)
		}
		return tree{dataFolder + awaitedName: string(document)}
	}
	ofBackup, ofReplaced := Restore{Content: testBackup}, Restore{Content: Content{BackupName: ReplacedDataName, CreatedAt: testTime, HubVersion: "v0.2.0"}}
	hubKeyID, otherKeyID, oldestKeyID := hubKey.vault.MasterKeyID(), otherKey.vault.MasterKeyID(), oldestKey.vault.MasterKeyID()

	cases = []swapCase{
		{
			name:      "a backup with the hub's key",
			initial:   joined(untouchedFiles, hubFiles(dataFolder, "current"), replacedSet(test, replacedFolder, "older", hubKey), tree{keyFolder: "", keyFile: hubKey.line}),
			backupKey: hubKey.vault,
			want: asWanted(joined(untouchedFiles, backupFiles(dataFolder, "backup"), replacedSet(test, replacedFolder, "current", hubKey), replacedSet(test, outdatedFolder, "older", hubKey),
				tree{keyFolder: "", keyFile: hubKey.line}, awaited(plan{Restore: ofBackup, MasterKeyID: hubKeyID, HasCurrentData: true, IsCurrentLastWorking: true}))),
		},
		{
			name: "a backup with another key",
			initial: joined(untouchedFiles, hubFiles(dataFolder, "current"), replacedSet(test, replacedFolder, "older", oldestKey),
				tree{keyFolder: "", keyFile: hubKey.line, replacedKeyPath(oldestKey): oldestKey.line}),
			backupKey: otherKey.vault,
			want: asWanted(joined(untouchedFiles, backupFiles(dataFolder, "backup"), replacedSet(test, replacedFolder, "current", hubKey), replacedSet(test, outdatedFolder, "older", oldestKey),
				tree{keyFolder: "", keyFile: otherKey.line, replacedKeyPath(hubKey): hubKey.line, replacedKeyPath(oldestKey): oldestKey.line},
				awaited(plan{Restore: ofBackup, MasterKeyID: otherKeyID, ChangesKey: true, HasCurrentData: true, IsCurrentLastWorking: true}))),
		},
		{
			name: "the replaced data with another key", restoresReplaced: true,
			initial: joined(untouchedFiles, hubFiles(dataFolder, "current"), replacedSet(test, replacedFolder, "older", oldestKey),
				tree{keyFolder: "", keyFile: hubKey.line, replacedKeyPath(oldestKey): oldestKey.line}),
			want: asWanted(joined(untouchedFiles, hubFiles(dataFolder, "older"), replacedSet(test, replacedFolder, "current", hubKey),
				tree{keyFolder: "", keyFile: oldestKey.line, replacedKeyPath(hubKey): hubKey.line},
				awaited(plan{Restore: ofReplaced, MasterKeyID: oldestKeyID, ChangesKey: true, IsReplacedData: true, HasCurrentData: true, IsCurrentLastWorking: true}))),
		},
		{
			name: "the replaced data with the hub's key", restoresReplaced: true,
			initial: joined(untouchedFiles, hubFiles(dataFolder, "current"), replacedSet(test, replacedFolder, "older", hubKey), tree{keyFolder: "", keyFile: hubKey.line}),
			want: asWanted(joined(untouchedFiles, hubFiles(dataFolder, "older"), replacedSet(test, replacedFolder, "current", hubKey), tree{keyFolder: "", keyFile: hubKey.line},
				awaited(plan{Restore: ofReplaced, MasterKeyID: hubKeyID, IsReplacedData: true, HasCurrentData: true, IsCurrentLastWorking: true}))),
		},
		{
			name: "the replaced data of a hub that has lost its own", restoresReplaced: true,
			initial: joined(untouchedFiles, replacedSet(test, replacedFolder, "older", hubKey), tree{keyFolder: "", keyFile: hubKey.line}),
			want: asWanted(joined(untouchedFiles, hubFiles(dataFolder, "older"), tree{keyFolder: "", keyFile: hubKey.line},
				awaited(plan{Restore: ofReplaced, MasterKeyID: hubKeyID, IsReplacedData: true, IsRestoredLastWorking: true}))),
		},
		{
			name:      "a backup on a new machine",
			initial:   tree{dataFolder: "", dataFolder + lockName: "", keyFolder: ""},
			backupKey: otherKey.vault,
			want: asWanted(joined(backupFiles(dataFolder, "backup"), tree{dataFolder + lockName: "", keyFolder: "", keyFile: otherKey.line},
				awaited(plan{Restore: ofBackup, MasterKeyID: otherKeyID, ChangesKey: true}))),
		},
		{
			name: "a backup for a hub with a damaged key in its data folder", isKeyWithData: true,
			initial:   joined(untouchedFiles, hubFiles(dataFolder, "current"), tree{dataFolder + "master.key": "damaged"}),
			backupKey: otherKey.vault,
			want: asWanted(joined(untouchedFiles, backupFiles(dataFolder, "backup"), hubFiles(replacedFolder, "current"), tree{
				replacedFolder + replacedNoteName: noteText(test, "", true), dataFolder + "master.key": otherKey.line, dataFolder + "master.key.unusable-<ID>": "damaged",
			}, awaited(plan{Restore: ofBackup, MasterKeyID: otherKeyID, ChangesKey: true, HasCurrentData: true, IsCurrentLastWorking: true}))),
		},
		{
			// The replaced data is the last that worked, and stays that.
			name: "a backup after a restore that no start has confirmed",
			initial: joined(untouchedFiles, hubFiles(dataFolder, "current"), replacedSet(test, replacedFolder, "working", oldestKey), awaited(plan{Restore: ofBackup, MasterKeyID: hubKeyID}),
				replacedSet(test, earlierFolder, "oldest", oldestKey), tree{keyFolder: "", keyFile: hubKey.line, replacedKeyPath(oldestKey): oldestKey.line}),
			backupKey: oldestKey.vault,
			want: asWanted(joined(untouchedFiles, backupFiles(dataFolder, "backup"), replacedSet(test, replacedFolder, "working", oldestKey), untriedSet(test, outdatedFolder, "current", hubKey),
				replacedSet(test, earlierFolder, "oldest", oldestKey), tree{keyFolder: "", keyFile: oldestKey.line, replacedKeyPath(hubKey): hubKey.line},
				awaited(plan{Restore: ofBackup, MasterKeyID: oldestKeyID, ChangesKey: true, HasCurrentData: true, DiscardsCurrentData: true}))),
		},
		{
			// It never worked either, but it's all that the hub had.
			name: "a backup after a restore that replaced nothing, and that no start has confirmed",
			initial: joined(untouchedFiles, hubFiles(dataFolder, "current"), awaited(plan{Restore: ofBackup, MasterKeyID: hubKeyID, ChangesKey: true}),
				tree{keyFolder: "", keyFile: hubKey.line}),
			backupKey: otherKey.vault,
			want: asWanted(joined(untouchedFiles, backupFiles(dataFolder, "backup"), untriedSet(test, replacedFolder, "current", hubKey),
				tree{keyFolder: "", keyFile: otherKey.line, replacedKeyPath(hubKey): hubKey.line},
				awaited(plan{Restore: ofBackup, MasterKeyID: otherKeyID, ChangesKey: true, HasCurrentData: true}))),
		},
		{
			name: "the replaced data after a restore that no start has confirmed", restoresReplaced: true,
			initial: joined(untouchedFiles, hubFiles(dataFolder, "current"), replacedSet(test, replacedFolder, "working", oldestKey), awaited(plan{Restore: ofBackup, MasterKeyID: hubKeyID}),
				replacedSet(test, earlierFolder, "oldest", otherKey),
				tree{keyFolder: "", keyFile: hubKey.line, replacedKeyPath(oldestKey): oldestKey.line, replacedKeyPath(otherKey): otherKey.line}),
			want: asWanted(joined(untouchedFiles, hubFiles(dataFolder, "working"), untriedSet(test, replacedFolder, "current", hubKey), replacedSet(test, earlierFolder, "oldest", otherKey),
				tree{keyFolder: "", keyFile: oldestKey.line, replacedKeyPath(hubKey): hubKey.line, replacedKeyPath(otherKey): otherKey.line},
				awaited(plan{Restore: ofReplaced, MasterKeyID: oldestKeyID, ChangesKey: true, IsReplacedData: true, IsRestoredLastWorking: true, HasCurrentData: true}))),
		},
		{
			// The hub's data had worked before it was replaced and restored, and takes that place again.
			name: "a backup after the replaced data was restored, and no start has confirmed that",
			initial: joined(untouchedFiles, hubFiles(dataFolder, "working"), untriedSet(test, replacedFolder, "untried", oldestKey),
				awaited(plan{Restore: ofReplaced, MasterKeyID: hubKeyID, IsReplacedData: true, IsRestoredLastWorking: true}),
				tree{keyFolder: "", keyFile: hubKey.line, replacedKeyPath(oldestKey): oldestKey.line}),
			backupKey: otherKey.vault,
			want: asWanted(joined(untouchedFiles, backupFiles(dataFolder, "backup"), replacedSet(test, replacedFolder, "working", hubKey), untriedSet(test, outdatedFolder, "untried", oldestKey),
				tree{keyFolder: "", keyFile: otherKey.line, replacedKeyPath(hubKey): hubKey.line, replacedKeyPath(oldestKey): oldestKey.line},
				awaited(plan{Restore: ofBackup, MasterKeyID: otherKeyID, ChangesKey: true, HasCurrentData: true, IsCurrentLastWorking: true}))),
		},
		{
			name:      "a backup with another key for a hub that has only a key",
			initial:   joined(untouchedFiles, tree{keyFolder: "", keyFile: hubKey.line}),
			backupKey: otherKey.vault,
			want: asWanted(joined(untouchedFiles, backupFiles(dataFolder, "backup"), tree{keyFolder: "", keyFile: otherKey.line, replacedKeyPath(hubKey): hubKey.line},
				awaited(plan{Restore: ofBackup, MasterKeyID: otherKeyID, ChangesKey: true}))),
		},
	}
	keys = []testKey{hubKey, otherKey, oldestKey}

	// m2/upgrade, AC 4: going back to a snapshot from before an update.
	const snapshotFolder = dataFolder + "snapshots/"
	ofSnapshot := Restore{Content: Content{BackupName: "before-update-20261201T091500Z-v0.1.0-beta.1", CreatedAt: time.Date(2026, time.December, 1, 9, 15, 0, 0, time.UTC), HubVersion: "v0.1.0-beta.1"}}
	snapshotRecord := database.VersionRecord{SchemaVersion: 5, StartedVersion: "v0.1.0-beta.1", StartedSchemaVersion: 5, MigratingVersion: "v0.9.9"} // of testDatabase
	updatedNote := func(folder string, wasLastWorking bool) tree {
		note := replacedNote{ReplacedAt: testTime, HubVersion: "v0.3.0", SchemaVersion: 99_002, MasterKeyID: hubKeyID, WasLastWorking: wasLastWorking}
		document, encodeError := json.Marshal(note)
		if encodeError != nil {
			test.Fatal(encodeError)
		}
		return tree{folder + replacedNoteName: string(document)}
	}
	snapshots := func(folder string) tree {
		return tree{
			folder:                                    "",
			folder + "elohim-20261101T000000Z-v3.db":  testDatabase(test, "the oldest", hubKeyID, 3, "v0.1.0", 3),
			folder + "elohim-20261115T000000Z-v3.db":  testDatabase(test, "the middle of an update", hubKeyID, 4, "v0.1.0", 3),
			folder + "elohim-20261116T000000Z-v3.db":  "a damaged snapshot",
			folder + "elohim-20261201T091500Z-v5.db":  testDatabase(test, "before the update", hubKeyID, 5, "v0.1.0-beta.1", 5),
			folder + "elohim-20261220T000000Z-v99.db": testDatabase(test, "a newer update", hubKeyID, 99_001, "v0.2.0", 99_001),
		}
	}
	updatedHub := func(folder string) tree {
		return joined(snapshots(folder+"snapshots/"), tree{
			folder: "", folder + "elohim.db": testDatabase(test, "after the updates", hubKeyID, 99_002, "v0.3.0", 99_002),
			folder + "audit.db": testDatabase(test, "the audit log", "", 1, "", 0), folder + "metrics.db": testDatabase(test, "the history", "", 1, "", 0),
		})
	}
	restoredFiles := tree{
		dataFolder: "", dataFolder + "elohim.db": testDatabase(test, "before the update", hubKeyID, 5, "v0.1.0-beta.1", 5),
		dataFolder + "audit.db": testDatabase(test, "the audit log", "", 1, "", 0), dataFolder + "metrics.db": testDatabase(test, "the history", "", 1, "", 0),
		snapshotFolder: "", snapshotFolder + "elohim-20261101T000000Z-v3.db": testDatabase(test, "the oldest", hubKeyID, 3, "v0.1.0", 3),
	}
	snapshotCases := []swapCase{{
		name: "a snapshot from before two updates", snapshotName: ofSnapshot.Content.BackupName,
		initial: joined(untouchedFiles, updatedHub(dataFolder), replacedSet(test, replacedFolder, "older", hubKey), tree{keyFolder: "", keyFile: hubKey.line}),
		want: asWanted(joined(untouchedFiles, restoredFiles, updatedHub(replacedFolder), updatedNote(replacedFolder, true), replacedSet(test, outdatedFolder, "older", hubKey),
			tree{keyFolder: "", keyFile: hubKey.line}, awaited(plan{Restore: ofSnapshot, RestoredRecord: snapshotRecord, MasterKeyID: hubKeyID, HasCurrentData: true, IsCurrentLastWorking: true}))),
	}, {
		// The main database and the history are damaged, and there is no older snapshot. The key is
		// one that an earlier restore has replaced.
		name: "a snapshot for a hub with damaged data and another key", snapshotName: ofSnapshot.Content.BackupName,
		initial: joined(untouchedFiles, tree{
			dataFolder + "elohim.db": "damaged", dataFolder + "elohim.db-wal": "damaged", dataFolder + "metrics.db": "damaged",
			dataFolder + "audit.db": testDatabase(test, "the audit log", "", 1, "", 0), snapshotFolder: "",
			snapshotFolder + "elohim-20261201T091500Z-v5.db": testDatabase(test, "before the update", oldestKeyID, 5, "v0.1.0-beta.1", 5),
			keyFolder: "", keyFile: hubKey.line, replacedKeyPath(oldestKey): oldestKey.line,
		}),
		want: asWanted(joined(untouchedFiles, tree{
			dataFolder + "elohim.db": testDatabase(test, "before the update", oldestKeyID, 5, "v0.1.0-beta.1", 5), dataFolder + "audit.db": testDatabase(test, "the audit log", "", 1, "", 0),
			replacedFolder: "", replacedFolder + "elohim.db": "damaged", replacedFolder + "elohim.db-wal": "damaged", replacedFolder + "metrics.db": "damaged",
			replacedFolder + "audit.db": testDatabase(test, "the audit log", "", 1, "", 0), replacedFolder + "snapshots/": "",
			replacedFolder + "snapshots/elohim-20261201T091500Z-v5.db": testDatabase(test, "before the update", oldestKeyID, 5, "v0.1.0-beta.1", 5),
			replacedFolder + replacedNoteName:                          noteText(test, hubKeyID, true),
			keyFolder:                                                  "", keyFile: oldestKey.line, replacedKeyPath(hubKey): hubKey.line,
		}, awaited(plan{Restore: ofSnapshot, RestoredRecord: snapshotRecord, MasterKeyID: oldestKeyID, ChangesKey: true, HasCurrentData: true, IsCurrentLastWorking: true}))),
	}, {
		name: "a snapshot after a restore that no start has confirmed", snapshotName: ofSnapshot.Content.BackupName,
		initial: joined(untouchedFiles, updatedHub(dataFolder), replacedSet(test, replacedFolder, "working", hubKey), awaited(plan{Restore: ofBackup, MasterKeyID: hubKeyID}),
			tree{keyFolder: "", keyFile: hubKey.line}),
		want: asWanted(joined(untouchedFiles, restoredFiles, updatedHub(outdatedFolder), updatedNote(outdatedFolder, false), replacedSet(test, replacedFolder, "working", hubKey),
			tree{keyFolder: "", keyFile: hubKey.line}, awaited(plan{Restore: ofSnapshot, RestoredRecord: snapshotRecord, MasterKeyID: hubKeyID, HasCurrentData: true, DiscardsCurrentData: true}))),
	}}
	return slices.Concat(cases, snapshotCases), keys
}

// newDisk returns the case's hub, with the backup in the data folder that is to be restored.
func (swapCase swapCase) newDisk(test *testing.T) *disk {
	test.Helper()
	caseDisk := newDisk(test, swapCase.initial)
	if !swapCase.restoresReplaced && swapCase.snapshotName == "" {
		caseDisk.addBackup(test, folderInData(restoredPrefix+testRestoredID), "backup")
	}
	return caseDisk
}

// restore does the case's restore.
func (swapCase swapCase) restore(test *testing.T, data *HubData) error {
	test.Helper()
	if swapCase.snapshotName != "" {
		_, restoreError := data.RestoreUpdateSnapshot(context.Background(), swapCase.snapshotName, nil, slog.New(slog.DiscardHandler))
		return restoreError
	}
	source := &Source{content: testBackup, restoredID: testRestoredID, keyVault: swapCase.backupKey}
	if swapCase.restoresReplaced {
		var sourceError error
		if source, sourceError = data.ReplacedSource(context.Background(), nil); sourceError != nil {
			test.Error(sourceError)
			return sourceError
		}
	}
	return data.Swap(context.Background(), source, testOrder)
}

// startAgain does what the hub's start does about an interrupted restore.
func startAgain(test *testing.T, data *HubData) {
	test.Helper()
	if _, finishError := data.FinishSwap(context.Background()); finishError != nil {
		test.Errorf("finishing the restore: %v", finishError)
	}
	if clearError := data.ClearAway(); clearError != nil {
		test.Errorf("clearing the rest of a restore away: %v", clearError)
	}
}

// AC-11: a restore puts the backup, or the replaced data, in the place of the hub's data with the
// master key that it needs, and the hub's data aside with its own.
func TestSwap(test *testing.T) {
	cases, keys := swapCases(test)
	for _, swapCase := range cases {
		test.Run(swapCase.name, func(test *testing.T) {
			caseDisk := swapCase.newDisk(test)
			_, isEnded := caseDisk.workOn(test, swapCase.isKeyWithData, noInterruption, func(data *HubData) {
				if swapError := swapCase.restore(test, data); swapError != nil {
					test.Error(swapError)
				}
			})
			if wrong := differences(readTree(test, caseDisk.root).readable(keys...), swapCase.want); !isEnded || wrong != "" {
				test.Errorf("after the restore:\n%s", wrong)
			}
		})
	}
}

// outcomes counts which data a hub has after the trials of a test.
type outcomes struct {
	swapCase swapCase
	keys     []testKey
	// checkedStates has what was checked already, since many trials leave the same.
	checkedStates map[string]struct{}
	old, restored int
}

// add has a start that isn't interrupted make what it does of left, and counts the result. It
// fails the test unless that is the case's old data or the restored one, down to the last file.
func (outcomes *outcomes) add(test *testing.T, left tree, occasion string) {
	test.Helper()
	state := fmt.Sprint(left)
	if _, isChecked := outcomes.checkedStates[state]; isChecked {
		return
	}
	outcomes.checkedStates[state] = struct{}{}
	swapCase, keys := outcomes.swapCase, outcomes.keys
	readable := swapCase.afterLastStart(test, left).readable(keys...)
	fromRestored, fromOld := differences(readable, swapCase.want), differences(readable, swapCase.initial.readable(keys...))
	switch {
	case fromRestored == "":
		outcomes.restored++
	case fromOld == "":
		outcomes.old++
	default:
		test.Errorf("%s: the hub has neither the old data nor the restored one.\nNot as the restored one:\n%sNot as the old one:\n%s", occasion, fromRestored, fromOld)
	}
}

// AC-11: wherever a restore is interrupted by the end of the process, and wherever the next start is
// that finishes it or clears it away, by the end of the process or by a power loss, the start after
// that has all of the old data or all of the restored one, with the key that opens it, and nothing
// else is left. The same goes for a power loss during the restore.
func TestSwapSurvivesAnyTwoInterruptions(test *testing.T) {
	cases, keys := swapCases(test)
	for _, swapCase := range cases {
		test.Run(swapCase.name, func(test *testing.T) {
			test.Parallel()
			counted := outcomes{swapCase: swapCase, keys: keys, checkedStates: map[string]struct{}{}}
			for killedIndex, isEnded := 0, false; !isEnded; killedIndex++ {
				firstDisk := swapCase.newDisk(test)
				_, isEnded = firstDisk.workOn(test, swapCase.isKeyWithData, killedAt(killedIndex), func(data *HubData) {
					if swapError := swapCase.restore(test, data); swapError != nil {
						test.Error(swapError)
					}
				})
				counted.addSecondInterruptions(test, firstDisk, fmt.Sprintf("killed at operation %d", killedIndex))
				counted.addPowerLosses(test, firstDisk, fmt.Sprintf("operation %d interrupted", killedIndex))
			}
			if counted.old < 10 || counted.restored < 10 {
				test.Errorf("the hub had the old data %d times and the restored one %d times, want each after many interruptions", counted.old, counted.restored)
			}
		})
	}
}

// addSecondInterruptions interrupts the start after an interruption, which has left firstDisk, at
// each of its operations, and adds what that leaves, also after a power loss.
func (outcomes *outcomes) addSecondInterruptions(test *testing.T, firstDisk *disk, occasion string) {
	test.Helper()
	for killedIndex, isEnded := 0, false; !isEnded; killedIndex++ {
		secondDisk := copyOf(test, firstDisk)
		_, isEnded = secondDisk.workOn(test, outcomes.swapCase.isKeyWithData, killedAt(killedIndex), func(data *HubData) { startAgain(test, data) })
		secondOccasion := fmt.Sprintf("%s, and the next start at operation %d", occasion, killedIndex)
		outcomes.add(test, readTree(test, secondDisk.root), secondOccasion)
		outcomes.addPowerLosses(test, secondDisk, secondOccasion)
		removeRoot(test, secondDisk.root)
	}
}

// addPowerLosses adds what a power loss can leave of what is on losingDisk.
func (outcomes *outcomes) addPowerLosses(test *testing.T, losingDisk *disk, occasion string) {
	test.Helper()
	for lossIndex, left := range losingDisk.afterPowerLoss() {
		outcomes.add(test, left, fmt.Sprintf("%s by a power loss of kind %d", occasion, lossIndex))
	}
}

// afterLastStart returns what a start that isn't interrupted makes of left.
func (swapCase swapCase) afterLastStart(test *testing.T, left tree) tree {
	test.Helper()
	root := left.write(test)
	data := openTestData(test, root, swapCase.isKeyWithData)
	startAgain(test, data)
	closeTestData(test, data)
	started := readTree(test, root)
	removeRoot(test, root)
	return started
}

// AC-11: a restore of which any file operation fails, once or from then on, says whether it
// counts. If it doesn't, the hub has its old data at once, unless even clearing away fails. If it
// does, the next start finishes it.
func TestSwapWithAFailingDisk(test *testing.T) {
	cases, keys := swapCases(test)
	for _, swapCase := range cases {
		test.Run(swapCase.name, func(test *testing.T) {
			test.Parallel()
			counted := outcomes{swapCase: swapCase, keys: keys, checkedStates: map[string]struct{}{}}
			for _, failsForGood := range []bool{false, true} {
				for failingIndex, hasFailed := 0, true; hasFailed; failingIndex++ {
					caseDisk := swapCase.newDisk(test)
					var swapError error
					caseDisk.workOn(test, swapCase.isKeyWithData, failingFrom(failingIndex, failsForGood, syscall.ENOSPC), func(data *HubData) { swapError = swapCase.restore(test, data) })
					hasFailed = swapError != nil
					occasion, left := fmt.Sprintf("operation %d fails (for good: %t)", failingIndex, failsForGood), readTree(test, caseDisk.root)
					if hasFailed && !errors.Is(swapError, syscall.ENOSPC) {
						test.Errorf("%s: the error is %v", occasion, swapError)
					}
					_, isUnfinished := left[dataFolder+unfinishedName]
					isDone := differences(left.readable(keys...), swapCase.want) == ""
					if saysItCounts := !hasFailed || errors.Is(swapError, ErrUnfinished); saysItCounts != (isUnfinished || isDone) {
						test.Errorf("%s: the restore is unfinished: %t, done: %t, but the error is %v", occasion, isUnfinished, isDone, swapError)
					}
					if hasFailed && !failsForGood && !errors.Is(swapError, ErrUnfinished) {
						if wrong := differences(left.readable(keys...), swapCase.initial.readable(keys...)); wrong != "" {
							test.Errorf("%s: the restore doesn't count, but the hub isn't as before:\n%s", occasion, wrong)
						}
					}
					counted.add(test, left, occasion)
				}
			}
			if counted.old < 5 || counted.restored < 5 {
				test.Errorf("the hub had the old data %d times and the restored one %d times, want each after many failures", counted.old, counted.restored)
			}
		})
	}
}
