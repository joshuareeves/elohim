package restore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"elohim/internal/hub/vault"
)

// confirmableHub returns a hub whose last restore replaced data with one key, and which still
// has the data that the restore before that replaced, with another key.
func confirmableHub(test *testing.T, hubKey, currentKey, oldKey testKey) tree {
	test.Helper()
	return joined(untouchedFiles, hubFiles(dataFolder, "restored"), tree{dataFolder + awaitedName: fmt.Sprintf(`{"id":%q}`, testRestoredID), keyFolder: "", keyFolder + "master.key": currentKey.line},
		replacedSet(test, folderInData(ReplacedDataName), "replaced", hubKey), tree{replacedKeyPath(hubKey): hubKey.line},
		replacedSet(test, folderInData(outdatedPrefix+testRestoredID), "outdated", oldKey), tree{replacedKeyPath(oldKey): oldKey.line})
}

// AC-11: once the hub works with the restored data, the data that an earlier restore replaced is
// deleted with its key, and what the last one replaced stays. Deleting that takes the rest away.
// Either can be interrupted anywhere, and what is left of a set of data never lacks its key.
func TestDeletingSurvivesAnInterruption(test *testing.T) {
	hubKey, currentKey, oldKey := newTestKey(test, "KEY-OF-HUB"), newTestKey(test, "KEY-OF-BACKUP"), newTestKey(test, "KEY-FROM-BEFORE")
	initial := confirmableHub(test, hubKey, currentKey, oldKey)
	restored := joined(untouchedFiles, hubFiles(dataFolder, "restored"), tree{keyFolder: "", keyFolder + "master.key": currentKey.line})
	withReplaced := joined(restored, replacedSet(test, folderInData(ReplacedDataName), "replaced", hubKey), tree{replacedKeyPath(hubKey): hubKey.line})
	confirm := func(test *testing.T, data *HubData) {
		test.Helper()
		if confirmError := data.Confirm(); confirmError != nil {
			test.Error(confirmError)
		}
	}
	for _, testCase := range []struct {
		name string
		work func(test *testing.T, data *HubData)
		// want is what the next start leaves if work came to its end, or was interrupted.
		want tree
		// untouched is what the next start can leave as well: work hadn't begun.
		untouched tree
	}{
		{
			name: "confirming", work: confirm,
			want: withReplaced,
		},
		{
			name: "deleting the replaced data",
			work: func(test *testing.T, data *HubData) {
				test.Helper()
				if deleteError := data.DeleteReplacedData(); deleteError != nil {
					test.Error(deleteError)
				}
			},
			want:      restored,
			untouched: withReplaced,
		},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			for killedIndex, isEnded := 0, false; !isEnded; killedIndex++ {
				killedDisk := newDisk(test, initial)
				_, isEnded = killedDisk.workOn(test, false, killedAt(killedIndex), func(data *HubData) { testCase.work(test, data) })
				for lossIndex, left := range append(killedDisk.afterPowerLoss(), readTree(test, killedDisk.root)) {
					occasion := fmt.Sprintf("killed at operation %d, power loss of kind %d", killedIndex, lossIndex)
					checkKeys(test, left, occasion)
					started := newDisk(test, left)
					started.workOn(test, false, noInterruption, func(data *HubData) {
						startAgain(test, data)
						confirm(test, data)
					})
					readable := readTree(test, started.root)
					wrong := differences(readable, testCase.want)
					if wrong != "" && (testCase.untouched == nil || differences(readable, testCase.untouched) != "") {
						test.Errorf("%s: the next start leaves:\n%s", occasion, wrong)
					}
				}
			}
		})
	}
}

