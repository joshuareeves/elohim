package backup

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"elohim/internal/hub/database"
	"elohim/internal/hub/vault"
	"elohim/internal/hub/vault/vaulttest"
)

// checkRefused reads the backup called name in folder, which has to be refused with
// wantError and with wantText in the message, and to leave nothing.
func (forgery *forgery) checkRefused(test *testing.T, folder, name string, wantError error, wantText string) {
	test.Helper()
	destination := test.TempDir()
	manifest, readError := newTestUse(folder).read(context.Background(), name, destination, forgery.keyVault)
	if !errors.Is(readError, wantError) || !strings.Contains(fmt.Sprint(readError), wantText) {
		test.Errorf("the error is %v, want one of %q with %q", readError, wantError, wantText)
	}
	for _, otherError := range []error{ErrDamaged, ErrOtherKey, ErrNewer} {
		if !errors.Is(wantError, otherError) && errors.Is(readError, otherError) {
			test.Errorf("the error %v is also %q", readError, otherError)
		}
	}
	if manifest.HubVersion != "" || len(manifest.Databases) != 0 {
		test.Errorf("a refused backup gives the manifest %+v", manifest)
	}
	if names := fileNames(test, destination); len(names) != 0 {
		test.Errorf("a refused backup leaves %v", names)
	}
}

