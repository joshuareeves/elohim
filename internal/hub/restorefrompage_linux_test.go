package hub

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/sys/unix"

	"elohim/internal/hub/accounts/accountstest"
	"elohim/internal/hub/audit"
	"elohim/internal/hub/backup"
	"elohim/internal/hub/backupruns"
	"elohim/internal/hub/database"
	"elohim/internal/hub/database/databasetest"
	"elohim/internal/hub/restore"
	"elohim/web"
)

// Tests for spec m2/backup, ACs 5, 12 and 13: a restore from the page, for which the hub starts again
// within its process. AC numbers refer to the spec. internal/hub/restore has the tests of the swap itself.

// pageHub is a running hub with an admin who uses the page for backups.
type pageHub struct {
	runningHub
	config  Config
	session *http.Cookie
	appKey  string
	// folder is the one of the backups, for the whole process.
	folder *backup.Folder
	// ended is closed once Run has returned, whether it was told to stop or not.
	ended <-chan struct{}
}

// loopbackAddress returns an address with a free port on which the hub can listen again after it has
// stopped. It's a loopback address of this process, so that no other program takes the port meanwhile.
func loopbackAddress(test *testing.T) string {
	test.Helper()
	processID := os.Getpid()
	var listenConfig net.ListenConfig
	listener, listenError := listenConfig.Listen(context.Background(), "tcp", fmt.Sprintf("127.%d.%d.%d:0", 100+processID>>16&63, processID>>8&255, 1+processID&127))
	if listenError != nil {
		test.Fatal(listenError)
	}
	if closeError := listener.Close(); closeError != nil {
		test.Fatal(closeError)
	}
	return listener.Addr().String()
}

// startPageHub starts a new hub whose folder of the backups lies on share, and sets it up.
func startPageHub(test *testing.T, share *slowShare) *pageHub {
	test.Helper()
	config := backupConfig(test)
	config.ListenAddress = loopbackAddress(test)
	hub := &pageHub{config: config}
	hub.start(test, share)
	_, setupCookies, body := sendSetup(test, hub.address, loggedField(test, hub.logs.String(), noUsersMessage, "setup_token"))
	if len(setupCookies) != 1 {
		test.Fatalf("setup answers %s with %d cookies, want one", body, len(setupCookies))
	}
	hub.session, hub.appKey, _ = setUpApp(test, hub.address, setupCookies[0])
	return hub
}

// start starts the hub, which isn't running.
func (hub *pageHub) start(test *testing.T, share *slowShare) {
	test.Helper()
	hub.folder = folderOn(hub.config, share)
	ended := make(chan struct{})
	hub.ended = ended
	hub.runningHub = startHubSignedOut(test, func(ctx context.Context, logger *slog.Logger) error {
		defer close(ended)
		return run(ctx, hub.config, logger, releaseSource{buildVersion: "dev", httpClient: &http.Client{}}, dailyCertificateSchedule(), web.BuiltUI(), hub.folder)
	})
}

// send sends a request in the admin's session, and returns the body of the answer, which must have
// wantStatus.
func (hub *pageHub) send(test *testing.T, method, path, requestBody string, wantStatus int) string {
	test.Helper()
	status, _, body := sendAccountRequest(test, hub.address, method, "/api/v1"+path, requestBody, hub.session)
	if status != wantStatus {
		test.Fatalf("%s %s answers %d %s, want %d; logged\n%s", method, path, status, body, wantStatus, hub.logs.String())
	}
	return body
}

// pageAnswer is what these tests need of the answer of getBackups.
type pageAnswer struct {
	Backups []struct{ Name string }
	Current *struct{ Kind string }

	LastFailure *struct {
		Kind         string
		Reason       string
		RestoredName string
	}
	ReplacedData *struct{ IsLastWorking bool }
}

func (hub *pageHub) backups(test *testing.T) pageAnswer {
	test.Helper()
	var answer pageAnswer
	if decodeError := json.Unmarshal([]byte(hub.send(test, http.MethodGet, "/backups", "", http.StatusOK)), &answer); decodeError != nil {
		test.Fatal(decodeError)
	}
	return answer
}