// checkKeys fails the test if there is a main database of a set of data whose note names a key
// that isn't there.
func checkKeys(test *testing.T, left tree, occasion string) {
	test.Helper()
	for path, content := range left {
		folder, isNote := strings.CutSuffix(path, replacedNoteName)
		if _, hasDatabase := left[folder+mainDatabaseName]; !isNote || !hasDatabase {
			continue
		}
		_, keyID, _ := strings.Cut(content, `"masterKeyId":"`)
		keyID, _, _ = strings.Cut(keyID, `"`)
		if _, hasKey := left[fmt.Sprintf("%smaster.key%s%s", keyFolder, replacedKeySuffix, keyID)]; !hasKey {
			test.Errorf("%s: %s has its data, but its key %s is gone", occasion, folder, keyID)
		}
	}
}

// AC-11: a key that the last replaced data needs stays when older data with the same key goes.
func TestConfirmKeepsAKeyThatIsStillNeeded(test *testing.T) {
	hubKey, currentKey := newTestKey(test, "KEY-OF-HUB"), newTestKey(test, "KEY-OF-BACKUP")
	root := confirmableHub(test, hubKey, currentKey, hubKey).write(test)
	data := openTestData(test, root, false)
	defer closeTestData(test, data)

	if confirmError := data.Confirm(); confirmError != nil {
		test.Fatal(confirmError)
	}

	left := readTree(test, root)
	checkKeys(test, left, "after confirming")
	if _, isThere := left[folderInData(outdatedPrefix+testRestoredID)]; isThere {
		test.Error("the outdated data is still there")
	}
}

// AC-11: the size and the time of the replaced data, for the page and the command, also while the
// hub runs, and nothing if there is none. It's the last data that worked until a start of the hub has
// worked with the restored data, unless it had never worked itself.
func TestFindReplacedData(test *testing.T) {
	hubKey := newTestKey(test, "KEY-OF-HUB")
	root := confirmableHub(test, hubKey, hubKey, hubKey).write(test)
	data := openTestData(test, root, false)
	defer closeTestData(test, data)
	dataDirectory := filepath.Join(root, dataFolder)
	var wantSize int64
	for path, content := range readTree(test, filepath.Join(dataDirectory, ReplacedDataName)) {
		if !strings.HasSuffix(path, "/") {
			wantSize += int64(len(content))
		}
	}

	found, findError := FindReplacedData(dataDirectory)

	if want := (ReplacedData{ReplacedAt: testTime, HubVersion: "v0.2.0", Size: wantSize, IsLastWorking: true, MasterKeyID: hubKey.vault.MasterKeyID()}); findError != nil || found != want {
		test.Errorf("found %+v, error %v, want %+v", found, findError, want)
	}
	untriedRoot := joined(confirmableHub(test, hubKey, hubKey, hubKey), untriedSet(test, folderInData(ReplacedDataName), "replaced", hubKey)).write(test)
	if untried, untriedError := FindReplacedData(filepath.Join(untriedRoot, dataFolder)); untriedError != nil || untried.IsLastWorking {
		test.Errorf("of data that never worked, found %+v, error %v, want that it isn't the last that worked", untried, untriedError)
	}
	if confirmError := data.Confirm(); confirmError != nil {
		test.Fatal(confirmError)
	}
	if found, findError = FindReplacedData(dataDirectory); findError != nil || found.IsLastWorking {
		test.Errorf("once the restored data has worked, found %+v, error %v, want that it isn't the last that worked any more", found, findError)
	}
	if deleteError := data.DeleteReplacedData(); deleteError != nil {
		test.Fatal(deleteError)
	}
	if _, findError = FindReplacedData(dataDirectory); !errors.Is(findError, ErrNoReplacedData) {
		test.Errorf("after deleting it, the error is %v", findError)
	}
	if deleteError := data.DeleteReplacedData(); !errors.Is(deleteError, ErrNoReplacedData) {
		test.Errorf("deleting it again gives %v", deleteError)
	}
	if _, sourceError := data.ReplacedSource(context.Background(), nil); !errors.Is(sourceError, ErrNoReplacedData) {
		test.Errorf("restoring it gives %v", sourceError)
	}
}

