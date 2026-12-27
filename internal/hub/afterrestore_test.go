package hub

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"elohim/internal/agent"
	"elohim/internal/hub/audit"
	"elohim/internal/hub/backup"
	"elohim/internal/hub/database"
	"elohim/internal/hub/restore"
	"elohim/internal/hub/vault"
)

// Tests for spec m2/backup, ACs 8, 10 and 11; AC numbers refer to it. internal/hub/restore has
// those of the swap itself.

// restoredHub is a hub that doesn't run, with the backup that was made of it.
type restoredHub struct {
	config   Config
	folder   *backup.Folder
	backup   backup.File
	keyVault *vault.Vault
}

// openKey returns a vault with the master key in the file at path, without a database.
func openKey(test *testing.T, path string) *vault.Vault {
	test.Helper()
	keyVault, openError := vault.OpenExisting(context.Background(), nil, path)
	if openError != nil {
		test.Fatal(openError)
	}
	return keyVault
}

// backupConfig is testConfig for a hub in folders of its own, with one for its backups.
func backupConfig(test *testing.T) Config {
	test.Helper()
	config := testConfig(ownerOnlyDirectory(test), "127.0.0.1:0")
	config.BackupDirectory, config.MountTable, config.BlockDevices = test.TempDir(), linuxMountTable, linuxBlockDevices
	return config
}

// startOnce starts the hub with config and stops it. It has a new user with a session then.
func startOnce(test *testing.T, config Config) {
	test.Helper()
	if stopError := startHubWithConfig(test, config).stop(); stopError != nil {
		test.Fatal(stopError)
	}
}

// newRestoredHub starts a hub, stops it, and makes a backup of it.
func newRestoredHub(test *testing.T) restoredHub {
	test.Helper()
	config := backupConfig(test)
	startOnce(test, config)
	return backUp(test, config)
}

// backUp makes a backup of the hub with config, which doesn't run.
func backUp(test *testing.T, config Config) restoredHub {
	test.Helper()
	hub := restoredHub{config: config, folder: newBackupFolder(config), keyVault: openKey(test, config.MasterKeyFile)}
	var backupError error
	hub.backup, backupError = hub.folder.Backup(context.Background(), backup.Config{DataDirectory: config.DataDirectory, KeyVault: hub.keyVault, HubVersion: "v0.1.0", Now: time.Now}, false)
	if backupError != nil {
		test.Fatal(backupError)
	}
	return hub
}

// swapIn puts what findSource returns in the place of the data of the hub with config.
func swapIn(test *testing.T, config Config, order restore.Order, findSource func(data *restore.HubData) (*restore.Source, error)) error {
	test.Helper()
	data, openError := restore.Open(context.Background(), restore.Config{DataDirectory: config.DataDirectory, MasterKeyFile: config.MasterKeyFile, HubVersion: "v0.2.0", Now: time.Now})
	if openError != nil {
		test.Fatal(openError)
	}
	defer func() {
		if closeError := data.Close(); closeError != nil {
			test.Error(closeError)
		}
	}()
	source, sourceError := findSource(data)
	if sourceError != nil {
		test.Fatal(sourceError)
	}
	return data.Swap(context.Background(), source, order)
}

// restoreInto restores the hub's backup into the hub with config.
func (hub restoredHub) restoreInto(test *testing.T, config Config, order restore.Order) {
	test.Helper()
	swapError := swapIn(test, config, order, func(data *restore.HubData) (*restore.Source, error) {
		return data.ReadBackup(context.Background(), hub.folder, hub.backup.Name, hub.keyVault)
	})
	if swapError != nil {
		test.Fatal(swapError)
	}
}

// queryNumber returns the number that query gives with arguments in the database at path.
func queryNumber(test *testing.T, path, query string, arguments ...any) (number int64) {
	test.Helper()
	pool, openError := database.Open(context.Background(), path)
	if openError != nil {
		test.Fatal(openError)
	}
	defer func() {
		if closeError := pool.Close(); closeError != nil {
			test.Error(closeError)
		}
	}()
	if queryError := pool.QueryRowContext(context.Background(), query, arguments...).Scan(&number); queryError != nil {
		test.Fatal(queryError)
	}
	return number
}