// backUp makes a backup with the page's button, and returns its name.
func (hub *pageHub) backUp(test *testing.T) string {
	test.Helper()
	hub.send(test, http.MethodPost, "/backups", "", http.StatusAccepted)
	var answer pageAnswer
	waitUntil(test, "the backup has ended", func() bool {
		answer = hub.backups(test)
		return answer.Current == nil
	})
	if answer.LastFailure != nil || len(answer.Backups) == 0 {
		test.Fatalf("after the backup the hub answers %+v, with the failure %+v", answer, answer.LastFailure)
	}
	return answer.Backups[0].Name
}

// orderRestore orders the restore of dataName with the button, with a code of the admin's app.
func (hub *pageHub) orderRestore(test *testing.T, dataName string) {
	test.Helper()
	// The app's code of now was used already, for the setup or for an earlier restore.
	executeOn(test, mainDatabasePath(hub.config.DataDirectory), "UPDATE authenticators SET last_used_step = 0")
	code := accountstest.AuthenticatorCode(test, hub.appKey, time.Now())
	hub.send(test, http.MethodPost, "/backups/restore", fmt.Sprintf(`{"name": %q, "code": %q}`, dataName, code), http.StatusAccepted)
}

// signInStep asks the hub what a tab that isn't signed in asks it. found is false if the hub doesn't
// answer, as while it starts again.
func (hub *pageHub) signInStep(test *testing.T) (answer string, found bool) {
	test.Helper()
	requestContext, cancelRequest := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelRequest()
	request, requestError := http.NewRequestWithContext(requestContext, http.MethodGet, fmt.Sprintf("https://%s/api/v1/session/step", hub.address), http.NoBody)
	if requestError != nil {
		test.Fatal(requestError)
	}
	response, sendError := hubClient.Do(request)
	if sendError != nil {
		return "", false
	}
	content, readError := io.ReadAll(response.Body)
	if closeError := response.Body.Close(); closeError != nil || readError != nil || response.StatusCode == http.StatusServiceUnavailable {
		return "", false
	}
	if response.StatusCode != http.StatusOK {
		test.Errorf("the sign-in page gets %d %s", response.StatusCode, content)
	}
	return string(content), true
}

// waitForRestoredHub waits until the sign-in page says that data was restored, and returns what it says.
// The page keeps asking while the hub starts again.
func (hub *pageHub) waitForRestoredHub(test *testing.T) string {
	test.Helper()
	var answer string
	waitUntil(test, "the sign-in page says that data was restored", func() bool {
		answer, _ = hub.signInStep(test)
		return strings.Contains(answer, "restored")
	})
	return answer
}

// startCount returns how often the hub has started within its process.
func (hub *pageHub) startCount() int {
	return strings.Count(hub.logs.String(), fmt.Sprintf("%q", startedMessage))
}

// watchLock fails the test if the lock on the hub's data is ever free until stopWatching is called, or the
// test ends.
func watchLock(test *testing.T, dataDirectory string) (stopWatching func()) {
	test.Helper()
	lockFile, openError := os.Open(filepath.Join(filepath.Clean(dataDirectory), "hub.lock"))
	if openError != nil {
		test.Fatal(openError)
	}
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			case <-time.After(100 * time.Microsecond):
			}
			if lockError := unix.Flock(int(lockFile.Fd()), unix.LOCK_SH|unix.LOCK_NB); !errors.Is(lockError, unix.EWOULDBLOCK) { //nolint:gosec // G115: a file descriptor fits
				test.Errorf("the lock on the hub's data was free (%v)", lockError)
				return
			}
		}
	}()
	stopWatching = sync.OnceFunc(func() {
		close(stop)
		<-stopped
		if closeError := lockFile.Close(); closeError != nil {
			test.Error(closeError)
		}
	})
	test.Cleanup(stopWatching)
	return stopWatching
}

const (
	setDeveloperMode = `{"developerMode": true}`
	countAppUses     = "SELECT count(*) FROM authenticators WHERE last_used_step >= ?"
)

