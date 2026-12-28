package backupruns

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/backup"
	"elohim/internal/hub/database"
	"elohim/internal/hub/restore"
	"elohim/internal/hub/settings"
	"elohim/internal/hub/vault"
)

// testTime is the hub's time at the start of a test, and testName the name of a backup that is made
// then.
var testTime = time.Date(2026, time.December, 27, 15, 4, 5, 0, time.UTC)

const testName = "elohim-backup-20261227T150405Z-v0.1.0.tar"

// testCaller is who orders everything in these tests, and testOrder what they order a restore with.
var (
	testCaller = audit.Caller{UserID: "mapleid", Username: "maple", SessionID: "maplesessionid", SourceIP: "192.0.2.7"}
	testOrder  = restore.Order{Caller: &testCaller, CodeStep: 57_000_000}
)

// testHub is a hub that runs, as far as a Runner sees it.
type testHub struct {
	*Runner
	config          Config
	backupDirectory string
	logs            *strings.Builder
	// stopCount is how often the runner has had the hub stop.
	stopCount *atomic.Int64
	// beforeOperation is called before each file operation on the folder of the backups.
	beforeOperation atomic.Pointer[func()]
	// auditDatabase is the one below config.AuditLog.
	auditDatabase *sql.DB
}

func newTestHub(test *testing.T) *testHub {
	test.Helper()
	testContext, logger, dataDirectory := context.Background(), slog.New(slog.DiscardHandler), test.TempDir()
	hub := &testHub{backupDirectory: test.TempDir(), logs: &strings.Builder{}, stopCount: &atomic.Int64{}}
	mainDatabase := openTestDatabase(test, filepath.Join(dataDirectory, "elohim.db"))
	hub.auditDatabase = openTestDatabase(test, filepath.Join(dataDirectory, "audit.db"))
	metricsDatabase := openTestDatabase(test, filepath.Join(dataDirectory, "metrics.db"))
	_, metricsError := database.MigrateMetrics(testContext, metricsDatabase, database.MetricsMigrations(), logger)
	migrateError := errors.Join(metricsError,
		database.MigrateMain(testContext, mainDatabase, database.MainMigrations(), "v0.1.0", filepath.Join(dataDirectory, "snapshots"), logger),
		database.MigrateAudit(testContext, hub.auditDatabase, database.AuditMigrations(), logger))
	if migrateError != nil {
		test.Fatal(migrateError)
	}
	masterKeyFile := filepath.Join(dataDirectory, "master.key")
	auditLog := audit.New(hub.auditDatabase)
	keyVault, vaultError := vault.Open(testContext, mainDatabase, masterKeyFile, auditLog, logger)
	if vaultError != nil {
		test.Fatal(vaultError)
	}
	now := func() time.Time { return testTime }
	hubData, openError := restore.Open(testContext, restore.Config{DataDirectory: dataDirectory, MasterKeyFile: masterKeyFile, HubVersion: "v0.1.0", Now: now})
	if openError != nil {
		test.Fatal(openError)
	}
	test.Cleanup(func() {
		if closeError := hubData.Close(); closeError != nil {
			test.Error(closeError)
		}
	})
	hub.config = Config{
		Folder: backup.NewFolder(backup.FolderConfig{
			Path: hub.backupDirectory, DataDirectory: dataDirectory, MountTable: "/proc/self/mountinfo", BlockDevices: "/sys/dev/block",
			BeforeOperation: func() {
				if beforeOperation := hub.beforeOperation.Load(); beforeOperation != nil {
					(*beforeOperation)()
				}
			},
		}),
		Data: hubData, DataDirectory: dataDirectory, MainDatabase: mainDatabase, KeyVault: keyVault,
		Settings: settings.NewStore(mainDatabase, auditLog, settings.Addresses{}, make(chan struct{}, 1)), AuditLog: auditLog, HubVersion: "v0.1.0",
		StopHub: func() { hub.stopCount.Add(1) }, Now: now, Logger: slog.New(slog.NewJSONHandler(hub.logs, nil)),
	}
	hub.startAgain(test, context.Background())
	return hub
}