// restoredEntries returns the audit records of restores.
func restoredEntries(test *testing.T, dataDirectory string) []audit.Record {
	test.Helper()
	auditDatabase, openError := database.Open(context.Background(), auditDatabasePath(dataDirectory))
	if openError != nil {
		test.Fatal(openError)
	}
	records, readError := audit.New(auditDatabase).Read(context.Background(), 0, 100)
	if closeError := auditDatabase.Close(); readError != nil || closeError != nil {
		test.Fatal(readError, closeError)
	}
	var restores []audit.Record
	for _, record := range records {
		if record.Action == "backup.restored" {
			restores = append(restores, record)
		}
	}
	return restores
}

const (
	countSessions = "SELECT count(*) FROM sessions"
	countUsers    = "SELECT count(*) FROM users"
	lowestStep    = "SELECT min(last_used_step) FROM authenticators"
	// addUnfinishedSignIn gives every user a sign-in that waits for a code.
	addUnfinishedSignIn    = "INSERT INTO unfinished_sign_ins (id, token_hash, user_id, created_at) SELECT 'waiting-' || id, randomblob(32), id, unixepoch() * 1000 FROM users"
	countUnfinishedSignIns = "SELECT count(*) FROM unfinished_sign_ins"
)

// AC-10: after a restore the hub has the data of the backup, no session and no unfinished
// sign-in, and an audit entry with the backup and who restored it. No code of an authenticator works
// that would be accepted now, nor the one that was given for the restore. A later start does none
// of it again.
func TestRunCompletesARestore(test *testing.T) {
	futureStep := time.Now().Unix()/30 + 5
	for _, testCase := range []struct {
		name          string
		order         restore.Order
		wantActorType audit.ActorType
		wantActorName string
		wantStep      int64
	}{
		{"with the command", restore.Order{}, audit.ActorSystem, "", time.Now().Unix()/30 + 1},
		{"on the page", restore.Order{Caller: &audit.Caller{UserID: "id-of-maple", Username: "maple", SessionID: "session-of-maple", SourceIP: "192.0.2.7"}, CodeStep: futureStep}, audit.ActorUser, "maple", futureStep},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			config := backupConfig(test)
			databasePath := mainDatabasePath(config.DataDirectory)
			startOnce(test, config)
			executeOn(test, databasePath, addUnfinishedSignIn)
			hub := backUp(test, config)
			userCount := queryNumber(test, databasePath, countUsers)
			// This adds a user who isn't in the backup.
			startOnce(test, config)
			startedAt := time.Now()
			hub.restoreInto(test, config, testCase.order)
			if queryNumber(test, databasePath, countSessions) == 0 || queryNumber(test, databasePath, countUnfinishedSignIns) == 0 {
				test.Fatal("the backup has no session or no unfinished sign-in to end")
			}

			logs := startAndStop(test, config.DataDirectory)

			if _, isLogged := findLogEntry(test, logs, "the hub's data was restored"); !isLogged {
				test.Errorf("the restore isn't in the hub's log:\n%s", logs)
			}
			// The backup has no history, and what the hub had is among the replaced data.
			if strings.Contains(logs, "any earlier metric history is gone") {
				test.Error("the hub warns that its history is gone")
			}
			if restoredUsers := queryNumber(test, databasePath, countUsers); restoredUsers != userCount {
				test.Errorf("the hub has %d users, want the %d of the backup", restoredUsers, userCount)
			}
			if sessionCount, unfinishedCount := queryNumber(test, databasePath, countSessions), queryNumber(test, databasePath, countUnfinishedSignIns); sessionCount != 0 || unfinishedCount != 0 {
				test.Errorf("%d sessions and %d unfinished sign-ins are left", sessionCount, unfinishedCount)
			}
			if step := queryNumber(test, databasePath, lowestStep); step < testCase.wantStep || step > testCase.wantStep+4 {
				test.Errorf("the codes up to step %d are used up, want up to %d", step, testCase.wantStep)
			}
			checkRestoredEntry(test, hub, testCase.wantActorType, testCase.wantActorName)
			storedRestores := queryNumber(test, databasePath, "SELECT count(*) FROM last_restore WHERE backup_name = ? AND backup_hub_version = 'v0.1.0'", hub.backup.Name)
			restoredAt := queryNumber(test, databasePath, "SELECT restored_at FROM last_restore")
			createdAt := queryNumber(test, databasePath, "SELECT backup_created_at FROM last_restore")
			if storedRestores != 1 || restoredAt < startedAt.UnixMilli() || createdAt != hub.backup.Manifest.CreatedAt.UnixMilli() {
				test.Errorf("the hub has stored %d restores, at %d, of a backup of %d", storedRestores, restoredAt, createdAt)
			}

			startOnce(test, config)
			startAndStop(test, config.DataDirectory)
			if sessionCount := queryNumber(test, databasePath, countSessions); sessionCount != 1 {
				test.Errorf("after two more starts there are %d sessions, want the one since the restore", sessionCount)
			}
			checkRestoredEntry(test, hub, testCase.wantActorType, testCase.wantActorName)
		})
	}
}