// AC-11: the replaced data comes with the key that it needs, from wherever that is. If it's
// nowhere, the error says which one it is.
func TestReplacedSourceFindsTheKey(test *testing.T) {
	hubKey, otherKey := newTestKey(test, "KEY-OF-HUB"), newTestKey(test, "KEY-OF-BACKUP")
	otherKeyID := otherKey.vault.MasterKeyID()
	replacedFolder, replacedKeyFile := folderInData(ReplacedDataName), replacedKeyPath(otherKey)
	for _, testCase := range []struct {
		name  string
		files tree
		// notedKeyID is the ID in the note beside the replaced data.
		notedKeyID string
		typedKey   testKey
		wantKeyID  string
	}{
		{"beside the hub's", tree{keyFolder + "master.key": hubKey.line, replacedKeyFile: otherKey.line}, otherKeyID, testKey{}, otherKeyID},
		{"the hub's own", tree{keyFolder + "master.key": otherKey.line}, otherKeyID, testKey{}, otherKeyID},
		{"typed", tree{keyFolder + "master.key": hubKey.line}, otherKeyID, otherKey, otherKeyID},
		{"another one typed", tree{keyFolder + "master.key": hubKey.line, replacedKeyFile: otherKey.line}, otherKeyID, hubKey, otherKeyID},
		{"unknown, so the hub's", tree{keyFolder + "master.key": hubKey.line}, "", testKey{}, hubKey.vault.MasterKeyID()},
		{"unknown, so the typed one", tree{keyFolder + "master.key": hubKey.line}, "", otherKey, otherKeyID},
		{"nowhere", tree{keyFolder + "master.key": hubKey.line}, otherKeyID, testKey{}, ""},
		{"nowhere, with another one typed", tree{keyFolder + "master.key": hubKey.line}, otherKeyID, hubKey, ""},
		{"unknown, and the hub has none", tree{keyFolder: ""}, "", testKey{}, ""},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			root := joined(hubFiles(replacedFolder, "replaced"), tree{replacedFolder + replacedNoteName: noteText(test, testCase.notedKeyID, true)}, testCase.files).write(test)
			data := openTestData(test, root, false)
			defer closeTestData(test, data)

			source, sourceError := data.ReplacedSource(context.Background(), testCase.typedKey.vault)

			if testCase.wantKeyID == "" {
				if !errors.Is(sourceError, ErrKeyNeeded) || !strings.Contains(sourceError.Error(), testCase.notedKeyID) {
					test.Errorf("the error is %v, want ErrKeyNeeded with the key's ID", sourceError)
				}
				if neededError, isKeyNeeded := errors.AsType[*KeyNeededError](sourceError); !isKeyNeeded || neededError.MasterKeyID != testCase.notedKeyID {
					test.Errorf("the error is %#v, want a KeyNeededError with the ID %q", sourceError, testCase.notedKeyID)
				}
				return
			}
			if sourceError != nil {
				test.Fatal(sourceError)
			}
			if source.keyVault.MasterKeyID() != testCase.wantKeyID {
				test.Errorf("the source has the key %s, want %s", source.keyVault.MasterKeyID(), testCase.wantKeyID)
			}
			if entry := source.AuditEntry(Order{}); entry.TargetName != ReplacedDataName || entry.Details["createdAt"] != testTime.Format(time.RFC3339) {
				test.Errorf("the entry for the old log is %+v", entry)
			}
		})
	}
}