// AC-5: each of these backups is refused for what is wrong in it, although its seal is
// genuine but where the case says otherwise. So the refusal doesn't depend on the seal,
// before which everything in the file may be anybody's.
func TestReadRefusesWhatIsNoBackup(test *testing.T) {
	keyVault, otherVault := vaulttest.Open(test, nil), vaulttest.Open(test, nil)
	newestMain, versionError := database.NewestVersion(database.MainMigrations())
	if versionError != nil {
		test.Fatal(versionError)
	}
	replace := func(from, to string) func([]byte) []byte {
		return func(content []byte) []byte { return bytes.Replace(content, []byte(from), []byte(to), 1) }
	}
	for _, testCase := range []struct {
		name      string
		change    func(forged *forgery)
		wantError error
		wantText  string
	}{
		{"cut off in the manifest", func(forged *forgery) {
			forged.changeWhole = func(content []byte) []byte { return content[:blockSize+100] }
		}, ErrDamaged, "ends too early"},
		{"cut off in a database", func(forged *forgery) {
			forged.changeWhole = func(content []byte) []byte { return content[:len(content)/2] }
		}, ErrDamaged, "its manifest says"},
		{"without the last byte", func(forged *forgery) {
			forged.changeWhole = func(content []byte) []byte { return content[:len(content)-1] }
		}, ErrDamaged, "its manifest says"},
		{"empty", func(forged *forgery) {
			forged.changeWhole = func([]byte) []byte { return nil }
		}, ErrDamaged, "ends too early"},
		{"nothing but zeros", func(forged *forgery) {
			forged.changeWhole = func(content []byte) []byte { return make([]byte, len(content)) }
		}, ErrDamaged, "doesn't have manifest.json"},
		{"a byte more", func(forged *forgery) {
			forged.changeWhole = func(content []byte) []byte { return append(content, 0) }
		}, ErrDamaged, "its manifest says"},
		{"another tar at the end", func(forged *forgery) {
			forged.changeWhole = func(content []byte) []byte { return append(content, content...) }
		}, ErrDamaged, "its manifest says"},
		{"something in the empty blocks", func(forged *forgery) {
			forged.changeWhole = func(content []byte) []byte { return append(content[:len(content)-1], 1) }
		}, ErrDamaged, "follows its seal"},
		{"something beside the seal", func(forged *forgery) {
			forged.changeWhole = func(content []byte) []byte {
				content[len(content)-archiveEndSize-1] = 1
				return content
			}
		}, ErrDamaged, "follows its seal"},

		{"a database changed after the sealing", func(forged *forgery) {
			forged.changeWhole = replace("elohelohelohelo", "elohelohelohelO")
		}, ErrDamaged, "seal doesn't fit"},
		{"the seal of another key", func(forged *forgery) {
			forged.keyVault = otherVault
		}, ErrDamaged, "seal doesn't fit"},

		{"a database twice", func(forged *forgery) {
			forged.databases[1] = forged.databases[0]
		}, ErrDamaged, "doesn't have audit.db"},
		{"a database missing", func(forged *forgery) {
			forged.databases = forged.databases[:2]
		}, ErrDamaged, "its manifest says"},
		{"one more database than in the manifest", func(forged *forgery) {
			forged.manifest.Databases = forged.manifest.Databases[:2]
		}, ErrDamaged, "its manifest says"},
		{"the databases in another order", func(forged *forgery) {
			forged.databases[0], forged.databases[1] = forged.databases[1], forged.databases[0]
		}, ErrDamaged, "doesn't have elohim.db"},
		{"a path for a name", func(forged *forgery) {
			forged.databases[0].header.Name = "../elohim.db"
		}, ErrDamaged, "doesn't have elohim.db"},
		{"an absolute path for a name", func(forged *forgery) {
			forged.databases[0].header.Name = "/elohim.db"
		}, ErrDamaged, "doesn't have elohim.db"},
		{"a symbolic link", func(forged *forgery) {
			forged.databases[0].header.Typeflag, forged.databases[0].header.Size = tar.TypeSymlink, 0
			forged.databases[0].header.Linkname = "/etc/passwd"
		}, ErrDamaged, "doesn't have elohim.db"},
		{"a hard link", func(forged *forgery) {
			forged.databases[1].header.Typeflag, forged.databases[1].header.Size = tar.TypeLink, 0
			forged.databases[1].header.Linkname = mainDatabaseName
		}, ErrDamaged, "doesn't have audit.db"},
		{"a folder", func(forged *forgery) {
			forged.databases[0].header.Typeflag, forged.databases[0].header.Size = tar.TypeDir, 0
		}, ErrDamaged, "doesn't have elohim.db"},
		{"a sparse file", func(forged *forgery) {
			forged.changeSealed = func(content []byte) []byte {
				before, _, _ := bytes.Cut(content, []byte(mainDatabaseName+"\x00"))
				header := content[len(before):][:blockSize]
				header[156] = tar.TypeGNUSparse
				setChecksum(header)
				return content
			}
		}, ErrDamaged, "doesn't have elohim.db"},
		{"a longer database than in the manifest", func(forged *forgery) {
			forged.databases[0].header.Size++
		}, ErrDamaged, "the size of elohim.db"},
		{"a shorter database than in the manifest", func(forged *forgery) {
			forged.databases[2].header.Size--
		}, ErrDamaged, "the size of metrics.db"},
		{"a header with a wrong checksum", func(forged *forgery) {
			forged.changeSealed = replace("audit.db\x00", "audit.dc\x00")
		}, ErrDamaged, "doesn't have audit.db"},
		{"a longer seal", func(forged *forgery) {
			forged.changeSealed = func(content []byte) []byte {
				header := newForgedEntry(sealName, make([]byte, 33))
				return append(content[:len(content)-blockSize], entryBytes(test, header)[:blockSize]...)
			}
		}, ErrDamaged, "the size of seal"},

		{"no manifest", func(forged *forgery) {
			forged.changeSealed = func(content []byte) []byte { return content[2*blockSize:] }
		}, ErrDamaged, "doesn't have manifest.json"},
		{"a manifest after another header", func(forged *forgery) {
			forged.changeSealed = func(content []byte) []byte {
				longName := forgedEntry{header: tar.Header{Name: strings.Repeat("a", 200), Format: tar.FormatGNU}}
				return append(entryBytes(test, longName), content...)
			}
		}, ErrDamaged, "doesn't have manifest.json"},
		{"a manifest that is too large", func(forged *forgery) {
			forged.manifestText = strings.Repeat(" ", maximumManifestSize+1)
		}, ErrDamaged, "manifest is too large"},
		{"a manifest that isn't JSON", func(forged *forgery) {
			forged.manifestText = "secret text"
		}, ErrDamaged, "manifest can't be read"},
		{"a manifest with nothing", func(forged *forgery) {
			forged.manifestText = "null"
		}, ErrDamaged, "no valid format"},
		{"a manifest with another type", func(forged *forgery) {
			forged.manifestText = `{"formatVersion":1,"hubVersion":"v0.1.0","createdAt":"2026-12-27T15:04:05Z","databases":{}}`
		}, ErrDamaged, "manifest can't be read"},
		{"a version that isn't one", func(forged *forgery) {
			forged.manifest.HubVersion = "<b>v0.1.0</b>"
		}, ErrDamaged, "no valid format or version"},
		{"an ID that isn't one", func(forged *forgery) {
			forged.manifest.MasterKeyID = "0123456789abcde\n"
		}, ErrDamaged, "no valid ID"},
		{"a database twice in the manifest", func(forged *forgery) {
			forged.manifest.Databases[1] = forged.manifest.Databases[0]
			forged.databases[1] = forged.databases[0]
		}, ErrDamaged, "the databases of a hub"},
		{"a path in the manifest", func(forged *forgery) {
			forged.manifest.Databases[0].Name, forged.databases[0].header.Name = "../elohim.db", "../elohim.db"
		}, ErrDamaged, "the databases of a hub"},
		{"a fourth database", func(forged *forgery) {
			forged.manifest.Databases = append(forged.manifest.Databases, Database{Name: "more.db", Size: 4, SchemaVersion: 1})
			forged.databases = append(forged.databases, newForgedEntry("more.db", []byte("more")))
		}, ErrDamaged, "the databases of a hub"},
		{"no audit log", func(forged *forgery) {
			forged.manifest.Databases, forged.databases = forged.manifest.Databases[:1], forged.databases[:1]
		}, ErrDamaged, "the databases of a hub"},
		{"a negative size", func(forged *forgery) {
			forged.manifest.Databases[0].Size = -1
		}, ErrDamaged, "the databases of a hub"},
		// Together they are 2^64 too large, which is nothing in a sum of 64 bits.
		{"sizes that overflow", func(forged *forgery) {
			forged.manifest.Databases[0].Size += 1<<62 + 1<<61
			forged.manifest.Databases[1].Size += 1<<62 + 1<<61
			forged.manifest.Databases[2].Size += 1 << 62
		}, ErrDamaged, "the databases of a hub"},
		{"another time than in the name", func(forged *forgery) {
			forged.manifest.CreatedAt = testTime.AddDate(0, 0, 1)
		}, ErrDamaged, "its name isn't the one"},
		{"another version than in the name", func(forged *forgery) {
			forged.manifest.HubVersion = "v0.2.0"
		}, ErrDamaged, "its name isn't the one"},

		{"another master key", func(forged *forgery) {
			forged.manifest.MasterKeyID, forged.keyVault = otherVault.MasterKeyID(), otherVault
		}, ErrOtherKey, otherVault.MasterKeyID()},
		{"a newer format", func(forged *forgery) {
			forged.name = strings.Replace(testName, "v0.1.0", "v9.0.0", 1)
			forged.manifestText = `{"formatVersion":2,"hubVersion":"v9.0.0","createdAt":"2026-12-27T15:04:05Z","databases":{"other":"type"}}`
		}, ErrNewer, "v9.0.0"},
		{"a newer main database", func(forged *forgery) {
			forged.manifest.Databases[0].SchemaVersion = newestMain + 1
		}, ErrNewer, "v0.1.0"},
		{"a newer history", func(forged *forgery) {
			forged.manifest.Databases[2].SchemaVersion = 1000
		}, ErrNewer, "v0.1.0"},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			forged := newForgery(keyVault)
			testCase.change(forged)
			folder := forged.write(test)
			forged.keyVault = keyVault // the hub's own
			forged.checkRefused(test, folder, forged.name, testCase.wantError, testCase.wantText)
		})
	}
}