// startAgain gives the hub a new runner, as its next start within the same process does.
func (hub *testHub) startAgain(test *testing.T, ctx context.Context) {
	test.Helper()
	hub.Runner = NewRunner(ctx, hub.config)
	test.Cleanup(func() { hub.Stop() })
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

// startWaiting has a run go on until letEnd is called, or the test ends.
func (hub *testHub) startWaiting(test *testing.T, kind Kind, dataName string) (letEnd func()) {
	test.Helper()
	if reserveError := hub.reserve(); reserveError != nil {
		test.Fatal(reserveError)
	}
	mayEnd := make(chan struct{})
	letEnd = sync.OnceFunc(func() { close(mayEnd) })
	test.Cleanup(letEnd) // before that of startAgain, which waits for the run
	hub.start(kind, dataName, func(context.Context, Run) *Failure {
		<-mayEnd
		return nil
	})
	return letEnd
}

// status returns the hub's status, whose reading must not fail.
func (hub *testHub) status(test *testing.T) Status {
	test.Helper()
	status, statusError := hub.Status(context.Background())
	if statusError != nil {
		test.Fatal(statusError)
	}
	return status
}

// waitUntilIdle waits until nothing runs, and returns the status then.
func (hub *testHub) waitUntilIdle(test *testing.T) Status {
	test.Helper()
	var status Status
	waitUntil(test, "nothing runs", func() bool {
		status = hub.status(test)
		return status.Current == nil
	})
	return status
}

// backUp makes the backup called testName, which has to work.
func (hub *testHub) backUp(test *testing.T) {
	test.Helper()
	if startError := hub.StartBackup(context.Background(), testCaller); startError != nil {
		test.Fatal(startError)
	}
	status := hub.waitUntilIdle(test)
	if status.LastFailure != nil || len(status.Folder.Listing.Backups) == 0 {
		test.Fatalf("after the backup the status is %+v, want one in the list", status)
	}
}

// backUpAgain makes another backup. It deletes the first one, since the time stands still here, so that
// the other has the same name.
func (hub *testHub) backUpAgain(test *testing.T) {
	test.Helper()
	if removeError := os.Remove(filepath.Join(hub.backupDirectory, testName)); removeError != nil {
		test.Fatal(removeError)
	}
	hub.backUp(test)
}

// backupSize returns the size of the backup that is first in the list.
func (hub *testHub) backupSize(test *testing.T) int64 {
	test.Helper()
	return hub.status(test).Folder.Listing.Backups[0].Size
}

// lockAuditLog keeps everybody else from writing into the audit log until unlock is called, or the test
// ends. Whoever wants to waits, but only for a few seconds.
func (hub *testHub) lockAuditLog(test *testing.T) (unlock func()) {
	test.Helper()
	connection, connectError := hub.auditDatabase.Conn(context.Background())
	if connectError != nil {
		test.Fatal(connectError)
	}
	unlock = sync.OnceFunc(func() {
		_, rollbackError := connection.ExecContext(context.Background(), "ROLLBACK")
		if unlockError := errors.Join(rollbackError, connection.Close()); unlockError != nil {
			test.Error(unlockError)
		}
	})
	if _, lockError := connection.ExecContext(context.Background(), "BEGIN IMMEDIATE"); lockError != nil {
		test.Fatal(errors.Join(lockError, connection.Close()))
	}
	test.Cleanup(unlock)
	return unlock
}

// waitUntil waits until isMet, which is called every few milliseconds.
func waitUntil(test *testing.T, condition string, isMet func() bool) {
	test.Helper()
	for deadline := time.Now().Add(30 * time.Second); !isMet(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			test.Fatalf("after 30 seconds it isn't so that %s", condition)
		}
	}
}

// addReplacedData gives the hub data that an earlier restore has replaced, with the note text beside it.
// It returns its folder.
func (hub *testHub) addReplacedData(test *testing.T, note string) string {
	test.Helper()
	folder := filepath.Join(hub.config.DataDirectory, restore.ReplacedDataName)
	createError := errors.Join(os.Mkdir(folder, 0o700), os.WriteFile(filepath.Join(folder, "elohim.db"), make([]byte, 1000), 0o600),
		os.WriteFile(filepath.Join(folder, "replaced.json"), []byte(note), 0o600))
	if createError != nil {
		test.Fatal(createError)
	}
	return folder
}

// goodNote is the note beside data that had the hub's own master key.
func (hub *testHub) goodNote() string {
	return fmt.Sprintf(`{"replacedAt": "2026-12-20T18:40:00Z", "hubVersion": "v0.0.9", "masterKeyId": %q, "wasLastWorking": false}`, hub.config.KeyVault.MasterKeyID())
}

// entries returns the audit entries about what a user has ordered, the oldest first.
func (hub *testHub) entries(test *testing.T) []audit.Entry {
	test.Helper()
	records, readError := hub.config.AuditLog.Read(context.Background(), 0, 100)
	if readError != nil {
		test.Fatal(readError)
	}
	entries := make([]audit.Entry, 0, len(records))
	for _, record := range records {
		if record.TargetType != "" && record.ActorType == audit.ActorUser {
			entries = append(entries, record.Entry)
		}
	}
	return entries
}