// checkRestoredEntry fails the test unless the audit log has one entry about the hub's restore.
func checkRestoredEntry(test *testing.T, hub restoredHub, wantActorType audit.ActorType, wantActorName string) {
	test.Helper()
	entries := restoredEntries(test, hub.config.DataDirectory)
	if len(entries) != 1 {
		test.Fatalf("the audit log has %d entries about restores, want 1", len(entries))
	}
	entry := entries[0]
	if entry.ActorType != wantActorType || entry.ActorName != wantActorName || entry.TargetName != hub.backup.Name || entry.Result != audit.ResultSuccess {
		test.Errorf("the entry is %+v, want the backup %s by %s %s", entry, hub.backup.Name, wantActorType, wantActorName)
	}
	if entry.Details["hubVersion"] != "v0.1.0" || entry.Details["createdAt"] != hub.backup.Manifest.CreatedAt.Format(time.RFC3339) {
		test.Errorf("the entry has the details %v", entry.Details)
	}
}

// AC-10, AC-11: if the start after a restore fails in the middle of its part, the next one does
// it, and only the audit entry can be there twice. If a start fails after that part, the next one
// doesn't end the new sessions. The data of an earlier restore stays until a start has worked.
func TestRunCompletesARestoreAfterFailedStarts(test *testing.T) {
	hub := newRestoredHub(test)
	dataDirectory := hub.config.DataDirectory
	hub.restoreInto(test, hub.config, restore.Order{})
	startAndStop(test, dataDirectory)
	hub.restoreInto(test, hub.config, restore.Order{})
	outdatedCount := func() int {
		folders, globError := filepath.Glob(filepath.Join(dataDirectory, "outdated-data-*"))
		if globError != nil {
			test.Fatal(globError)
		}
		return len(folders)
	}
	executeOn(test, mainDatabasePath(dataDirectory), "CREATE TRIGGER fail_restore BEFORE DELETE ON sessions BEGIN SELECT RAISE(ABORT, 'a full disk'); END")

	refusal, _ := refusedStart(test, hub.config)
	checkContains(test, refusal, "completing the restore", "a full disk")
	if restoreCount := queryNumber(test, mainDatabasePath(dataDirectory), "SELECT count(*) FROM last_restore"); restoreCount != 0 || outdatedCount() != 1 {
		test.Errorf("after the failed start %d restores are stored, and %d older sets of data are there, want none and one", restoreCount, outdatedCount())
	}
	executeOn(test, mainDatabasePath(dataDirectory), "DROP TRIGGER fail_restore")

	occupied, listenError := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if listenError != nil {
		test.Fatal(listenError)
	}
	defer func() { _ = occupied.Close() }() // nothing was sent over it that a failure could lose
	occupiedConfig := hub.config
	occupiedConfig.ListenAddress = occupied.Addr().String()
	refusal, _ = refusedStart(test, occupiedConfig)
	checkContains(test, refusal, "address already in use")
	if sessionCount := queryNumber(test, mainDatabasePath(dataDirectory), countSessions); sessionCount != 0 || outdatedCount() != 1 {
		test.Errorf("after the start that couldn't listen there are %d sessions and %d older sets of data, want none and one", sessionCount, outdatedCount())
	}

	executeOn(test, mainDatabasePath(dataDirectory), "INSERT INTO sessions (id, token_hash, user_id, created_at, last_used_at) SELECT 'new', randomblob(32), id, 1, 1 FROM users LIMIT 1")
	startAndStop(test, dataDirectory)
	if sessionCount := queryNumber(test, mainDatabasePath(dataDirectory), countSessions); sessionCount != 1 || outdatedCount() != 0 {
		test.Errorf("after the start that worked there are %d sessions and %d older sets of data, want the new one and none", sessionCount, outdatedCount())
	}
	if entries := restoredEntries(test, dataDirectory); len(entries) != 2 {
		test.Errorf("the audit log has %d entries about restores, want one more than the one restore", len(entries))
	}
	if replaced, findError := restore.FindReplacedData(dataDirectory); findError != nil || replaced.Size == 0 {
		test.Errorf("the data that the last restore replaced is %+v (%v)", replaced, findError)
	}
}