// AC-13, AC-10: after a restore with the button the hub is back by itself, with the data of the backup and
// without a session. Live connections end. The lock on the data is never free meanwhile, and the restore is
// in both audit logs, as the admin's. The code for it is used up in the restored data too.
func TestRestoreFromThePage(test *testing.T) {
	hub := startPageHub(test, &slowShare{})
	name := hub.backUp(test)
	hub.send(test, http.MethodPatch, "/settings", setDeveloperMode, http.StatusOK)
	liveContext, cancelLive := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancelLive()
	connection := dialLiveAs(liveContext, test, hubClient, hub.address, hub.session.Value)
	stopWatching := watchLock(test, hub.config.DataDirectory)
	codeStep := time.Now().Unix() / 30

	hub.orderRestore(test, name)

	if _, _, readError := connection.Read(liveContext); websocket.CloseStatus(readError) != websocket.StatusGoingAway {
		test.Errorf("the live connection ends with %v, want that the hub goes away", readError)
	}
	createdAt, parseError := time.Parse("elohim-backup-20060102T150405Z-", name[:len("elohim-backup-20060102T150405Z-")])
	if parseError != nil {
		test.Fatal(parseError)
	}
	wantAnswer := fmt.Sprintf(`{"restored":{"dataFrom":%q,"isReplacedData":false}}`, createdAt.Format(time.RFC3339))
	if answer := hub.waitForRestoredHub(test); strings.TrimSpace(answer) != wantAnswer {
		test.Errorf("the sign-in page gets %s, want %s", answer, wantAnswer)
	}
	stopWatching()
	hub.send(test, http.MethodGet, "/session", "", http.StatusUnauthorized)
	if startCount := hub.startCount(); startCount != 2 {
		test.Errorf("the hub has started %d times, want twice", startCount)
	}
	if stopError := hub.stop(); stopError != nil {
		test.Errorf("Run returned %v, want nil", stopError)
	}

	for _, unlogged := range []string{fmt.Sprintf("%q", "admin"), hub.session.Value, hub.appKey} {
		if strings.Contains(hub.logs.String(), unlogged) {
			test.Errorf("the hub's log has %s", unlogged)
		}
	}
	dataDirectory := hub.config.DataDirectory
	replacedDirectory := filepath.Join(dataDirectory, restore.ReplacedDataName)
	const countDeveloperMode = "SELECT count(*) FROM settings WHERE developer_mode = 1"
	if queryNumber(test, mainDatabasePath(dataDirectory), countDeveloperMode) != 0 || queryNumber(test, mainDatabasePath(replacedDirectory), countDeveloperMode) != 1 {
		test.Error("the hub doesn't have the data of the backup, or not its old data among the replaced data")
	}
	if queryNumber(test, mainDatabasePath(dataDirectory), countAppUses, codeStep) != 1 {
		test.Error("the restored data takes the code of the restore once more")
	}
	for _, directory := range []string{dataDirectory, replacedDirectory} {
		entries := restoredEntries(test, directory)
		if len(entries) != 1 || entries[0].ActorType != audit.ActorUser || entries[0].ActorName != "admin" || entries[0].TargetName != name || entries[0].Result != audit.ResultSuccess {
			test.Errorf("the audit log in %s has the restores %+v, want one of %s by admin", filepath.Base(directory), entries, name)
		}
	}
}

// AC-13: the replaced data can be put back with the button, although the folder of the backups is gone, and
// the sign-in page says that it was that data.
func TestRestoreTheReplacedDataFromThePage(test *testing.T) {
	hub := startHubWithReplacedData(test, &slowShare{})
	if removeError := os.RemoveAll(hub.config.BackupDirectory); removeError != nil {
		test.Fatal(removeError)
	}
	if replaced := hub.backups(test).ReplacedData; replaced == nil || replaced.IsLastWorking {
		test.Errorf("the replaced data is %+v, want some that isn't the last that worked", replaced)
	}

	hub.orderRestore(test, restore.ReplacedDataName)

	waitUntil(test, "the hub says that it has the replaced data", func() bool {
		answer, _ := hub.signInStep(test)
		return strings.Contains(answer, `"isReplacedData":true`)
	})
	hub.send(test, http.MethodGet, "/session", "", http.StatusUnauthorized)
}

