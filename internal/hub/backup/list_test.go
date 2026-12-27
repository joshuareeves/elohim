package backup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"elohim/internal/hub/vault/vaulttest"
)

// addForgery writes a backup of the hub's version at a time into folder, and returns its
// name.
func addForgery(test *testing.T, folder string, forged *forgery, createdAt time.Time) string {
	test.Helper()
	forged.manifest.CreatedAt = createdAt
	name := forged.manifest.fileName()
	writeTestFile(test, filepath.Join(folder, name), forged.content(test))
	return name
}

// AC-3: the list has the backups of a folder with the newest first, also those that
// another hub made, and nothing else.
func TestListHasTheBackups(test *testing.T) {
	keyVault, folder := vaulttest.Open(test, nil), test.TempDir()
	oldName := addForgery(test, folder, newForgery(keyVault), testTime.AddDate(-1, 0, 0))
	otherKey := newForgery(vaulttest.Open(test, nil))
	otherName := addForgery(test, folder, otherKey, testTime)
	newer := newForgery(keyVault)
	newer.manifest.HubVersion = "v9.0.0"
	newer.manifestText = `{"formatVersion":2,"hubVersion":"v9.0.0","createdAt":"2026-12-28T00:00:00Z","databases":"another type"}`
	newerName := addForgery(test, folder, newer, time.Date(2026, time.December, 28, 0, 0, 0, 0, time.UTC))

	// None of these is one.
	genuineContent := newForgery(keyVault).content(test)
	for _, otherFile := range []struct {
		name    string
		content []byte
	}{
		{strings.Replace(testName, "2026", "2027", 1), genuineContent}, // renamed
		{"copy of " + testName, genuineContent},
		{testName + partialSuffix, genuineContent},
		{"elohim-backup-20260101T000000Z-v0.1.0.tar", nil},
		{"elohim-backup-20260102T000000Z-v0.1.0.tar", bytes.Repeat([]byte("text"), 1000)},
		{"holidays.jpg", []byte("a picture")},
	} {
		writeTestFile(test, filepath.Join(folder, otherFile.name), otherFile.content)
	}
	if createError := os.Mkdir(filepath.Join(folder, "elohim-backup-20260103T000000Z-v0.1.0.tar"), 0o700); createError != nil {
		test.Fatal(createError)
	}

	listing, listError := newTestUse(folder).list(context.Background())
	if listError != nil {
		test.Fatal(listError)
	}
	names := make([]string, 0, len(listing.Backups))
	for _, file := range listing.Backups {
		names = append(names, file.Name)
	}
	if want := []string{newerName, otherName, oldName}; !slices.Equal(names, want) {
		test.Fatalf("the list has %v, want %v", names, want)
	}
	if len(listing.Unreadable) != 0 || listing.HasMore {
		test.Errorf("the list has %d unreadable files, and more files: %t, want neither", len(listing.Unreadable), listing.HasMore)
	}
	// Its databases aren't nil, which JSON would show as null.
	if manifest := listing.Backups[0].Manifest; manifest.FormatVersion != 2 || manifest.HubVersion != "v9.0.0" || manifest.Databases == nil {
		test.Errorf("the backup of the newer format has the manifest %+v", manifest)
	}
	if manifest := listing.Backups[1].Manifest; manifest.MasterKeyID != otherKey.keyVault.MasterKeyID() || !slices.Equal(manifest.Databases, otherKey.manifest.Databases) {
		test.Errorf("the manifest is %+v, want %+v", manifest, otherKey.manifest)
	}
}

// AC-3: the list reads only the beginning of each file, and its size: a backup is complete
// in it although nothing but zeros follows the manifest, for which Read refuses it.
// TestListOfAHugeFile shows that the rest isn't read either.
func TestListReadsOnlyTheManifest(test *testing.T) {
	forged := newForgery(vaulttest.Open(test, nil))
	forged.changeWhole = func(content []byte) []byte {
		return append(content[:2*blockSize:2*blockSize], make([]byte, len(content)-2*blockSize)...)
	}
	folder := forged.write(test)
	listing, listError := newTestUse(folder).list(context.Background())
	if listError != nil || len(listing.Backups) != 1 || listing.Backups[0].IsIncomplete {
		test.Errorf("the list has %+v (%v), want one complete backup", listing.Backups, listError)
	}
	forged.checkRefused(test, folder, testName, ErrDamaged, "doesn't have elohim.db")
}