// AC-11: the hub starts with replaced data whose note is damaged. Its log says to delete the folder
// by hand, and doesn't promise that the next start can.
func TestRunNamesReplacedDataWithADamagedNote(test *testing.T) {
	dataDirectory := filepath.Join(test.TempDir(), "data")
	damagedSets := []struct{ folderName, message string }{
		{"deleted-data-aaaaaaaaaaaaaaaaaaaaaaaaaa", "couldn't delete what an interrupted restore left"},
		{"outdated-data-aaaaaaaaaaaaaaaaaaaaaaaaaa", "couldn't delete the data that an earlier restore had replaced"},
	}
	for _, damaged := range damagedSets {
		folder := filepath.Join(dataDirectory, damaged.folderName)
		if createError := os.MkdirAll(folder, 0o700); createError != nil {
			test.Fatal(createError)
		}
		if writeError := os.WriteFile(filepath.Join(folder, "replaced.json"), []byte("{"), 0o600); writeError != nil {
			test.Fatal(writeError)
		}
	}

	logs := startAndStop(test, dataDirectory)

	for _, damaged := range damagedSets {
		checkContains(test, loggedField(test, logs, damaged.message, "error"), damaged.folderName, "delete this folder in the data folder by hand")
	}
}

// Spec m2/backup, "After the swap": an enrollment token that wasn't used by the time of the backup
// doesn't work after a restore, since it may have been used in between. The page shows the host as one
// whose token has expired, and a new token works.
func TestRunEndsEnrollmentTokensAfterARestore(test *testing.T) {
	config := backupConfig(test)
	firstHub := startHubWithConfig(test, config)
	oldListener, oldPort := listenLoopback(test)
	oldCredentials := registerMachine(test, firstHub.address, oldPort)
	newListener, newPort := listenLoopback(test)
	replacedCredentials := registerMachine(test, firstHub.address, newPort)
	if stopError := firstHub.stop(); stopError != nil {
		test.Fatal(stopError)
	}
	backUp(test, config).restoreInto(test, config, restore.Order{})
	// It's there before the hub is, which would have it enroll at once.
	oldStateDirectory := startAgent(test, oldListener, oldCredentials)

	hub := startHubWithConfig(test, config)

	_, listed := get(test, fmt.Sprintf("https://%s/api/v1/machines", hub.address))
	if strings.Count(listed, `"state":"tokenExpired"`) != 2 {
		test.Errorf("the hosts are %s, want both with an expired token", listed)
	}
	tokenURL := fmt.Sprintf("https://%s/api/v1/machines/%s/token", hub.address, replacedCredentials.MachineID)
	newCredentials := requestCredentials(test, tokenURL, `{"platform": "docker"}`, http.StatusOK)
	waitUntilEnrolled(test, startAgent(test, newListener, newCredentials), hub.logs)
	if state, loadError := agent.LoadState(oldStateDirectory); loadError != nil || state.Enrolled() {
		test.Errorf("the agent with the token from before the backup is enrolled (%v)", loadError)
	}
	if stopError := hub.stop(); stopError != nil {
		test.Error(stopError)
	}
}