// setChecksum gives the header of a tar the checksum that it needs after a change.
func setChecksum(header []byte) {
	copy(header[148:156], "        ")
	sum := 0
	for _, value := range header {
		sum += int(value)
	}
	copy(header[148:156], fmt.Sprintf("%06o\x00 ", sum))
}

// AC-5: a genuine backup is read, with the databases that are in it. They aren't opened:
// these ones aren't databases. A newer audit log is accepted, since it only ever gets
// additions.
func TestReadWritesTheDatabases(test *testing.T) {
	forged := newForgery(vaulttest.Open(test, nil))
	forged.manifest.Databases[1].SchemaVersion = 1000
	folder, destination := forged.write(test), test.TempDir()
	manifest, readError := newTestUse(folder).read(context.Background(), testName, destination, forged.keyVault)
	if readError != nil {
		test.Fatal(readError)
	}
	if !slices.Equal(manifest.Databases, forged.manifest.Databases) {
		test.Errorf("the manifest has %+v, want %+v", manifest.Databases, forged.manifest.Databases)
	}
	forged.checkDatabases(test, destination)
}

// AC-5: the backup in testdata is one of format 1, made without any of the hub's code from
// what the spec and backupSealLabel say. Every later version has to read it as well, so
// never replace the file: if this test fails, backups that people have can't be restored.
func TestReadTakesOldBackups(test *testing.T) {
	keyFile := filepath.Join(test.TempDir(), "master.key")
	writeTestFile(test, keyFile, []byte(fmt.Sprintf("elohim-master-key-v1:%s\n", base64.StdEncoding.EncodeToString(make([]byte, 32)))))
	keyVault, openError := vault.OpenExisting(context.Background(), nil, keyFile)
	if openError != nil {
		test.Fatal(openError)
	}
	destination := test.TempDir()
	if _, readError := newTestUse("testdata").read(context.Background(), testName, destination, keyVault); readError != nil {
		test.Fatal(readError)
	}
	for _, wantFile := range []struct{ name, content string }{
		{mainDatabaseName, "the main database"}, {auditDatabaseName, "the audit log"}, {metricsDatabaseName, "the metric history"},
	} {
		if content := string(readTestFile(test, filepath.Join(destination, wantFile.name))); content != wantFile.content {
			test.Errorf("%s has %q, want %q", wantFile.name, content, wantFile.content)
		}
	}
}