// Decision "Replaced data that the button can't restore": if the file with its master key can't be used, the
// error has the name of the file, but not its path, since every role gets it.
func TestReplacedDataWithAnUnusableKeyFile(test *testing.T) {
	hubKey, currentKey := newTestKey(test, "KEY-OF-HUB"), newTestKey(test, "KEY-OF-BACKUP")
	for _, testCase := range []struct {
		name, content string
		mode          os.FileMode
		want          error
	}{
		{"damaged", "damaged", 0o600, vault.ErrMasterKeyFormat},
		{"of a newer version", strings.Replace(hubKey.line, "-v1:", "-v9:", 1), 0o600, vault.ErrMasterKeyVersion},
		{"open to others", hubKey.line, 0o644, vault.ErrMasterKeyPermissions},
		{"not readable", hubKey.line, 0, fs.ErrPermission},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			if testCase.mode == 0 && os.Geteuid() == 0 {
				test.Skip("root can read every file")
			}
			root := joined(confirmableHub(test, hubKey, currentKey, hubKey), tree{replacedKeyPath(hubKey): testCase.content}).write(test)
			keyPath := filepath.Join(root, replacedKeyPath(hubKey))
			if modeError := os.Chmod(keyPath, testCase.mode); modeError != nil {
				test.Fatal(modeError)
			}
			data := openTestData(test, root, false)
			defer closeTestData(test, data)

			restorableError := data.CheckReplacedRestorable(context.Background())

			if !errors.Is(restorableError, testCase.want) || !strings.Contains(restorableError.Error(), filepath.Base(keyPath)) || strings.Contains(restorableError.Error(), root) {
				test.Errorf("the error is %v, want %v with the name of the file and without its path", restorableError, testCase.want)
			}
		})
	}
}

// AC-11: replaced data without a main database, as a hub that had lost its own leaves it, can't be
// restored: the hub would start empty.
func TestReplacedSourceRefusesDataWithoutAMainDatabase(test *testing.T) {
	hubKey := newTestKey(test, "KEY-OF-HUB")
	files := confirmableHub(test, hubKey, hubKey, hubKey)
	delete(files, folderInData(ReplacedDataName)+mainDatabaseName)
	data := openTestData(test, files.write(test), false)
	defer closeTestData(test, data)

	source, sourceError := data.ReplacedSource(context.Background(), nil)

	if source != nil || sourceError == nil || !strings.Contains(sourceError.Error(), mainDatabaseName) {
		test.Errorf("got the source %v and the error %v", source, sourceError)
	}
}

