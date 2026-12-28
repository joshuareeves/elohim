package restore

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"elohim/internal/hub/vault"
	"elohim/internal/hub/vault/vaulttest"
)

// Tests for spec m2/backup, ACs 10 and 11; AC numbers refer to it. Here the databases are files
// with a word in them. internal/hub has the tests with those of a real hub.

// testTime is when a restore takes place in these tests.
var testTime = time.Date(2026, time.December, 27, 15, 4, 5, 0, time.UTC)

// The folder of the hub's data in a tree, and that of its master key.
const (
	dataFolder = "data/"
	keyFolder  = "key/"
)

// folderInData returns the path of the folder called name in the data folder, as a tree has it.
func folderInData(name string) string {
	return fmt.Sprintf("%s%s/", dataFolder, name)
}

// replacedKeyPath returns the path in a tree of the file with key once it was replaced.
func replacedKeyPath(key testKey) string {
	return fmt.Sprintf("%smaster.key%s%s", keyFolder, replacedKeySuffix, key.vault.MasterKeyID())
}

// tree is everything in a folder: the content of each file by its path, and "" for each folder,
// whose path ends in a slash. A folder's own path is always there with what is in it.
type tree map[string]string

// rebuiltName is the end of the path of a file that readTree leaves out: SQLite makes it anew whenever
// it reads a main database with a WAL, which Swap has it do.
const rebuiltName = "/elohim.db-shm"

// readTree returns the tree of what is in root, but for what rebuiltName is about.
func readTree(test *testing.T, root string) tree {
	test.Helper()
	read := tree{}
	files := os.DirFS(root)
	walkError := fs.WalkDir(files, ".", func(path string, entry fs.DirEntry, entryError error) error {
		if entryError != nil || path == "." {
			return entryError
		}
		if entry.IsDir() {
			read[path+"/"] = ""
			return nil
		}
		if strings.HasSuffix(path, rebuiltName) {
			return nil
		}
		content, readError := fs.ReadFile(files, path)
		read[path] = string(content)
		return readError
	})
	if walkError != nil {
		test.Fatal(walkError)
	}
	return read
}

// write creates everything in the tree in a new folder, which it returns.
func (tree tree) write(test *testing.T) (root string) {
	test.Helper()
	root = test.TempDir()
	tree.writeInto(test, root)
	return root
}

// writeInto creates everything in the tree in the folder root.
func (tree tree) writeInto(test *testing.T, root string) {
	test.Helper()
	for path, content := range tree {
		fullPath := filepath.Join(root, path)
		folder := fullPath
		if !strings.HasSuffix(path, "/") {
			folder = filepath.Dir(fullPath)
		}
		if createError := os.MkdirAll(folder, 0o700); createError != nil {
			test.Fatal(createError)
		}
		if folder == fullPath {
			continue
		}
		if writeError := os.WriteFile(fullPath, []byte(content), 0o600); writeError != nil {
			test.Fatal(writeError)
		}
	}
}

// removeRoot deletes a folder that write returned. A test with many of them can't leave that to
// its end: they would fill the disk.
func removeRoot(test *testing.T, root string) {
	test.Helper()
	if removeError := os.RemoveAll(root); removeError != nil {
		test.Fatal(removeError)
	}
}

// joined returns a tree with everything in trees.
func joined(trees ...tree) tree {
	all := tree{}
	for _, part := range trees {
		for path, content := range part {
			all[path] = content
		}
	}
	return all
}

// hubFiles returns the files in folder of a hub that was killed while it ran, each with owner in
// it: SQLite's files are still beside the databases, and there is a snapshot.
func hubFiles(folder, owner string) tree {
	files := joined(backupFiles(folder, owner), tree{folder + "snapshots/": "", folder + "snapshots/elohim-20260101T000000Z-v3.db": owner})
	for _, name := range []string{"elohim.db-wal", "audit.db-wal", "audit.db-shm", "metrics.db", "metrics.db-journal"} {
		files[folder+name] = owner
	}
	return files
}

// backupFiles returns the files that a backup without the metric history has.
func backupFiles(folder, owner string) tree {
	return tree{folder: "", folder + "elohim.db": owner, folder + "audit.db": owner}
}