// AC-4 of m2/upgrade, decision "Replaced data from a newer version": after going back with the
// command, the page says from which version the replaced data is, and doesn't restore it: this
// version couldn't start with it. It doesn't know the snapshots, which only the command restores. No
// code is used up.
func TestThePageRestoresNoDataOfANewerVersion(test *testing.T) {
	share := &slowShare{}
	hub := startPageHub(test, share)
	if stopError := hub.stop(); stopError != nil {
		test.Fatal(stopError)
	}
	if updateError := startVersion(test, hub.config, "v0.9.0", newerMigrations(test, firstNewerSchema), 1); updateError != nil {
		test.Fatal(updateError)
	}
	snapshotName := usableSnapshots(test, hub.config)[0]
	restoreNamed(test, hub.config, snapshotName)
	hub.start(test, share)
	hub.signInAgain(test)
	order := func(dataName string, wantStatus int) string {
		return hub.send(test, http.MethodPost, "/backups/restore", fmt.Sprintf(`{"name": %q, "code": "123456"}`, dataName), wantStatus)
	}

	answer := hub.send(test, http.MethodGet, "/backups", "", http.StatusOK)
	checkContains(test, answer, `"hubVersion":"v0.9.0"`, `"problem":"newerVersion"`)
	checkContains(test, order(restore.ReplacedDataName, http.StatusConflict),
		"The data is from version v0.9.0 of the hub, which is newer, and this version can't use it. The command elohim-hub restore can restore it, for that version to start with.")
	checkContains(test, order(snapshotName, http.StatusNotFound), "The hub has no data with this name to restore.")
	if count := hub.startCount(); count != 1 {
		test.Errorf("the hub has started %d times, want once", count)
	}
}

// AC-1 of m2/upgrade: a hub that has gone back to its version uses the metric history of the newer one, with
// a warning. Its backup has that history, and the same hub restores it.
func TestRestoreANewerHistoryFromThePage(test *testing.T) {
	hub := startPageHub(test, &slowShare{})
	if stopError := hub.stop(); stopError != nil {
		test.Fatal(stopError)
	}
	metricsPath := metricsDatabasePath(hub.config.DataDirectory)
	storeSampleAt(test, metricsPath, time.Now())
	pool, openError := database.Open(context.Background(), metricsPath)
	if openError != nil {
		test.Fatal(openError)
	}
	_, migrateError := database.MigrateMetrics(context.Background(), pool, databasetest.NewerMetricsMigrations(test, database.MetricsMigrations()), slog.New(slog.DiscardHandler))
	if closeError := pool.Close(); migrateError != nil || closeError != nil {
		test.Fatal(errors.Join(migrateError, closeError))
	}
	hub.start(test, &slowShare{})
	name := hub.backUp(test)
	executeOn(test, metricsPath, "DELETE FROM samples")

	hub.orderRestore(test, name)

	hub.waitForRestoredHub(test)
	if stopError := hub.stop(); stopError != nil {
		test.Errorf("Run returned %v, want nil", stopError)
	}
	if warningCount := strings.Count(hub.logs.String(), "the metrics database has a newer schema than this hub knows"); warningCount != 2 {
		test.Errorf("the hub warns %d times about the newer history, want at each of its 2 starts; logged\n%s", warningCount, hub.logs.String())
	}
	if sampleCount := queryNumber(test, metricsPath, "SELECT count(*) FROM samples WHERE quality = 'measured'"); sampleCount != 1 {
		test.Errorf("the restored history has %d samples, want the 1 of the backup", sampleCount)
	}
	if setAside := globAll(test, filepath.Join(hub.config.DataDirectory, "metrics-set-aside-*")); len(setAside) != 0 {
		test.Errorf("the hub has set %v aside", setAside)
	}
}

// startHubWithReplacedData starts a hub with data that a restore has replaced, and signs its admin in.
func startHubWithReplacedData(test *testing.T, share *slowShare) *pageHub {
	test.Helper()
	hub := startPageHub(test, share)
	if stopError := hub.stop(); stopError != nil {
		test.Fatal(stopError)
	}
	backUp(test, hub.config).restoreInto(test, hub.config, restore.Order{})
	hub.start(test, share)
	hub.waitForRestoredHub(test)
	hub.signInAgain(test)
	return hub
}