// checkDatabases fails the test unless destination has exactly the databases of the forgery.
func (forgery *forgery) checkDatabases(test *testing.T, destination string) {
	test.Helper()
	if names := fileNames(test, destination); len(names) != len(forgery.databases) {
		test.Errorf("%v were written, want %d databases", names, len(forgery.databases))
	}
	for _, entry := range forgery.databases {
		if !bytes.Equal(readTestFile(test, filepath.Join(destination, entry.header.Name)), entry.content) {
			test.Errorf("%s isn't as it is in the backup", entry.header.Name)
		}
	}
}

// AC-5: whatever byte of a backup is changed, and wherever it's cut off, it's refused and
// leaves nothing. Most bytes of a database are left out: they are all alike.
func TestReadRefusesEveryChange(test *testing.T) {
	forged := newForgery(vaulttest.Open(test, nil))
	forged.shrink()
	genuineContent, folder, destination := forged.content(test), test.TempDir(), test.TempDir()
	path := filepath.Join(folder, testName)
	check := func(change string, content []byte) {
		writeTestFile(test, path, content)
		_, readError := newTestUse(folder).read(context.Background(), testName, destination, forged.keyVault)
		if !errors.Is(readError, ErrDamaged) && !errors.Is(readError, ErrOtherKey) && !errors.Is(readError, ErrNewer) {
			test.Errorf("%s: the error is %v, want a refusal", change, readError)
		}
		if names := fileNames(test, destination); len(names) != 0 {
			test.Fatalf("%s: a refused backup leaves %v", change, names)
		}
	}
	for position := range genuineContent {
		changedContent := bytes.Clone(genuineContent)
		changedContent[position] ^= 1
		check(fmt.Sprintf("byte %d changed", position), changedContent)
		check(fmt.Sprintf("cut off at byte %d", position), genuineContent[:position])
	}
	writeTestFile(test, path, genuineContent)
	if _, readError := newTestUse(folder).read(context.Background(), testName, destination, forged.keyVault); readError != nil {
		test.Errorf("the genuine backup is refused, so the test shows nothing: %v", readError)
	}
}