// AC-11: a hub can't tell how far a restore got if the note of it is empty or damaged. It changes
// nothing then, and says so at each start. The same goes for a note beside replaced data, by which
// that is restored and deleted. Nothing that a note says gets into a path before it was checked, and
// nothing of a damaged one into a message.
func TestADamagedNoteChangesNothing(test *testing.T) {
	hubKey := newTestKey(test, "KEY-OF-HUB")
	hubKeyID := hubKey.vault.MasterKeyID()
	planText := func(id, keyID, backupName, hubVersion string) string {
		return fmt.Sprintf(`{"id":%q,"masterKeyId":%q,"content":{"backupName":%q,"hubVersion":%q}}`, id, keyID, backupName, hubVersion)
	}
	for _, testCase := range []struct{ note, wantReason string }{
		{"", "at byte 0"},
		{"{", "at byte 1"},
		{`{"id":!SECRET!}`, "at byte 7"},
		{"null", "no valid ID"},
		{"[]", "wrong form"},
		{`{"restoredAt":"SECRET"}`, "wrong form"},
		{planText("../../SECRET", hubKeyID, testBackup.BackupName, "v0.1.0"), "no valid ID"},
		{planText(testRestoredID, "", testBackup.BackupName, "v0.1.0"), "no valid ID of a master key"},
		{planText(testRestoredID, "x/../../data/SECRET", testBackup.BackupName, "v0.1.0"), "no valid ID of a master key"},
		{planText(testRestoredID, hubKeyID, "SECRET\n", "v0.1.0"), "no valid name of a backup"},
		{planText(testRestoredID, hubKeyID, testBackup.BackupName, "SECRET\n"), "no valid version"},
	} {
		test.Run(testCase.note, func(test *testing.T) {
			root := joined(confirmableHub(test, hubKey, hubKey, hubKey), backupFiles(folderInData(restoredPrefix+testRestoredID), "backup"), tree{dataFolder + unfinishedName: testCase.note}).write(test)
			before := readTree(test, root)
			data := openTestData(test, root, false)
			defer closeTestData(test, data)

			_, finishError := data.FinishSwap(context.Background())
			clearError := data.ClearAway()
			deleteError := data.DeleteReplacedData()
			swapError := data.Swap(context.Background(), &Source{restoredID: testRestoredID, keyVault: hubKey.vault}, Order{})

			checkDamageError(test, finishError, unfinishedName+" in the data folder is damaged", testCase.wantReason)
			if clearError != nil || deleteError == nil || swapError == nil {
				test.Errorf("clearing away gives %v, deleting %v, and another restore %v", clearError, deleteError, swapError)
			}
			if wrong := differences(readTree(test, root), before); wrong != "" {
				test.Errorf("something has changed:\n%s", wrong)
			}
		})
	}

	const noNote = "none"
	for _, testCase := range []struct{ note, wantReason string }{
		{noNote, "it's missing"},
		{"", "at byte 0"},
		{"null", "no valid version"},
		{`{"replacedAt":"SECRET"}`, "wrong form"},
		{`{"hubVersion":"v0.1.0","masterKeyId":"x/../../data/replaced-data/SECRET"}`, "no valid ID of a master key"},
		{fmt.Sprintf(`{"hubVersion":"v0.1.0","masterKeyId":"%s "}`, hubKeyID), "no valid ID of a master key"},
		{`{"hubVersion":"SECRET\n","masterKeyId":""}`, "no valid version"},
	} {
		test.Run("beside data: "+testCase.note, func(test *testing.T) {
			replacedFolder := folderInData(ReplacedDataName)
			// SECRET is what the ID in one of the notes would lead to.
			files := joined(confirmableHub(test, hubKey, hubKey, hubKey), tree{
				replacedFolder + replacedNoteName: testCase.note, replacedFolder + "SECRET": hubKey.line,
				folderInData(outdatedPrefix+testRestoredID) + replacedNoteName: testCase.note,
			})
			if testCase.note == noNote {
				delete(files, replacedFolder+replacedNoteName)
				delete(files, folderInData(outdatedPrefix+testRestoredID)+replacedNoteName)
			}
			root := files.write(test)
			before := readTree(test, root)
			data := openTestData(test, root, false)
			defer closeTestData(test, data)
			outdatedName := outdatedPrefix + testRestoredID

			_, findError := FindReplacedData(filepath.Join(root, dataFolder))
			source, sourceError := data.ReplacedSource(context.Background(), nil)
			deleteError := data.DeleteReplacedData()
			confirmError := data.Confirm()

			for _, damaged := range []struct {
				damageError error
				folderName  string
			}{
				{findError, ReplacedDataName}, {sourceError, ReplacedDataName}, {deleteError, outdatedName}, {confirmError, outdatedName},
			} {
				wantDamage := fmt.Sprintf("in the folder %s can be neither restored nor deleted by the hub; "+
					"delete this folder in the data folder by hand: its file %s is damaged", damaged.folderName, replacedNoteName)
				checkDamageError(test, damaged.damageError, wantDamage, testCase.wantReason)
			}
			if source != nil {
				test.Errorf("the replaced data can be restored with the key %s", source.keyVault.MasterKeyID())
			}
			delete(before, dataFolder+awaitedName) // the hub's own data has worked all the same
			if wrong := differences(readTree(test, root), before); wrong != "" {
				test.Errorf("something has changed:\n%s", wrong)
			}
		})
	}
}