// Decision "Copies of a backup that was given up": the replaced data is restored while the write of such a
// backup still waits for the share. The restart deletes the copies that this one reads. Once the share
// answers, neither a backup nor a partial file is left of it, and the hub can make another.
func TestARestoreWhileABackupThatWasGivenUpHangs(test *testing.T) {
	share := &slowShare{answers: make(chan struct{})}
	hub := startHubWithReplacedData(test, share)
	answerAgain := sync.OnceFunc(func() { close(share.answers) })
	defer answerAgain()
	keyVault := openKey(test, hub.config.MasterKeyFile)
	makeBackup := func(ctx context.Context, version string) error {
		_, backupError := hub.folder.Backup(ctx, backup.Config{
			DataDirectory: hub.config.DataDirectory, KeyVault: keyVault, HubVersion: version, Now: time.Now,
		}, true)
		return backupError
	}
	countBefore := share.operationCount.Load()
	if backupError := makeBackup(context.Background(), "v0.1.1"); backupError != nil {
		test.Fatal(backupError)
	}
	names := folderNames(test, hub.config.BackupDirectory)
	countAfter := share.operationCount.Load()
	// In the middle of the next one. It's given up when it's told to stop, and not only after a minute.
	share.hangsFrom.Store(countAfter + (countAfter-countBefore)/2)
	backupContext, giveUp := context.WithCancel(context.Background())
	defer giveUp()
	backupErrors := make(chan error, 1)
	go func() { backupErrors <- makeBackup(backupContext, "v0.1.2") }()
	waitUntil(test, "the backup hangs", func() bool { return share.operationCount.Load() >= share.hangsFrom.Load() })
	giveUp()
	if backupError := waitFor(test, backupErrors, "the backup to be given up"); backupError == nil {
		test.Fatal("the backup has worked while the share hangs")
	}
	partialPaths := globAll(test, filepath.Join(hub.config.BackupDirectory, "*.partial"))
	copiesPattern := filepath.Join(hub.config.DataDirectory, "elohim-backup-*.copies")
	if copiedPaths := globAll(test, filepath.Join(copiesPattern, "*.db")); len(partialPaths) != 1 || len(copiedPaths) == 0 {
		test.Fatalf("the backup that hangs has the files %q and the copies %q, want both", partialPaths, copiedPaths)
	}

	hub.orderRestore(test, restore.ReplacedDataName)
	waitUntil(test, "the hub says that it has the replaced data", func() bool {
		answer, _ := hub.signInStep(test) // the second result is whether the hub answers
		return strings.Contains(answer, `"isReplacedData":true`)
	})

	if copiedPaths := globAll(test, filepath.Join(copiesPattern, "*.db")); len(copiedPaths) != 0 {
		test.Errorf("after the restart the copies %q are still there", copiedPaths)
	}
	answerAgain()
	waitUntil(test, "the backup that was given up has ended", func() bool {
		view, lookError := hub.folder.Look(context.Background())
		if lookError != nil {
			test.Fatal(lookError)
		}
		return !view.IsStuck
	})
	if copiesFolders := globAll(test, copiesPattern); len(copiesFolders) != 0 {
		test.Errorf("the data folder still has %q", copiesFolders)
	}
	if left := folderNames(test, hub.config.BackupDirectory); !slices.Equal(left, names) {
		test.Errorf("the folder of the backups has %q, want %q", left, names)
	}
	hub.signInAgain(test)
	hub.backUp(test)
	if stopError := hub.stop(); stopError != nil {
		test.Errorf("Run returned %v, want nil", stopError)
	}
}

// globAll returns the paths that match pattern.
func globAll(test *testing.T, pattern string) []string {
	test.Helper()
	paths, patternError := filepath.Glob(pattern)
	if patternError != nil {
		test.Fatal(patternError)
	}
	return paths
}

// signInAgain gives the admin a new session after a restore.
func (hub *pageHub) signInAgain(test *testing.T) {
	test.Helper()
	executeOn(test, mainDatabasePath(hub.config.DataDirectory), "UPDATE authenticators SET last_used_step = 0")
	signInBody := `{"username": "admin", "password": "correct horse battery"}`
	status, stepCookies, body := sendAccountRequest(test, hub.address, http.MethodPost, "/api/v1/session", signInBody, nil)
	if status != http.StatusOK || len(stepCookies) != 1 {
		test.Fatalf("the password answers %d %s", status, body)
	}
	codeBody := fmt.Sprintf(`{"code": %q}`, accountstest.AuthenticatorCode(test, hub.appKey, time.Now()))
	status, cookies, body := sendAccountRequest(test, hub.address, http.MethodPost, "/api/v1/session/step/code", codeBody, stepCookies[0])
	if status != http.StatusCreated || len(cookies) != 1 {
		test.Fatalf("the code answers %d %s", status, body)
	}
	hub.session = cookies[0]
}