// AC-5: a file that changes while it's read gives what was sealed, or nothing.
func TestReadOfAFileThatChangesMeanwhile(test *testing.T) {
	forged := newForgery(vaulttest.Open(test, nil))
	genuineContent := forged.content(test)
	wasRefused := false
	for changeStep := int64(1); ; changeStep++ {
		folder, destination := forged.write(test), test.TempDir()
		hasChanged := false
		changingContext := &steppingContext{Context: context.Background(), atStep: func(step int64) {
			if step == changeStep {
				hasChanged = true
				// The same file, with other databases of the same sizes.
				writeTestFile(test, filepath.Join(folder, testName), bytes.ReplaceAll(genuineContent, []byte("elohelohelohelo"), []byte("ELOHELOHELOHELO")))
			}
		}}
		_, readError := newTestUse(folder).read(changingContext, testName, destination, forged.keyVault)
		switch {
		case readError == nil:
			forged.checkDatabases(test, destination)
		case errors.Is(readError, ErrDamaged):
			wasRefused = true
			if names := fileNames(test, destination); len(names) != 0 {
				test.Errorf("changed at step %d: a refused backup leaves %v", changeStep, names)
			}
		default:
			test.Errorf("changed at step %d: %v", changeStep, readError)
		}
		if !hasChanged {
			break
		}
	}
	if !wasRefused {
		test.Error("the change came too late each time, so the test shows nothing")
	}
}

// AC-5: reading that is cancelled, at whatever point, leaves nothing.
func TestCancelledReadLeavesNothing(test *testing.T) {
	forged := newForgery(vaulttest.Open(test, nil))
	folder := forged.write(test)
	for step := int64(1); ; step++ {
		destination := test.TempDir()
		_, readError := newTestUse(folder).read(cancelledAt(test, step), testName, destination, forged.keyVault)
		if readError == nil {
			if step <= int64(len(forged.databases)) {
				test.Errorf("the reading could be cancelled at %d points only", step-1)
			}
			return
		}
		if names := fileNames(test, destination); !errors.Is(readError, context.Canceled) || len(names) != 0 {
			test.Fatalf("cancelled at step %d: the error is %v, and %v is left", step, readError, names)
		}
	}
}

// AC-5: the reasons that lie outside a backup, a file that belongs to another user or a
// destination that isn't a folder, are told without a path.
func TestReadNamesNoPathWhenItFails(test *testing.T) {
	forged := newForgery(vaulttest.Open(test, nil))
	folder, destination := forged.write(test), test.TempDir()
	for _, wrongDestination := range []string{filepath.Join(destination, "missing"), filepath.Join(folder, testName)} {
		_, destinationError := newTestUse(folder).read(context.Background(), testName, wrongDestination, forged.keyVault)
		if destinationError == nil {
			test.Errorf("a backup was read into %s, which isn't a folder", wrongDestination)
		}
		checkNoPath(test, destinationError)
	}

	if os.Geteuid() == 0 {
		test.Skip("root can read every file")
	}
	if modeError := os.Chmod(filepath.Join(folder, testName), 0); modeError != nil {
		test.Fatal(modeError)
	}
	_, permissionError := newTestUse(folder).read(context.Background(), testName, destination, forged.keyVault)
	if !errors.Is(permissionError, fs.ErrPermission) {
		test.Errorf("the error is %v, want a missing permission", permissionError)
	}
	checkNoPath(test, permissionError)
}