// Spec decision "Backups that can't be restored here": a backup is incomplete in the list if
// the size of its file isn't what its manifest leads to. Without a whole manifest it isn't
// listed, and the size of a newer format can't be told.
func TestListSaysWhatIsIncomplete(test *testing.T) {
	keyVault := vaulttest.Open(test, nil)
	for _, testCase := range []struct {
		name            string
		changeWhole     func(content []byte) []byte
		formatVersion   int
		wantCount       int
		wantsIncomplete bool
	}{
		{"whole", nil, 1, 1, false},
		{"cut off after the manifest", func(content []byte) []byte { return content[:2*blockSize] }, 1, 1, true},
		{"without the last byte", func(content []byte) []byte { return content[:len(content)-1] }, 1, 1, true},
		{"a byte more", func(content []byte) []byte { return append(content, 0) }, 1, 1, true},
		{"cut off in the manifest", func(content []byte) []byte { return content[:blockSize+100] }, 1, 0, false},
		{"a newer format", func(content []byte) []byte { return content[:2*blockSize] }, 2, 1, false},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			forged := newForgery(keyVault)
			forged.changeWhole, forged.manifest.FormatVersion = testCase.changeWhole, testCase.formatVersion
			listing, listError := newTestUse(forged.write(test)).list(context.Background())
			if listError != nil || len(listing.Backups) != testCase.wantCount || len(listing.Unreadable) != 0 {
				test.Fatalf("the list is %+v (%v), want %d backups and nothing unreadable", listing, listError, testCase.wantCount)
			}
			for _, file := range listing.Backups {
				if file.IsIncomplete != testCase.wantsIncomplete {
					test.Errorf("the backup is incomplete: %t, want %t", file.IsIncomplete, testCase.wantsIncomplete)
				}
			}
		})
	}
}

// Spec decision "Backups that can't be restored here": a file that the hub can't read, such
// as one that belongs to another user because root copied it to a new machine, is named with
// the reason, and doesn't keep the others from being listed.
func TestListNamesWhatItCannotRead(test *testing.T) {
	if os.Geteuid() == 0 {
		test.Skip("root can read every file")
	}
	folder, forged := test.TempDir(), newForgery(vaulttest.Open(test, nil))
	closedName := addForgery(test, folder, forged, testTime)
	addForgery(test, folder, forged, testTime.Add(time.Hour))
	if modeError := os.Chmod(filepath.Join(folder, closedName), 0); modeError != nil {
		test.Fatal(modeError)
	}
	listing, listError := newTestUse(folder).list(context.Background())
	if listError != nil {
		test.Fatal(listError)
	}
	if len(listing.Backups) != 1 || len(listing.Unreadable) != 1 {
		test.Fatalf("the list has %d backups and %d unreadable files, want one of each", len(listing.Backups), len(listing.Unreadable))
	}
	if unreadable := listing.Unreadable[0]; unreadable.Name != closedName || !errors.Is(unreadable.ReadError, fs.ErrPermission) {
		test.Errorf("%s can't be read because of %v, want %s and a missing permission", unreadable.Name, unreadable.ReadError, closedName)
	}
	if text := fmt.Sprint(listing.Unreadable[0].ReadError); text != "opening the backup: permission denied" {
		test.Errorf("the reason is %q, want one that says that opening failed, without a path", text)
	}
}

// The list looks into a limited number of files, those with the latest times, and says
// that there are more.
func TestListIsLimited(test *testing.T) {
	forged, folder := newForgery(vaulttest.Open(test, nil)), test.TempDir()
	forged.shrink()
	fileCount := 0
	for _, testCase := range []struct {
		addUpTo  int
		wantMore bool
	}{{maximumListedFiles, false}, {maximumListedFiles + 1, true}} {
		for ; fileCount < testCase.addUpTo; fileCount++ {
			addForgery(test, folder, forged, testTime.Add(time.Duration(fileCount)*time.Second))
		}
		listing, listError := newTestUse(folder).list(context.Background())
		if listError != nil {
			test.Fatal(listError)
		}
		if len(listing.Backups) != maximumListedFiles || listing.HasMore != testCase.wantMore {
			test.Fatalf("of %d backups the list has %d, and more: %t, want %d and %t",
				fileCount, len(listing.Backups), listing.HasMore, maximumListedFiles, testCase.wantMore)
		}
		oldest := listing.Backups[len(listing.Backups)-1].Manifest.CreatedAt
		if want := testTime.Add(time.Duration(fileCount-maximumListedFiles) * time.Second); !oldest.Equal(want) {
			test.Errorf("the oldest backup in the list is of %s, want %s", oldest, want)
		}
	}
}

// A folder that is missing, and a context that has ended, are errors, not an empty list.
// The one for the folder doesn't repeat its path.
func TestListFails(test *testing.T) {
	folder := newForgery(vaulttest.Open(test, nil)).write(test)
	_, missingError := newTestUse(filepath.Join(folder, "missing")).list(context.Background())
	if !errors.Is(missingError, fs.ErrNotExist) {
		test.Errorf("the list of a missing folder: %v, want an error that says so", missingError)
	}
	checkNoPath(test, missingError)
	for step := int64(1); ; step++ {
		_, listError := newTestUse(folder).list(cancelledAt(test, step))
		if listError == nil {
			if step < 3 {
				test.Errorf("the list could be cancelled at %d points only", step-1)
			}
			return
		}
		if !errors.Is(listError, context.Canceled) {
			test.Fatalf("cancelled at step %d: the error is %v, want context.Canceled", step, listError)
		}
	}
}