// AC-13: if the data can't be swapped after the hub has stopped for it, the hub is back by itself with the
// data that it had. The sessions go on, the page says why it failed, and the audit log has that too.
func TestARestoreThatFailsAfterTheStop(test *testing.T) {
	hub := startPageHub(test, &slowShare{})
	name := hub.backUp(test)
	hub.send(test, http.MethodPatch, "/settings", setDeveloperMode, http.StatusOK)
	// As if a command were working with the databases.
	unlock, lockError := restore.LockForCommand(context.Background(), hub.config.DataDirectory)
	if lockError != nil {
		test.Fatal(lockError)
	}
	unlock = sync.OnceFunc(unlock)
	defer unlock()
	hub.orderRestore(test, name)
	waitUntil(test, "the hub has started again", func() bool { return hub.startCount() == 2 })
	unlock()

	answer := hub.backups(test)
	const wantReason = "another elohim-hub command is working with the hub's databases"
	if failure := answer.LastFailure; failure == nil || failure.Kind != "restore" || failure.RestoredName != name || !strings.Contains(failure.Reason, wantReason) {
		test.Errorf("the page gets the failure %+v, want why the restore failed", failure)
	}
	if answer.Current != nil || answer.ReplacedData != nil {
		test.Errorf("the page gets %+v, want nothing that runs and no replaced data", answer)
	}
	if settings := hub.send(test, http.MethodGet, "/settings", "", http.StatusOK); !strings.Contains(settings, `"developerMode":true`) {
		test.Errorf("the settings are %s, want those from before", settings)
	}
	if step, _ := hub.signInStep(test); strings.TrimSpace(step) != `{}` {
		test.Errorf("the sign-in page gets %s, want nothing of a restore", step)
	}
	if stopError := hub.stop(); stopError != nil {
		test.Errorf("Run returned %v, want nil", stopError)
	}
	entries := restoredEntries(test, hub.config.DataDirectory)
	if len(entries) != 2 || entries[0].Result != audit.ResultSuccess || entries[1].Result != audit.ResultFailure || entries[1].ActorName != "admin" || entries[1].TargetName != name {
		test.Errorf("audited are %+v, want the restore and its failure, both of admin", entries)
	}
	checkNothingLeft(test, hub.config.DataDirectory)
}

// checkNothingLeft fails the test if a restore that didn't take place has left something.
func checkNothingLeft(test *testing.T, dataDirectory string) {
	test.Helper()
	for _, name := range folderNames(test, dataDirectory) {
		for _, prefix := range []string{"restored-data-", "set-aside-data-", "unfinished-restore", "restore-awaiting", "replaced-data"} {
			if strings.HasPrefix(name, prefix) {
				test.Errorf("the data folder still has %s", name)
			}
		}
	}
}

// AC-11: a swap that is interrupted after it has begun to count isn't a failed restore: the next start
// finishes it, also if that is one of another process.
func TestARestoreThatIsInterruptedInTheMiddle(test *testing.T) {
	if os.Geteuid() == 0 {
		test.Skip("root can move a folder that it can't write to")
	}
	hub := startPageHub(test, &slowShare{})
	name := hub.backUp(test)
	hub.send(test, http.MethodPatch, "/settings", setDeveloperMode, http.StatusOK)
	// Nobody but root can move it then, which only shows after the other files were moved.
	snapshots := snapshotDirectory(hub.config.DataDirectory)
	if createError := errors.Join(os.MkdirAll(snapshots, 0o700), os.Chmod(snapshots, 0o500)); createError != nil { //nolint:gosec // G302: a folder
		test.Fatal(createError)
	}
	hub.orderRestore(test, name)
	waitFor(test, hub.ended, "the end of the hub, which can't finish the restore")
	if !strings.Contains(hub.logs.String(), "the restore was interrupted after it had begun to count") {
		test.Errorf("the hub doesn't log that the restore isn't finished:\n%s", hub.logs.String())
	}
	if stopError := hub.stop(); stopError == nil {
		test.Error("the hub has started with a part of the restored data")
	}
	if strings.Contains(hub.logs.String(), "the restore failed") {
		test.Error("the hub says that the restore failed")
	}
	if modeError := os.Chmod(snapshots, 0o700); modeError != nil { //nolint:gosec // G302: a folder
		test.Fatal(modeError)
	}
	hub.start(test, &slowShare{})
	hub.waitForRestoredHub(test)
	if stopError := hub.stop(); stopError != nil {
		test.Errorf("Run returned %v, want nil", stopError)
	}
	if entries := restoredEntries(test, hub.config.DataDirectory); len(entries) != 1 || entries[0].Result != audit.ResultSuccess {
		test.Errorf("audited are %+v, want one restore", entries)
	}
}