// AC-11: a hub that has another master key gets the backup's, and so its CA and identity. The
// replaced data can be restored in the same way, with its own key.
func TestRunAfterARestoreWithAnotherKey(test *testing.T) {
	restored := newRestoredHub(test)
	current := newRestoredHub(test)
	config := current.config
	certificate, restoredCertificate := storedTLSCertificate(test, config.DataDirectory), storedTLSCertificate(test, restored.config.DataDirectory)

	restored.restoreInto(test, config, restore.Order{})
	startAndStop(test, config.DataDirectory)

	checkRestoredKeys(test, config, restored.keyVault.MasterKeyID(), restoredCertificate)
	keyDetails, inspectError := os.Stat(config.MasterKeyFile)
	if inspectError != nil || keyDetails.Mode().Perm() != 0o400 {
		test.Errorf("the new master key file has the mode %v (%v), want 0400", keyDetails.Mode().Perm(), inspectError)
	}

	swapError := swapIn(test, config, restore.Order{}, func(data *restore.HubData) (*restore.Source, error) {
		return data.ReplacedSource(context.Background(), nil)
	})
	if swapError != nil {
		test.Fatal(swapError)
	}
	startAndStop(test, config.DataDirectory)

	checkRestoredKeys(test, config, current.keyVault.MasterKeyID(), certificate)
	if entries := restoredEntries(test, config.DataDirectory); len(entries) != 1 || entries[0].TargetName != restore.ReplacedDataName {
		test.Errorf("the entries about restores are %+v, want one about the replaced data", entries)
	}
}

// checkRestoredKeys fails the test unless the hub has the master key with this ID, and the TLS
// certificate.
func checkRestoredKeys(test *testing.T, config Config, wantKeyID string, wantCertificate []byte) {
	test.Helper()
	if keyID := openKey(test, config.MasterKeyFile).MasterKeyID(); keyID != wantKeyID {
		test.Errorf("the hub has the master key %s, want %s", keyID, wantKeyID)
	}
	if !slices.Equal(storedTLSCertificate(test, config.DataDirectory), wantCertificate) {
		test.Error("the hub has another TLS certificate than the data that was restored")
	}
}

// AC-8: a backup of an older version is accepted, and the hub's start migrates it before it
// completes the restore.
func TestRunMigratesARestoredBackupOfAnOlderHub(test *testing.T) {
	config := backupConfig(test)
	createOlderHub(test, config.DataDirectory, config.MasterKeyFile)
	hub := backUp(test, config)
	hub.restoreInto(test, config, restore.Order{})

	startAndStop(test, config.DataDirectory)

	currentVersion, newestVersion := mainSchemaVersions(test, config.DataDirectory)
	if restoreCount := queryNumber(test, mainDatabasePath(config.DataDirectory), "SELECT count(*) FROM last_restore"); currentVersion != newestVersion || restoreCount != 1 {
		test.Errorf("the database has the version %d, want %d, and %d restores, want 1", currentVersion, newestVersion, restoreCount)
	}
}

// AC-8: a backup with the seal of another key is refused, and nothing has changed.
func TestReadBackupOfAnotherKeyChangesNothing(test *testing.T) {
	restored, current := newRestoredHub(test), newRestoredHub(test)
	namesBefore := folderNames(test, current.config.DataDirectory)
	data, openError := restore.Open(context.Background(), restore.Config{DataDirectory: current.config.DataDirectory, MasterKeyFile: current.config.MasterKeyFile, Now: time.Now})
	if openError != nil {
		test.Fatal(openError)
	}
	_, readError := data.ReadBackup(context.Background(), restored.folder, restored.backup.Name, current.keyVault)
	if closeError := data.Close(); closeError != nil {
		test.Error(closeError)
	}
	checkContains(test, readError.Error(), "it needs the key with the ID "+restored.keyVault.MasterKeyID())
	if names := folderNames(test, current.config.DataDirectory); !slices.Equal(names, namesBefore) {
		test.Errorf("the data folder has %v, want %v", names, namesBefore)
	}
}