// checkDamageError fails the test unless damageError says what is damaged and why, wraps what the
// decoder has said, and repeats nothing of the file.
func checkDamageError(test *testing.T, damageError error, wantDamage, wantReason string) {
	test.Helper()
	if !errors.Is(damageError, errDamaged) || !strings.Contains(damageError.Error(), wantDamage) || !strings.Contains(damageError.Error(), wantReason) {
		test.Errorf("the error is %v, want %q and %q", damageError, wantDamage, wantReason)
		return
	}
	if strings.Contains(damageError.Error(), "SECRET") {
		test.Errorf("the error repeats the file: %v", damageError)
	}
	if _, isSyntaxError := errors.AsType[*json.SyntaxError](damageError); isSyntaxError != strings.Contains(wantReason, "at byte") {
		test.Errorf("the error %v wraps one of the decoder about the syntax: %t", damageError, isSyntaxError)
	}
}

// AC-11: nothing in the data folder is deleted whose name no restore has made, and none of such a
// name gets into the path of a key.
func TestNamesOfOthersAreLeftAlone(test *testing.T) {
	hubKey := newTestKey(test, "KEY-OF-HUB")
	files := joined(confirmableHub(test, hubKey, hubKey, hubKey), tree{keyFolder + "master.key.new-mine": hubKey.line})
	for _, name := range []string{restoredPrefix + "mine", asidePrefix + "mine", deletedPrefix + "mine", outdatedPrefix + "mine"} {
		files[folderInData(name)], files[folderInData(name)+"elohim.db"] = "", "mine"
	}
	files[folderInData(asidePrefix+"mine")+"snapshots/"] = ""
	root := files.write(test)
	data := openTestData(test, root, false)
	defer closeTestData(test, data)

	if clearError := data.ClearAway(); clearError != nil {
		test.Error(clearError)
	}
	if deleteError := data.DeleteReplacedData(); deleteError != nil {
		test.Error(deleteError)
	}

	left := readTree(test, root)
	for path, content := range files {
		if leftContent, isThere := left[path]; strings.Contains(path, "mine") && (!isThere || leftContent != content) {
			test.Errorf("%s has %q (there: %t), want %q", path, leftContent, isThere, content)
		}
	}
}

// Spec m2/backup, "Restored data that never worked doesn't push out the replaced data": restoring the
// replaced data twice, without a start in between, brings back what there was, with both keys. Going
// back and forth loses neither set, also once a start has worked.
func TestRestoringTheReplacedDataTwice(test *testing.T) {
	hubKey, otherKey := newTestKey(test, "KEY-OF-HUB"), newTestKey(test, "KEY-FROM-BEFORE")
	initial := joined(untouchedFiles, hubFiles(dataFolder, "current"), untriedSet(test, folderInData(ReplacedDataName), "older", otherKey),
		tree{keyFolder: "", keyFolder + "master.key": hubKey.line, replacedKeyPath(otherKey): otherKey.line})
	root := initial.write(test)
	data := openTestData(test, root, false)
	defer closeTestData(test, data)

	for range 2 {
		source, sourceError := data.ReplacedSource(context.Background(), nil)
		if sourceError != nil {
			test.Fatal(sourceError)
		}
		if swapError := data.Swap(context.Background(), source, Order{}); swapError != nil {
			test.Fatal(swapError)
		}
	}
	if confirmError := data.Confirm(); confirmError != nil {
		test.Fatal(confirmError)
	}

	if wrong := differences(readTree(test, root), initial); wrong != "" {
		test.Errorf("after two restores and a start:\n%s", wrong)
	}
}