// AC-5, decision "A share that hangs never holds up the hub": the hub stops within seconds while it reads a
// backup from a share that hangs. It keeps its data, and the audit log says that the restore failed.
func TestStoppingTheHubDuringARestore(test *testing.T) {
	share := &slowShare{answers: make(chan struct{})}
	hub := startPageHub(test, share)
	name := hub.backUp(test)
	defer close(share.answers)
	// Before the reading comes as much as this, twice at most. It's let through, so the reading hangs.
	folder := folderOn(hub.config, share)
	countBefore := share.operationCount.Load()
	if _, inspectError := folder.Inspect(context.Background(), name); inspectError != nil {
		test.Fatal(inspectError)
	}
	orderSize := share.operationCount.Load() - countBefore
	if stopError := hub.stop(); stopError != nil {
		test.Fatal(stopError)
	}
	hangingShare := &slowShare{answers: share.answers}
	hub.start(test, hangingShare)
	hub.backups(test)
	hangingShare.hangsFrom.Store(hangingShare.operationCount.Load() + 2*orderSize)
	hub.orderRestore(test, name)
	waitUntil(test, "the reading hangs", func() bool { return hangingShare.operationCount.Load() >= hangingShare.hangsFrom.Load() })

	stoppedAt := time.Now()
	if stopError := hub.stop(); stopError != nil {
		test.Errorf("Run returned %v, want nil", stopError)
	}
	// It takes at most a few seconds. The rest is for a busy machine.
	if duration := time.Since(stoppedAt); duration > 12*time.Second {
		test.Errorf("the hub took %s to stop", duration)
	}
	entries := restoredEntries(test, hub.config.DataDirectory)
	if len(entries) != 1 || entries[0].Result != audit.ResultFailure || !strings.HasPrefix(fmt.Sprint(entries[0].Details["reason"]), "the hub was stopped") {
		test.Errorf("audited are %+v, want a restore that failed because the hub was stopped", entries)
	}
}

// AC-11: at whatever moment the hub is told to stop during a restore, Run ends without an error, and the next
// start has either all of the old data or all of the restored data. The audit log says which.
func TestStoppingTheHubAtAnyMomentOfARestore(test *testing.T) {
	restoredCount := 0
	const stopCount = 12
	for stopIndex := range stopCount {
		hub := startPageHub(test, &slowShare{})
		name := hub.backUp(test)
		hub.send(test, http.MethodPatch, "/settings", setDeveloperMode, http.StatusOK)
		hub.orderRestore(test, name)
		// Shorter steps at the start, where the most happens.
		stopsAfter := time.Duration(stopIndex*stopIndex) * time.Millisecond
		time.Sleep(stopsAfter)
		if stopError := hub.stop(); stopError != nil {
			test.Errorf("stopped after %s, Run returned %v, want nil", stopsAfter, stopError)
		}

		hub.start(test, &slowShare{})
		if stopError := hub.stop(); stopError != nil {
			test.Fatal(stopError)
		}
		isRestored := queryNumber(test, mainDatabasePath(hub.config.DataDirectory), "SELECT developer_mode FROM settings") == 0
		storedCount := queryNumber(test, mainDatabasePath(hub.config.DataDirectory), "SELECT count(*) FROM last_restore")
		entries := restoredEntries(test, hub.config.DataDirectory)
		if len(entries) == 0 {
			test.Fatal("nothing is audited about the restore")
		}
		wantResult := audit.ResultFailure
		if isRestored {
			wantResult = audit.ResultSuccess
			restoredCount++
		} else {
			checkNothingLeft(test, hub.config.DataDirectory)
		}
		if last := entries[len(entries)-1]; last.Result != wantResult || (storedCount == 1) != isRestored {
			test.Errorf("stopped after %s, the data is restored: %t, with %d restores stored, and audited last is %+v", stopsAfter, isRestored, storedCount, last)
		}
	}
	test.Logf("the hub had the restored data after %d of %d stops", restoredCount, stopCount)
}