// replacedSet returns the files in folder of a hub that had key and worked with them, with the note
// beside them.
func replacedSet(test *testing.T, folder, owner string, key testKey) tree {
	test.Helper()
	return joined(hubFiles(folder, owner), tree{folder + replacedNoteName: noteText(test, key.vault.MasterKeyID(), true)})
}

// untriedSet is replacedSet for data that no start of the hub had worked with.
func untriedSet(test *testing.T, folder, owner string, key testKey) tree {
	test.Helper()
	return joined(hubFiles(folder, owner), tree{folder + replacedNoteName: noteText(test, key.vault.MasterKeyID(), false)})
}

// untouchedFiles are those in the data folder that no restore may touch.
var untouchedFiles = tree{dataFolder: "", dataFolder + lockName: "", dataFolder + "metrics-set-aside-20260101T000000Z.db": "an older history"}

// testKey is a master key.
type testKey struct {
	vault *vault.Vault
	// name is what the key is called in the trees that readable returns.
	name string
	// line is the content of its file.
	line string
}

func newTestKey(test *testing.T, name string) testKey {
	test.Helper()
	key := testKey{vault: vaulttest.Open(test, nil), name: name}
	path := filepath.Join(test.TempDir(), name)
	if writeError := key.vault.WriteMasterKeyFile(path); writeError != nil {
		test.Fatal(writeError)
	}
	content, readError := os.ReadFile(filepath.Clean(path))
	if readError != nil {
		test.Fatal(readError)
	}
	key.line = string(content)
	return key
}

// anyIDPattern finds the IDs of restores.
var anyIDPattern = regexp.MustCompile(`[a-z2-7]{26}`)

// readable returns the tree with what databaseText says in place of the databases, the names of keys
// in place of the keys and their IDs, "<EARLIER-ID>" in place of testEarlierID, and "<ID>" in place
// of the IDs of other restores, so that two restores leave the same tree.
func (tree tree) readable(keys ...testKey) tree {
	replacements := make([]string, 0, 2+4*len(keys))
	replacements = append(replacements, testEarlierID, "<EARLIER-ID>")
	for _, key := range keys {
		replacements = append(replacements, key.line, key.name, key.vault.MasterKeyID(), key.name)
	}
	replacer := strings.NewReplacer(replacements...)
	readable := make(map[string]string, len(tree))
	for path, content := range tree {
		content = databaseText(content)
		readable[anyIDPattern.ReplaceAllString(replacer.Replace(path), "<ID>")] = anyIDPattern.ReplaceAllString(replacer.Replace(content), "<ID>")
	}
	return readable
}

// differences returns a line for each path that isn't the same in got and want, or "" if there
// is none.
func differences(got, want tree) string {
	var lines strings.Builder
	for path := range joined(got, want) {
		gotContent, isGot := got[path]
		wantContent, isWanted := want[path]
		if isGot != isWanted || gotContent != wantContent {
			fmt.Fprintf(&lines, "  %s: there %t with %q, want it %t with %q\n", path, isGot, gotContent, isWanted, wantContent)
		}
	}
	return lines.String()
}

// noteText returns the content of a replacedNote whose data had the key called keyName.
func noteText(test *testing.T, keyName string, wasLastWorking bool) string {
	test.Helper()
	document, encodeError := json.Marshal(replacedNote{ReplacedAt: testTime, HubVersion: "v0.2.0", MasterKeyID: keyName, WasLastWorking: wasLastWorking})
	if encodeError != nil {
		test.Fatal(encodeError)
	}
	return string(document)
}

// openTestData opens the hub's data in root, as a hub does at its start.
func openTestData(test *testing.T, root string, isKeyWithData bool) *HubData {
	test.Helper()
	config := Config{
		DataDirectory: filepath.Join(root, dataFolder), MasterKeyFile: filepath.Join(root, keyFolder, "master.key"),
		HubVersion: "v0.2.0", Now: func() time.Time { return testTime },
	}
	if isKeyWithData {
		config.MasterKeyFile = filepath.Join(config.DataDirectory, "master.key")
	}
	data, openError := Open(context.Background(), config)
	if openError != nil {
		test.Fatal(openError)
	}
	return data
}

func closeTestData(test *testing.T, data *HubData) {
	test.Helper()
	if closeError := data.Close(); closeError != nil {
		test.Error(closeError)
	}
}