// Spec m2/backup, "Restored data that never worked doesn't push out the replaced data": whatever is
// restored in a row, with or without a start in between, the last data that worked is never
// discarded. This goes through every row of four restores and starts.
func TestTheLastDataThatWorkedIsNeverDiscarded(test *testing.T) {
	hubKey := newTestKey(test, "KEY-OF-HUB")
	// Each row is a number with four digits to the base 3, one for each step.
	const rowLength, stepKinds, rowCount = 4, 3, 3 * 3 * 3 * 3
	for _, hasReplacedData := range []bool{false, true} {
		for rowNumber := range rowCount {
			initial := joined(untouchedFiles, hubFiles(dataFolder, "current"), tree{keyFolder: "", keyFolder + "master.key": hubKey.line})
			if hasReplacedData {
				initial = joined(initial, replacedSet(test, folderInData(ReplacedDataName), "older", hubKey))
			}
			root := initial.write(test)
			data := openTestData(test, root, false)
			lastWorking, remainingSteps := "current", rowNumber
			stepsDone := make([]string, 0, rowLength)
			for stepIndex := range rowLength {
				step := []string{"start", "backup", "replaced data"}[remainingSteps%stepKinds]
				remainingSteps /= stepKinds
				stepsDone = append(stepsDone, step)
				if step == "start" {
					if confirmError := data.Confirm(); confirmError != nil {
						test.Fatal(confirmError)
					}
					lastWorking = readTree(test, root)[dataFolder+mainDatabaseName]
					continue
				}
				source := &Source{content: testBackup, restoredID: newID(), keyVault: hubKey.vault}
				if step == "backup" {
					backupFiles(folderInData(restoredPrefix+source.restoredID), fmt.Sprintf("backup %d", stepIndex)).writeInto(test, root)
				} else {
					var sourceError error
					if source, sourceError = data.ReplacedSource(context.Background(), nil); errors.Is(sourceError, ErrNoReplacedData) {
						continue
					}
					if sourceError != nil {
						test.Fatal(sourceError)
					}
				}
				if swapError := data.Swap(context.Background(), source, Order{}); swapError != nil {
					test.Fatal(swapError)
				}
				left := readTree(test, root)
				inPlace, replaced := left[dataFolder+mainDatabaseName], left[folderInData(ReplacedDataName)+mainDatabaseName]
				if inPlace != lastWorking && replaced != lastWorking {
					test.Errorf("replaced data at first: %t, then %s: the hub has %q and the replaced data is %q, but the last that worked is %q",
						hasReplacedData, strings.Join(stepsDone, ", "), inPlace, replaced, lastWorking)
				}
			}
			closeTestData(test, data)
			removeRoot(test, root)
		}
	}
}

// AC-11: without the note of the last restore, a swap can't tell whether the hub's data has worked. If
// that is damaged, it's refused before anything of the hub changes.
func TestSwapRefusesADamagedNoteOfTheLastRestore(test *testing.T) {
	hubKey := newTestKey(test, "KEY-OF-HUB")
	files := confirmableHub(test, hubKey, hubKey, hubKey)
	files[dataFolder+awaitedName] = `{"id":"SECRET"}`
	root := joined(files, backupFiles(folderInData(restoredPrefix+testEarlierID), "backup")).write(test)
	data := openTestData(test, root, false)
	defer closeTestData(test, data)

	swapError := data.Swap(context.Background(), &Source{content: testBackup, restoredID: testEarlierID, keyVault: hubKey.vault}, Order{})

	checkDamageError(test, swapError, awaitedName+" in the data folder is damaged", "no valid ID")
	if wrong := differences(readTree(test, root), files); wrong != "" {
		test.Errorf("something has changed:\n%s", wrong)
	}
}