// Decision "The restart": a request that is still being sent when the hub stops for a restore is cut off once
// the drain is over. It neither holds up the restart nor changes the restored data.
func TestARequestThatIsStillRunning(test *testing.T) {
	hub := startPageHub(test, &slowShare{})
	name := hub.backUp(test)
	dialer := &tls.Dialer{NetDialer: &net.Dialer{Control: refuseOtherMachines}, Config: uncheckedTLSConfig.Clone()}
	connection, dialError := dialer.DialContext(context.Background(), "tcp", hub.address)
	if dialError != nil {
		test.Fatal(dialError)
	}
	defer func() { _ = connection.Close() }() // the hub has closed it
	// The body is complete but for its last byte.
	_, writeError := fmt.Fprintf(connection, "PATCH /api/v1/settings HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\nCookie: %s=%s\r\nContent-Length: %d\r\n\r\n%s",
		hub.address, hub.session.Name, hub.session.Value, len(setDeveloperMode), setDeveloperMode[:len(setDeveloperMode)-1])
	if writeError != nil {
		test.Fatal(writeError)
	}
	orderedAt := time.Now()
	hub.orderRestore(test, name)
	hub.waitForRestoredHub(test)
	if duration := time.Since(orderedAt); duration > 2*drainTimeout {
		test.Errorf("the restart took %s", duration)
	}
	_, _ = connection.Write([]byte("}")) // fails, or is lost
	statusLine, readError := bufio.NewReader(connection).ReadString('\n')
	if readError == nil || strings.Contains(statusLine, "200") {
		test.Errorf("the request was answered with %q, want that the connection ends", statusLine)
	}
	if stopError := hub.stop(); stopError != nil {
		test.Errorf("Run returned %v, want nil", stopError)
	}
	if queryNumber(test, mainDatabasePath(hub.config.DataDirectory), "SELECT developer_mode FROM settings") != 0 {
		test.Error("the request has changed the restored data")
	}
}

// Decision "The restart": if a request doesn't end at all, the hub doesn't swap the data below it. It comes
// back with the old data and says why.
func TestNoSwapWhileARequestRuns(test *testing.T) {
	hub := newRestoredHub(test)
	hubData, openError := restore.Open(context.Background(), restore.Config{
		DataDirectory: hub.config.DataDirectory, MasterKeyFile: hub.config.MasterKeyFile, HubVersion: "v0.1.0", Now: time.Now,
	})
	if openError != nil {
		test.Fatal(openError)
	}
	defer func() {
		if closeError := hubData.Close(); closeError != nil {
			test.Error(closeError)
		}
	}()
	source, readError := hubData.ReadBackup(context.Background(), hub.folder, hub.backup.Name, hub.keyVault)
	if readError != nil {
		test.Fatal(readError)
	}
	process := &hubProcess{config: hub.config, logger: slog.New(slog.DiscardHandler), hubData: hubData}
	ready := &backupruns.ReadyRestore{
		Run: backupruns.Run{Kind: backupruns.KindRestore, StartedAt: time.Now(), DataName: hub.backup.Name}, Source: source,
		Order: restore.Order{Caller: &audit.Caller{UserID: "id-of-maple", Username: "maple", SessionID: "session-of-maple"}},
	}
	// Also if the hub is told to stop at the same time.
	stoppedContext, stopHub := context.WithCancel(context.Background())
	stopHub()

	failure := process.putInPlace(stoppedContext, ready, errRequestsRunning)

	if failure == nil || !errors.Is(failure.Cause, errRequestsRunning) || failure.Run != ready.Run {
		test.Errorf("the failure is %+v, want that a request runs", failure)
	}
	if exists(test, filepath.Join(hub.config.DataDirectory, restore.ReplacedDataName)) {
		test.Error("the data was swapped")
	}
	if entries := restoredEntries(test, hub.config.DataDirectory); len(entries) != 1 || entries[0].Result != audit.ResultFailure || entries[0].ActorName != "maple" {
		test.Errorf("audited are %+v, want the failed restore", entries)
	}
}
