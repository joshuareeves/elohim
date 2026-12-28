package backup

import (
	"archive/tar"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
	"elohim/internal/hub/vault"
	"elohim/internal/hub/vault/vaulttest"
)

// Tests for spec m2/backup; AC numbers refer to it.

// testTime is the hub's time at the start of a test, and testName the name of a backup
// that is made then.
var testTime = time.Date(2026, time.December, 27, 15, 4, 5, 0, time.UTC)

const testName = "elohim-backup-20261227T150405Z-v0.1.0.tar"

// testHub is the data of a hub that runs: its databases are open.
type testHub struct {
	config                                       Config
	mainDatabase, auditDatabase, metricsDatabase *sql.DB
	auditLog                                     *audit.Log
}

func newTestHub(test *testing.T) testHub {
	test.Helper()
	testContext, logger, dataDirectory := context.Background(), slog.New(slog.DiscardHandler), test.TempDir()
	hub := testHub{
		mainDatabase:    openTestDatabase(test, filepath.Join(dataDirectory, mainDatabaseName)),
		auditDatabase:   openTestDatabase(test, filepath.Join(dataDirectory, auditDatabaseName)),
		metricsDatabase: openTestDatabase(test, filepath.Join(dataDirectory, metricsDatabaseName)),
	}
	_, metricsError := database.MigrateMetrics(testContext, hub.metricsDatabase, database.MetricsMigrations(), logger)
	migrateError := errors.Join(metricsError,
		database.MigrateMain(testContext, hub.mainDatabase, database.MainMigrations(), "v0.1.0", filepath.Join(dataDirectory, "snapshots"), logger),
		database.MigrateAudit(testContext, hub.auditDatabase, database.AuditMigrations(), logger))
	if migrateError != nil {
		test.Fatal(migrateError)
	}
	hub.auditLog = audit.New(hub.auditDatabase)
	hub.config = Config{
		DataDirectory: dataDirectory, KeyVault: vaulttest.Open(test, hub.mainDatabase), HubVersion: "v0.1.0", Now: func() time.Time { return testTime },
	}
	return hub
}

func openTestDatabase(test *testing.T, path string) *sql.DB {
	test.Helper()
	pool, openError := database.Open(context.Background(), path)
	if openError != nil {
		test.Fatal(openError)
	}
	test.Cleanup(func() {
		if closeError := pool.Close(); closeError != nil {
			test.Error(closeError)
		}
	})
	return pool
}

// change changes the main database as the hub does, with an entry in the audit log
// before it commits. name is the change's own.
func (hub testHub) change(name string, content []byte) error {
	return database.InTransaction(context.Background(), hub.mainDatabase, func(transaction *sql.Tx) error {
		if putError := hub.config.KeyVault.PutInTransaction(context.Background(), transaction, name, content); putError != nil {
			return putError
		}
		return hub.auditLog.Append(context.Background(), audit.Entry{
			ActorType: audit.ActorSystem, Action: "test.changed", TargetID: name, Result: audit.ResultSuccess,
		})
	})
}

// newTestUse returns a use of folder in which every file operation ends.
func newTestUse(folder string) *folderUse {
	return newFolderUse(folder, func() {})
}

// makeBackup makes a whole backup in folder.
func (hub testHub) makeBackup(ctx context.Context, folder string, includesHistory bool) (File, error) {
	copies, copyError := makeCopies(ctx, hub.config, includesHistory)
	if copyError != nil {
		return File{}, copyError
	}
	return copies.write(ctx, newTestUse(folder))
}

// queryTexts returns the one column of every row that query gives.
func queryTexts(test *testing.T, pool *sql.DB, query string) map[string]struct{} {
	test.Helper()
	rows, queryError := pool.QueryContext(context.Background(), query)
	if queryError != nil {
		test.Fatal(queryError)
	}
	defer func() {
		if closeError := rows.Close(); closeError != nil {
			test.Error(closeError)
		}
	}()
	texts := map[string]struct{}{}
	for rows.Next() {
		var text string
		if scanError := rows.Scan(&text); scanError != nil {
			test.Fatal(scanError)
		}
		texts[text] = struct{}{}
	}
	if rowsError := rows.Err(); rowsError != nil {
		test.Fatal(rowsError)
	}
	return texts
}