// Spec m2/backup, the same: a hub that has started, but couldn't delete the outdated data then, has
// worked with its data. The next restore doesn't discard that, and the next start deletes the rest.
func TestConfirmCountsAlsoIfDeletingFails(test *testing.T) {
	hubKey := newTestKey(test, "KEY-OF-HUB")
	root := joined(confirmableHub(test, hubKey, hubKey, hubKey), backupFiles(folderInData(restoredPrefix+testEarlierID), "backup")).write(test)
	data := openTestData(test, root, false)
	defer closeTestData(test, data)
	carryOut := data.files.carryOut
	data.files.carryOut = func(operation fileOperation, change func() error) error {
		if operation.kind == removeAllOperation {
			return syscall.EIO
		}
		return change()
	}
	if confirmError := data.Confirm(); !errors.Is(confirmError, syscall.EIO) {
		test.Fatalf("confirming gives %v, want %v", confirmError, syscall.EIO)
	}
	data.files.carryOut = carryOut

	if swapError := data.Swap(context.Background(), &Source{content: testBackup, restoredID: testEarlierID, keyVault: hubKey.vault}, Order{}); swapError != nil {
		test.Fatal(swapError)
	}

	left := readTree(test, root)
	if owner := left[folderInData(ReplacedDataName)+mainDatabaseName]; owner != "restored" {
		test.Errorf("the replaced data is %q, want what the hub had worked with", owner)
	}
	if confirmError := data.Confirm(); confirmError != nil {
		test.Fatal(confirmError)
	}
	for path := range readTree(test, root) {
		if strings.HasPrefix(path, dataFolder+outdatedPrefix) {
			test.Errorf("%s is still there", path)
		}
	}
}

// AC-11: a replaced key without data is kept, also once a start has worked with the restored data.
func TestConfirmKeepsAReplacedKeyWithoutData(test *testing.T) {
	hubKey, otherKey := newTestKey(test, "KEY-OF-HUB"), newTestKey(test, "KEY-OF-BACKUP")
	root := joined(untouchedFiles, backupFiles(folderInData(restoredPrefix+testRestoredID), "backup"), tree{keyFolder: "", keyFolder + "master.key": hubKey.line}).write(test)
	data := openTestData(test, root, false)
	defer closeTestData(test, data)

	if swapError := data.Swap(context.Background(), &Source{content: testBackup, restoredID: testRestoredID, keyVault: otherKey.vault}, Order{}); swapError != nil {
		test.Fatal(swapError)
	}
	if confirmError := data.Confirm(); confirmError != nil {
		test.Fatal(confirmError)
	}

	want := joined(untouchedFiles, backupFiles(dataFolder, "backup"), tree{keyFolder: "", keyFolder + "master.key": otherKey.line, replacedKeyPath(hubKey): hubKey.line})
	if wrong := differences(readTree(test, root), want); wrong != "" {
		test.Errorf("after the restore and a start:\n%s", wrong)
	}
}

// AC-11: a hub whose folders can't be written to keeps its old data, and the error says what
// failed without a path.
func TestSwapInAFolderThatCannotBeWrittenTo(test *testing.T) {
	if os.Geteuid() == 0 {
		test.Skip("root can write to any folder")
	}
	hubKey, otherKey := newTestKey(test, "KEY-OF-HUB"), newTestKey(test, "KEY-OF-BACKUP")
	for _, lockedFolder := range []string{dataFolder, keyFolder} {
		test.Run(lockedFolder, func(test *testing.T) {
			initial := joined(untouchedFiles, hubFiles(dataFolder, "current"), tree{keyFolder: "", keyFolder + "master.key": hubKey.line})
			root := joined(initial, backupFiles(folderInData(restoredPrefix+testRestoredID), "backup")).write(test)
			data := openTestData(test, root, false)
			defer closeTestData(test, data)
			setMode := func(mode os.FileMode) {
				if modeError := os.Chmod(filepath.Join(root, lockedFolder), mode); modeError != nil {
					test.Fatal(modeError)
				}
			}
			setMode(0o500)
			swapError := data.Swap(context.Background(), &Source{restoredID: testRestoredID, keyVault: otherKey.vault}, Order{})
			setMode(0o700)

			if !errors.Is(swapError, os.ErrPermission) || errors.Is(swapError, ErrUnfinished) || strings.Contains(swapError.Error(), root) {
				test.Errorf("the error is %v", swapError)
			}
			startAgain(test, data)
			if wrong := differences(readTree(test, root), initial); wrong != "" {
				test.Errorf("after the next start:\n%s", wrong)
			}
		})
	}
}