// The errors of an open file, which only a broken disk gives otherwise, and that of a
// rename don't name a path either, and still wrap the system's.
func TestErrorsOfFilesNameNoPath(test *testing.T) {
	folder := test.TempDir()
	openedFile, createError := os.Create(filepath.Clean(filepath.Join(folder, testName)))
	if createError != nil {
		test.Fatal(createError)
	}
	if closeError := openedFile.Close(); closeError != nil {
		test.Fatal(closeError)
	}
	closedFile := pathlessFile{file: openedFile, use: newTestUse(folder)}
	_, readError := closedFile.Read(make([]byte, 1))
	_, writeError := closedFile.Write([]byte("content"))
	_, inspectError := closedFile.Inspect()
	closeError := closedFile.Close()
	for _, failure := range []struct {
		operation string
		fileError error
	}{
		{"read", readError}, {"write", writeError}, {"inspect", inspectError}, {"sync", closedFile.Sync()}, {"close", closeError},
	} {
		if !errors.Is(failure.fileError, fs.ErrClosed) {
			test.Errorf("%s: the error is %v, want one of a closed file", failure.operation, failure.fileError)
		}
		checkNoPath(test, failure.fileError)
	}
	if text := fmt.Sprint(closeError); text != "closing: file already closed" {
		test.Errorf("the error of closing is %q, want one that says so", text)
	}
	renameError := giveName(context.Background(), newTestUse(folder), filepath.Join(folder, "missing"), filepath.Join(folder, "other"))
	if !errors.Is(renameError, fs.ErrNotExist) {
		test.Errorf("the error of the rename is %v, want one of a missing file", renameError)
	}
	checkNoPath(test, renameError)
}

// A file that can't be opened or created is nil beside its error, so that nobody uses it.
func TestFileThatCannotBeOpenedIsNil(test *testing.T) {
	use := newTestUse(test.TempDir())
	if file, openError := use.openFile(filepath.Join(use.folder, "missing")); file != nil || !errors.Is(openError, fs.ErrNotExist) {
		test.Errorf("opening a missing file gives %v and %v", file, openError)
	}
	if file, createError := use.createFile(use.folder); file != nil || !errors.Is(createError, fs.ErrExist) {
		test.Errorf("creating a file that is there gives %v and %v", file, createError)
	}
}

// AC-5: Read replaces nothing, and when it fails it deletes only what it wrote itself.
func TestReadReplacesNothing(test *testing.T) {
	forged := newForgery(vaulttest.Open(test, nil))
	folder, destination := forged.write(test), test.TempDir()
	existingPath := filepath.Join(destination, auditDatabaseName)
	writeTestFile(test, existingPath, []byte("the hub's own"))
	if _, readError := newTestUse(folder).read(context.Background(), testName, destination, forged.keyVault); !errors.Is(readError, fs.ErrExist) {
		test.Errorf("the error is %v, want one of a file that exists", readError)
	}
	if names := fileNames(test, destination); !slices.Equal(names, []string{auditDatabaseName}) || string(readTestFile(test, existingPath)) != "the hub's own" {
		test.Errorf("the folder has %v, want only its own audit.db, unchanged", names)
	}
}

// AC-5: a name leads to nothing outside the folder, and one that isn't there is never
// repeated, also if a backup could have it: people paste secrets into the wrong place.
func TestReadTakesOnlyNamesOfBackups(test *testing.T) {
	forged := newForgery(vaulttest.Open(test, nil))
	folder := forged.write(test)
	subfolder := filepath.Join(folder, "below")
	if createError := os.Mkdir(subfolder, 0o700); createError != nil {
		test.Fatal(createError)
	}
	for _, name := range []string{
		"", ".", "../" + testName, filepath.Join(folder, testName), "./" + testName, testName + "\x00", testName + "\n", testName + partialSuffix,
		"elohim-master-key-v1:pasted", strings.Replace(testName, "v0.1.0", "v0/../..", 1),
		testName, // it's in the folder above
	} {
		_, readError := newTestUse(subfolder).read(context.Background(), name, test.TempDir(), forged.keyVault)
		if !errors.Is(readError, fs.ErrNotExist) || name != "" && name != "." && strings.Contains(fmt.Sprint(readError), name) {
			test.Errorf("%q: the error is %v, want one that says there is no such backup, without the name", name, readError)
		}
		checkNoPath(test, readError)
	}
}