// folderNames returns the sorted names of what is in folder.
func folderNames(test *testing.T, folder string) []string {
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

// AC-11: the hub finishes a restore that was interrupted before it does anything else. It refuses
// to start as long as it can't, and so do the commands.
func TestRunFinishesAnInterruptedRestore(test *testing.T) {
	restored, current := newRestoredHub(test), newRestoredHub(test)
	config := current.config
	// The file with the replaced key can't get its name, once the databases were moved.
	obstacle := fmt.Sprintf("%s.replaced-%s", config.MasterKeyFile, current.keyVault.MasterKeyID())
	if createError := os.MkdirAll(filepath.Join(obstacle, "something"), 0o700); createError != nil {
		test.Fatal(createError)
	}
	swapError := swapIn(test, config, restore.Order{}, func(data *restore.HubData) (*restore.Source, error) {
		return data.ReadBackup(context.Background(), restored.folder, restored.backup.Name, restored.keyVault)
	})
	checkContains(test, swapError.Error(), restore.ErrUnfinished.Error())

	refusal, _ := refusedStart(test, config)
	checkContains(test, refusal, "finishing a restore that was interrupted")
	_, resetError := ResetTLSCertificate(context.Background(), TLSResetConfig{DataDirectory: config.DataDirectory, MasterKeyFile: config.MasterKeyFile}, slog.New(slog.DiscardHandler))
	if resetError == nil || !strings.Contains(resetError.Error(), "a restore of the hub's data was interrupted") {
		test.Errorf("tls reset gives %v", resetError)
	}

	if removeError := os.RemoveAll(obstacle); removeError != nil {
		test.Fatal(removeError)
	}
	logs := startAndStop(test, config.DataDirectory)
	if _, isLogged := findLogEntry(test, logs, "finished a restore that was interrupted"); !isLogged {
		test.Errorf("the hub doesn't log that it finished the restore:\n%s", logs)
	}
	checkRestoredKeys(test, config, restored.keyVault.MasterKeyID(), storedTLSCertificate(test, restored.config.DataDirectory))
}

// AC-11: in its container, a hub that finds a master key without a main database refuses to
// start. While a restore is unfinished, the database can be elsewhere in the data folder, so that
// refusal would keep the hub from finishing it.
func TestAnUnfinishedRestoreIsNoLeftoverKey(test *testing.T) {
	dataFolder, keyFolder := containerFolders(test)
	masterKeyFile := filepath.Join(keyFolder, "master.key")
	writeRandomKeyFile(test, masterKeyFile)
	if writeError := os.WriteFile(filepath.Join(dataFolder, "unfinished-restore.json"), nil, 0o600); writeError != nil {
		test.Fatal(writeError)
	}
	config := containerConfig(test, dataFolder, masterKeyFile, mountLine("/data", dataFolder), mountLine("/key", keyFolder))
	refusal, _ := refusedStart(test, config)
	checkContains(test, refusal, "unfinished-restore.json in the data folder is damaged")
}

// Spec m2/backup, "A lock on the data folder": a second hub is refused, also while a restore works
// with the folder, before it clears away anything. The first one goes on.
func TestRunRefusesADataFolderInUse(test *testing.T) {
	config := testConfig(ownerOnlyDirectory(test), "127.0.0.1:0")
	config.BackupDirectory = test.TempDir()
	hub := startHubWithConfig(test, config)
	copyPath, _ := leaveInterruptedBackup(test, config.DataDirectory, config.BackupDirectory)

	refusal, logs := refusedStart(test, config)

	checkContains(test, refusal, "ELOHIM_DATA_DIR "+config.DataDirectory, "a hub is running with this data folder")
	if logs != "" || !exists(test, copyPath) {
		test.Errorf("the second hub logged %q, and what a backup needs is there: %t", logs, exists(test, copyPath))
	}
	if status, _ := get(test, fmt.Sprintf("https://%s/api/v1/machines", hub.address)); status != 200 {
		test.Errorf("the first hub answers %d", status)
	}
	if stopError := hub.stop(); stopError != nil {
		test.Error(stopError)
	}
}