// fileNames returns the names of what is in folder.
func fileNames(test *testing.T, folder string) []string {
	test.Helper()
	entries, listError := os.ReadDir(folder)
	if listError != nil {
		test.Fatal(listError)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func readTestFile(test *testing.T, path string) []byte {
	test.Helper()
	content, readError := os.ReadFile(filepath.Clean(path))
	if readError != nil {
		test.Fatal(readError)
	}
	return content
}

func writeTestFile(test *testing.T, path string, content []byte) {
	test.Helper()
	if writeError := os.WriteFile(path, content, 0o600); writeError != nil {
		test.Fatal(writeError)
	}
}

// checkNoPath fails the test if testedError has a path or the name of a backup in its text.
func checkNoPath(test *testing.T, testedError error) {
	test.Helper()
	if text := fmt.Sprint(testedError); strings.ContainsRune(text, filepath.Separator) || strings.Contains(text, "elohim-backup-") {
		test.Errorf("the error %q has a path or the name of a backup in it", text)
	}
}

// steppingContext calls atStep each time that something asks whether it has ended, right
// after the answer is decided, with the number of the time, from 1. So a test can cancel
// or change something at each of these points, without depending on time.
type steppingContext struct {
	context.Context
	stepCount atomic.Int64
	atStep    func(step int64)
}

func (steppingContext *steppingContext) Err() error {
	contextError := steppingContext.Context.Err()
	steppingContext.atStep(steppingContext.stepCount.Add(1))
	return contextError
}

func (steppingContext *steppingContext) Done() <-chan struct{} {
	steppingContext.atStep(steppingContext.stepCount.Add(1))
	return steppingContext.Context.Done()
}

// cancelledAt returns a context that is cancelled at a step.
func cancelledAt(test *testing.T, wantStep int64) context.Context {
	test.Helper()
	cancellableContext, cancel := context.WithCancel(context.Background())
	test.Cleanup(cancel)
	return &steppingContext{Context: cancellableContext, atStep: func(step int64) {
		if step >= wantStep {
			cancel()
		}
	}}
}

// forgedEntry is an entry of a backup that a test puts together.
type forgedEntry struct {
	header  tar.Header
	content []byte
}

// forgery is a backup that a test puts together, so that it can be wrong in one point
// only. Its databases aren't any: Read never looks into them.
type forgery struct {
	name     string
	manifest Manifest
	// manifestText is written instead of manifest if it isn't empty.
	manifestText string
	// databases are the entries after the manifest's.
	databases []forgedEntry
	keyVault  *vault.Vault
	// changeSealed changes what the seal covers, before it's made.
	changeSealed func(content []byte) []byte
	// changeWhole changes everything, the seal included.
	changeWhole func(content []byte) []byte
}

// forgedDatabaseSize isn't a whole number of blocks, and is more than one chunk.
const forgedDatabaseSize = copyChunkSize + 700

// newForgery returns a backup in which nothing is wrong yet, with the history.
func newForgery(keyVault *vault.Vault) *forgery {
	names := []string{mainDatabaseName, auditDatabaseName, metricsDatabaseName}
	forged := &forgery{
		name: testName, keyVault: keyVault,
		manifest:  Manifest{FormatVersion: 1, HubVersion: "v0.1.0", CreatedAt: testTime, MasterKeyID: keyVault.MasterKeyID(), Databases: make([]Database, 0, len(names))},
		databases: make([]forgedEntry, 0, len(names)),
	}
	for _, name := range names {
		content := bytes.Repeat([]byte(name[:4]), forgedDatabaseSize/4)
		forged.manifest.Databases = append(forged.manifest.Databases, Database{Name: name, Size: forgedDatabaseSize, SchemaVersion: 1})
		forged.databases = append(forged.databases, newForgedEntry(name, content))
	}
	return forged
}

// shrink leaves only a few bytes of each database, for a test that needs many backups.
func (forgery *forgery) shrink() {
	for databaseIndex, entry := range forgery.databases {
		content := entry.content[:3]
		forgery.databases[databaseIndex] = newForgedEntry(entry.header.Name, content)
		forgery.manifest.Databases[databaseIndex].Size = int64(len(content))
	}
}

func newForgedEntry(name string, content []byte) forgedEntry {
	return forgedEntry{header: tar.Header{Typeflag: tar.TypeReg, Name: name, Size: int64(len(content)), Mode: 0o600, Format: tar.FormatGNU}, content: content}
}

// content returns the whole file.
func (forgery *forgery) content(test *testing.T) []byte {
	test.Helper()
	manifestText := []byte(forgery.manifestText)
	if len(manifestText) == 0 {
		var encodeError error
		if manifestText, encodeError = json.Marshal(forgery.manifest); encodeError != nil {
			test.Fatal(encodeError)
		}
	}
	var archive bytes.Buffer
	for _, entry := range append([]forgedEntry{newForgedEntry(manifestName, manifestText)}, forgery.databases...) {
		archive.Write(entryBytes(test, entry))
	}
	archive.Write(entryBytes(test, newForgedEntry(sealName, make([]byte, vault.BackupSealSize)))[:blockSize])
	sealedContent := archive.Bytes()
	if forgery.changeSealed != nil {
		sealedContent = forgery.changeSealed(sealedContent)
	}
	seal, sealError := forgery.keyVault.NewBackupSeal()
	if sealError != nil {
		test.Fatal(sealError)
	}
	if _, writeError := seal.Write(sealedContent); writeError != nil {
		test.Fatal(writeError)
	}
	end := make([]byte, blockSize+archiveEndSize)
	copy(end, seal.Sum())
	wholeContent := append(bytes.Clone(sealedContent), end...)
	if forgery.changeWhole != nil {
		wholeContent = forgery.changeWhole(wholeContent)
	}
	return wholeContent
}

// entryBytes returns the blocks of an entry. The header is on its own, so that its size
// can be a wrong one.
func entryBytes(test *testing.T, entry forgedEntry) []byte {
	test.Helper()
	var blocks bytes.Buffer
	if headerError := tar.NewWriter(&blocks).WriteHeader(&entry.header); headerError != nil {
		test.Fatal(headerError)
	}
	blocks.Write(entry.content)
	blocks.Write(make([]byte, paddingSize(int64(len(entry.content)))))
	return blocks.Bytes()
}

// write writes the file into a folder of its own, which it returns.
func (forgery *forgery) write(test *testing.T) (folder string) {
	test.Helper()
	folder = test.TempDir()
	writeTestFile(test, filepath.Join(folder, forgery.name), forgery.content(test))
	return folder
}
