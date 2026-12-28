package httpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"elohim/internal/hub/accounts/accountstest"
	"elohim/internal/hub/audit"
	"elohim/internal/hub/backup"
	"elohim/internal/hub/backupruns"
	"elohim/internal/hub/restore"
	"elohim/internal/hub/vault"
)

// Tests for spec m2/backup, ACs 5, 6, 12 and 13; AC numbers refer to it. internal/hub/backupruns has
// those of what runs, and internal/hub those of a whole restore.

const (
	backupsPath      = "/api/v1/backups"
	restorePath      = "/api/v1/backups/restore"
	replacedDataPath = "/api/v1/backups/replaced-data"

	createBackupRoute = "POST /api/v1/backups"
	// testBackupName is the name of the backup that the API makes at its first time, and the one
	// that the tests make up.
	testBackupName = "elohim-backup-20261217T093000Z-v0.1.0.tar"
)

func restoreBody(dataName, code string) string {
	return fmt.Sprintf(`{"name": %q, "code": %q}`, dataName, code)
}

// backupHub is what the operations for backups have of the hub.
type backupHub struct {
	runner          *backupruns.Runner
	config          backupruns.Config
	backupDirectory string
	// stopCount is how often a restore has had the hub stop.
	stopCount *atomic.Int64
}

// newBackupHub returns a hub over the API's databases, with an empty folder for its backups and with
// data that a restore has replaced.
func newBackupHub(test *testing.T, api *machineAPI, keyVault *vault.Vault) backupHub {
	test.Helper()
	now := func() time.Time { return api.current }
	hubData, openError := restore.Open(context.Background(), restore.Config{
		DataDirectory: api.dataDirectory, MasterKeyFile: filepath.Join(api.dataDirectory, "master.key"), HubVersion: "v0.1.0", Now: now,
	})
	if openError != nil {
		test.Fatal(openError)
	}
	test.Cleanup(func() {
		if closeError := hubData.Close(); closeError != nil {
			test.Error(closeError)
		}
	})
	hub := backupHub{backupDirectory: test.TempDir(), stopCount: &atomic.Int64{}}
	hub.config = backupruns.Config{
		Folder: backup.NewFolder(backup.FolderConfig{
			Path: hub.backupDirectory, DataDirectory: api.dataDirectory, MountTable: "/proc/self/mountinfo", BlockDevices: "/sys/dev/block", BeforeOperation: func() {},
		}),
		Data: hubData, DataDirectory: api.dataDirectory, InContainer: true, MainDatabase: api.mainDatabase, KeyVault: keyVault,
		Settings: api.operations.settings, AuditLog: api.auditLog, HubVersion: "v0.1.0", StopHub: func() { hub.stopCount.Add(1) }, Now: now, Logger: slog.New(slog.DiscardHandler),
	}
	hub.runner = backupruns.NewRunner(context.Background(), hub.config)
	test.Cleanup(func() { hub.runner.Stop() })
	hub.addReplacedData(test, fmt.Sprintf(`{"replacedAt": "2026-12-10T18:40:00Z", "hubVersion": "v0.0.9", "masterKeyId": %q, "wasLastWorking": false}`, keyVault.MasterKeyID()))
	return hub
}

// addReplacedData gives the hub data that a restore has replaced, with this note beside it, in the place
// of what it has.
func (hub backupHub) addReplacedData(test *testing.T, note string) {
	test.Helper()
	folder := filepath.Join(hub.config.DataDirectory, restore.ReplacedDataName)
	writeError := errors.Join(os.RemoveAll(folder), os.Mkdir(folder, 0o700), os.WriteFile(filepath.Join(folder, "elohim.db"), make([]byte, 1000), 0o600),
		os.WriteFile(filepath.Join(folder, "replaced.json"), []byte(note), 0o600))
	if writeError != nil {
		test.Fatal(writeError)
	}
}

// waitUntilIdle waits until no backup and no restore runs.
func (hub backupHub) waitUntilIdle(test *testing.T) {
	test.Helper()
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		status, statusError := hub.runner.Status(context.Background())
		if statusError != nil {
			test.Fatal(statusError)
		}
		if status.Current == nil {
			return
		}
		if time.Now().After(deadline) {
			test.Fatal("something still runs after 30 seconds")
		}
	}
}

// backupAdmin is an admin with a session and an authenticator app.
type backupAdmin struct {
	api          wholeAPI
	sessionToken string
	appKey       string
}

// newBackupAdmin returns the admin of a new API.
func newBackupAdmin(test *testing.T) backupAdmin {
	test.Helper()
	api := newWholeAPI(test)
	setupToken, issueError := api.accountStore.IssueSetupToken(context.Background())
	if issueError != nil {
		test.Fatal(issueError)
	}
	signInToken := cookieValue(test, api.serveSignedOut(http.MethodPost, setupPath, setupBody(setupToken, "Admin", fixturePassword), ""), signInCookieName)
	admin := backupAdmin{api: api, appKey: decodeResponse[AuthenticatorSetup](test, api.serveSignedOut(http.MethodGet, signInSetupPath, "", signInToken)).Key}
	response := api.serveSignedOut(http.MethodPost, signInSetupCodePath, codeBody(admin.currentCode(test)), signInToken)
	admin.sessionToken = cookieValue(test, response, sessionCookieName)
	api.current = api.current.Add(time.Minute)
	return admin
}

// currentCode is the code that the admin's app shows now.
func (admin backupAdmin) currentCode(test *testing.T) string {
	test.Helper()
	return accountstest.AuthenticatorCode(test, admin.appKey, admin.api.current)
}

func (admin backupAdmin) send(method, path, body string) *httptest.ResponseRecorder {
	response, _ := admin.api.serveWatched(method, path, body, admin.sessionToken)
	return response
}

// backups returns the answer of getBackups.
func (admin backupAdmin) backups(test *testing.T) Backups {
	test.Helper()
	response := admin.send(http.MethodGet, backupsPath, "")
	if response.Code != http.StatusOK {
		test.Fatalf("GET %s answers %d %s", backupsPath, response.Code, response.Body)
	}
	return decodeResponse[Backups](test, response)
}

// checkRefused checks that a request is refused with this status, and with all of wantTexts in the
// problem.
func (admin backupAdmin) checkRefused(test *testing.T, method, path, body string, wantStatus int, wantTexts ...string) {
	test.Helper()
	response := admin.send(method, path, body)
	checkProblem(test, response, wantStatus)
	for _, wantText := range wantTexts {
		if !strings.Contains(response.Body.String(), wantText) {
			test.Errorf("%s %s with %s answers %s, want %q in it", method, path, body, response.Body, wantText)
		}
	}
}

// AC-12: the page's button makes a backup, which is then in the list with all that the page shows.
// The answer has the folder, the size of the metric history and the replaced data too.
func TestABackupFromThePage(test *testing.T) {
	admin := newBackupAdmin(test)
	before := admin.backups(test)
	if before.Backups == nil || len(before.Backups) != 0 || before.UnreadableFiles == nil || before.LastBackupAt != nil || before.Current != nil || before.LastFailure != nil {
		test.Errorf("before the backup the answer is %+v, want empty lists and nothing else of a backup", before)
	}
	if !before.IsHubInContainer || before.HubUserId != os.Geteuid() || before.MetricHistorySize <= 0 || before.Folder.State != Writable || before.Folder.FreeSize == nil {
		test.Errorf("before the backup the answer is %+v, want a folder that can be written to", before)
	}
	wantReplaced := ReplacedData{ReplacedAt: time.Date(2026, 12, 10, 18, 40, 0, 0, time.UTC), HubVersion: "v0.0.9"}
	if replaced := before.ReplacedData; replaced == nil || replaced.Size < 1000 {
		test.Errorf("the replaced data is %+v, want one of at least 1000 bytes", replaced)
	} else if wantReplaced.Size = replaced.Size; *replaced != wantReplaced {
		test.Errorf("the replaced data is %+v, want %+v", *replaced, wantReplaced)
	}

	if response := admin.send(http.MethodPost, backupsPath, ""); response.Code != http.StatusAccepted || response.Body.Len() != 0 {
		test.Fatalf("POST %s answers %d %s, want 202", backupsPath, response.Code, response.Body)
	}
	admin.api.waitUntilIdle(test)
	after := admin.backups(test)
	if len(after.Backups) != 1 || after.LastBackupAt == nil || !after.LastBackupAt.Equal(admin.api.current) {
		test.Fatalf("after the backup the answer is %+v, want the backup", after)
	}
	want := Backup{Name: "elohim-backup-20261217T093100Z-v0.1.0.tar", CreatedAt: admin.api.current, HubVersion: "v0.1.0", Size: after.Backups[0].Size, MetricHistory: Included}
	if after.Backups[0] != want || want.Size <= 0 {
		test.Errorf("the backup is %+v, want %+v", after.Backups[0], want)
	}
	// It would replace the one of the same second.
	if response := admin.send(http.MethodPost, backupsPath, ""); response.Code != http.StatusAccepted {
		test.Fatalf("another backup answers %d %s, want 202", response.Code, response.Body)
	}
	admin.api.waitUntilIdle(test)
	if failure := admin.backups(test).LastFailure; failure == nil || failure.Kind != BackupRunKindBackup || failure.Reason == "" || !failure.FailedAt.Equal(admin.api.current) {
		test.Errorf("the failure of the second backup is %+v, want its reason and time", failure)
	}
}

// AC-12: a wrong, a used or a recovery code, and a body that isn't one, are refused as on the
// account page, and so is what can't be restored. A right code begins the restore, and works once.
func TestARestoreFromThePageNeedsACode(test *testing.T) {
	admin := newBackupAdmin(test)
	if response := admin.send(http.MethodPost, backupsPath, ""); response.Code != http.StatusAccepted {
		test.Fatalf("POST %s answers %d %s, want 202", backupsPath, response.Code, response.Body)
	}
	admin.api.waitUntilIdle(test)
	backupName := admin.backups(test).Backups[0].Name
	code := admin.currentCode(test)
	wrongCode := accountstest.WrongAuthenticatorCode(test, admin.appKey, admin.api.current)
	for _, body := range []string{
		`{}`, `[]`, restoreBody(backupName, ""), restoreBody(backupName, "12345"), restoreBody(backupName, wrongRecoveryCode), fmt.Sprintf(`{"name": 1, "code": %q}`, code),
		fmt.Sprintf(`{"name": %q, "recoveryCode": %q}`, backupName, wrongRecoveryCode), fmt.Sprintf(`{"name": %q, "code": %q, "code": %q}`, backupName, code, code),
	} {
		admin.checkRefused(test, http.MethodPost, restorePath, body, http.StatusBadRequest)
	}
	admin.checkRefused(test, http.MethodPost, restorePath, restoreBody(backupName, wrongRecoveryCode), http.StatusBadRequest, "/code", "Must be 6 digits.")
	for _, dataName := range []string{"", "../master.key", testBackupName, strings.Repeat("~", 1000)} {
		admin.checkRefused(test, http.MethodPost, restorePath, restoreBody(dataName, code), http.StatusNotFound, "no data with this name")
	}
	// None of these counted, or the fifth wrong code wouldn't be the first to make them wait.
	for range 4 {
		admin.checkRefused(test, http.MethodPost, restorePath, restoreBody(backupName, wrongCode), http.StatusBadRequest, "/code", wrongCodeDetail)
	}
	if response := admin.send(http.MethodPost, restorePath, restoreBody(backupName, code)); response.Code != http.StatusAccepted || response.Body.Len() != 0 {
		test.Fatalf("a right code answers %d %s, want 202", response.Code, response.Body)
	}
	for admin.api.stopCount.Load() == 0 && admin.backups(test).LastFailure == nil {
		time.Sleep(5 * time.Millisecond)
	}
	answer := admin.backups(test)
	if current := answer.Current; current == nil || current.Kind != BackupRunKindRestore || current.RestoredName == nil || *current.RestoredName != backupName {
		test.Errorf("during the restore the answer has %+v and the failure %+v, want the restore with its name", current, answer.LastFailure)
	}
	admin.checkRefused(test, http.MethodPost, restorePath, restoreBody(backupName, code), http.StatusConflict, busyDetail)
	admin.checkRefused(test, http.MethodPost, backupsPath, "", http.StatusConflict, busyDetail)
	admin.checkRefused(test, http.MethodDelete, replacedDataPath, "", http.StatusConflict, busyDetail)
	wrongCount := 0
	for _, record := range admin.api.auditRecords(test) {
		if record.Action == "backup.restore_refused" {
			wrongCount++
			if record.Result != audit.ResultFailure || record.TargetName != backupName || record.ActorName != "Admin" {
				test.Errorf("a wrong code is audited as %+v", record)
			}
		}
	}
	if wrongCount != 4 {
		test.Errorf("%d wrong codes are audited, want 4", wrongCount)
	}
}

// AC-12: the fifth wrong code in a row makes the user wait, with the same answer as on the account page.
func TestWrongCodesForARestoreMakeTheUserWait(test *testing.T) {
	admin := newBackupAdmin(test)
	wrongBody := restoreBody(restore.ReplacedDataName, accountstest.WrongAuthenticatorCode(test, admin.appKey, admin.api.current))
	for range 5 {
		admin.checkRefused(test, http.MethodPost, restorePath, wrongBody, http.StatusBadRequest)
	}
	response := admin.send(http.MethodPost, restorePath, restoreBody(restore.ReplacedDataName, admin.currentCode(test)))
	if response.Code != http.StatusTooManyRequests || response.Header().Get("Retry-After") != "60" {
		test.Errorf("after five wrong codes a right one answers %d, Retry-After %q, want 429 and 60", response.Code, response.Header().Get("Retry-After"))
	}
	if admin.api.stopCount.Load() != 0 {
		test.Error("the hub was to stop for a restore without a right code")
	}
}

// AC-5, AC-12: what the state of the folder or of the replaced data doesn't allow is a 409 that says
// why, and names no path.
func TestWhatCannotBeRestoredOrBackedUp(test *testing.T) {
	admin := newBackupAdmin(test)
	refuse := func(method, path, body string, wantTexts ...string) {
		test.Helper()
		response := admin.send(method, path, body)
		checkProblem(test, response, http.StatusConflict)
		if text := response.Body.String(); strings.Contains(text, admin.api.backupDirectory) || strings.Contains(text, admin.api.dataDirectory) {
			test.Errorf("%s %s answers %s, which has a path", method, path, text)
		}
		admin.checkRefused(test, method, path, body, http.StatusConflict, wantTexts...)
	}
	restoreReplaced := restoreBody(restore.ReplacedDataName, admin.currentCode(test))
	admin.api.addReplacedData(test, `{"replacedAt": "2026-12-10T18:40:00Z", "hubVersion": "v0.0.9", "masterKeyId": "", "wasLastWorking": "yes"}`)
	refuse(http.MethodPost, restorePath, restoreReplaced, "The replaced data in the folder replaced-data can be neither restored nor deleted")
	refuse(http.MethodDelete, replacedDataPath, "", "delete this folder in the data folder by hand")
	if answer := admin.backups(test); answer.ReplacedData != nil || answer.ReplacedDataProblem == nil || !strings.Contains(*answer.ReplacedDataProblem, "damaged") {
		test.Errorf("the answer has the replaced data %+v and the problem %v, want only the problem", answer.ReplacedData, answer.ReplacedDataProblem)
	}
	admin.api.addReplacedData(test, `{"replacedAt": "2026-12-10T18:40:00Z", "hubVersion": "v0.0.9", "masterKeyId": "0123456789abcdef", "wasLastWorking": false}`)
	if replaced := admin.backups(test).ReplacedData; replaced == nil || replaced.Problem == nil || *replaced.Problem != ReplacedDataProblemOtherMasterKey ||
		replaced.MasterKeyId == nil || *replaced.MasterKeyId != "0123456789abcdef" {
		test.Errorf("before the restore the answer has the replaced data %+v, want that it needs another key", replaced)
	}
	refuse(http.MethodPost, restorePath, restoreReplaced, "0123456789abcdef", "The command elohim-hub restore can restore it: it asks for that key.")
	if removeError := errors.Join(os.RemoveAll(filepath.Join(admin.api.dataDirectory, restore.ReplacedDataName)), os.RemoveAll(admin.api.backupDirectory)); removeError != nil {
		test.Fatal(removeError)
	}
	refuse(http.MethodPost, backupsPath, "", "The folder of the backups can't be used")
	refuse(http.MethodPost, restorePath, restoreBody(testBackupName, admin.currentCode(test)), "The folder of the backups can't be used")
	admin.checkRefused(test, http.MethodDelete, replacedDataPath, "", http.StatusNotFound, "There is no replaced data.")
	admin.checkRefused(test, http.MethodPost, restorePath, restoreReplaced, http.StatusNotFound)
	if answer := admin.backups(test); answer.Folder != (BackupFolder{State: Missing}) || answer.ReplacedData != nil || answer.ReplacedDataProblem != nil {
		test.Errorf("without folder and replaced data the answer is %+v", answer)
	}
}

// AC-12: everything that the page shows is in the answer.
func TestTheAnswerHasTheWholeStatus(test *testing.T) {
	createdAt := time.Date(2026, 12, 17, 9, 30, 0, 0, time.UTC)
	const masterKeyID = "0123456789abcdef"
	manifest := backup.Manifest{FormatVersion: 1, HubVersion: "v0.1.0", CreatedAt: createdAt, MasterKeyID: masterKeyID, Databases: []backup.Database{{Name: "elohim.db", Size: 1, SchemaVersion: 1}}}
	run := backupruns.Run{Kind: backupruns.KindRestore, StartedAt: createdAt.Add(time.Hour), DataName: restore.ReplacedDataName}
	status := backupruns.Status{
		InContainer: true, MasterKeyID: masterKeyID, HistorySize: 4096,
		Folder: backup.View{
			State: backup.StateUsable, IsListingOld: true,
			Listing: backup.Listing{
				Backups: []backup.File{{Name: testBackupName, Size: 10, Manifest: manifest}}, HasMore: true,
				Unreadable: []backup.UnreadableFile{{Name: "unreadable.tar", ReadError: errors.New("input/output error")}},
			},
		},
		ReplacedData: restore.ReplacedData{ReplacedAt: createdAt, HubVersion: "v0.0.9", Size: 1000},
		Current:      &run,
		LastFailure:  &backupruns.Failure{Run: backupruns.Run{Kind: backupruns.KindBackup, StartedAt: createdAt}, FailedAt: createdAt.Add(time.Minute), Cause: errors.New("no space")},
	}
	want := Backups{
		IsHubInContainer: true, HubUserId: os.Geteuid(), Folder: BackupFolder{State: Writable}, HasMoreBackups: true, IsListOld: true, MetricHistorySize: 4096,
		Backups:         []Backup{{Name: testBackupName, CreatedAt: createdAt, HubVersion: "v0.1.0", Size: 10, MetricHistory: NotIncluded}},
		LastBackupAt:    &createdAt,
		UnreadableFiles: []UnreadableBackup{{Name: "unreadable.tar", Reason: "input/output error"}},
		Current:         &BackupRun{Kind: BackupRunKindRestore, StartedAt: run.StartedAt, RestoredName: new(restore.ReplacedDataName)},
		LastFailure:     &BackupFailure{Kind: BackupRunKindBackup, StartedAt: createdAt, FailedAt: createdAt.Add(time.Minute), Reason: "no space"},
		ReplacedData:    &ReplacedData{ReplacedAt: createdAt, HubVersion: "v0.0.9", Size: 1000},
	}
	if answer := newBackupsAnswer(status); !reflect.DeepEqual(answer, want) {
		test.Errorf("the answer is\n%+v\nwant\n%+v", answer, want)
	}
	status.ReplacedError = errors.New("a damaged note")
	want.ReplacedData, want.ReplacedDataProblem = nil, new("a damaged note")
	if answer := newBackupsAnswer(status); !reflect.DeepEqual(answer, want) {
		test.Errorf("with replaced data that can't be used the answer is\n%+v\nwant\n%+v", answer, want)
	}
}

// Decision "Every role sees": no reason in the answer names the path of the folder of the backups, or of the
// hub's data.
func TestTheAnswerNamesNoPath(test *testing.T) {
	if os.Geteuid() == 0 {
		test.Skip("root can read and write everything")
	}
	admin := newBackupAdmin(test)
	hub := admin.api.backupHub
	allowAll := func(path string) {
		//nolint:gosec // G302: a folder, whose files the test deletes at its end.
		if modeError := os.Chmod(path, 0o700); modeError != nil {
			test.Error(modeError)
		}
	}
	forbid := func(path string, mode os.FileMode) {
		test.Helper()
		if modeError := os.Chmod(path, mode); modeError != nil {
			test.Fatal(modeError)
		}
	}
	test.Cleanup(func() {
		allowAll(hub.backupDirectory)
		allowAll(hub.config.DataDirectory)
	})
	check := func(field string, reasonOf func(answer Backups) *string) {
		test.Helper()
		response := admin.send(http.MethodGet, backupsPath, "")
		text := response.Body.String()
		if reason := reasonOf(decodeResponse[Backups](test, response)); reason == nil || *reason == "" {
			test.Errorf("the answer has no %s: %s", field, text)
		}
		if strings.Contains(text, hub.backupDirectory) || strings.Contains(text, hub.config.DataDirectory) {
			test.Errorf("the answer with a %s has a path: %s", field, text)
		}
	}
	failureReason := func(answer Backups) *string {
		if answer.LastFailure == nil {
			return nil
		}
		return &answer.LastFailure.Reason
	}
	backUp := func() {
		test.Helper()
		if response := admin.send(http.MethodPost, backupsPath, ""); response.Code != http.StatusAccepted {
			test.Fatalf("POST %s answers %d %s, want 202", backupsPath, response.Code, response.Body)
		}
		hub.waitUntilIdle(test)
	}

	backUp()
	backUp() // which has the same name
	check("lastFailure of the folder of the backups", failureReason)
	forbid(hub.config.DataDirectory, 0o500)
	backUp()
	check("lastFailure of the data folder", failureReason)
	allowAll(hub.config.DataDirectory)
	forbid(filepath.Join(hub.backupDirectory, "elohim-backup-20261217T093100Z-v0.1.0.tar"), 0)
	check("reason of a file", func(answer Backups) *string {
		if len(answer.UnreadableFiles) != 1 {
			return nil
		}
		return &answer.UnreadableFiles[0].Reason
	})
	forbid(hub.backupDirectory, 0)
	check("reason of the folder", func(answer Backups) *string { return answer.Folder.Reason })
	hub.addReplacedData(test, `{"replacedAt": "2026-12-10T18:40:00Z", "hubVersion": "v0.0.9", "masterKeyId": "0123456789abcdef", "wasLastWorking": false}`)
	if writeError := os.WriteFile(filepath.Join(hub.config.DataDirectory, "master.key.replaced-0123456789abcdef"), []byte("damaged"), 0o600); writeError != nil {
		test.Fatal(writeError)
	}
	check("reason of the replaced data", func(answer Backups) *string {
		if answer.ReplacedData == nil {
			return nil
		}
		return answer.ReplacedData.Reason
	})
	hub.addReplacedData(test, `{}`)
	check("replacedDataProblem", func(answer Backups) *string { return answer.ReplacedDataProblem })
}

// AC-2, AC-12: every state of the folder has a name of its own, and what is shown of it. The kind of file system is
// text from outside, and only given out if it's a plain name.
func TestTheStatesOfTheFolder(test *testing.T) {
	const freeSize = int64(1) << 40
	writeError := fmt.Errorf("it can't be written to: %w", os.ErrPermission)
	for _, testCase := range []struct {
		view backup.View
		want BackupFolder
	}{
		{backup.View{State: backup.StateNotSetUp}, BackupFolder{State: NotSetUp}},
		{backup.View{State: backup.StateMissing}, BackupFolder{State: Missing}},
		{backup.View{State: backup.StateUnanswered, IsStuck: true}, BackupFolder{State: Unanswered, IsStuck: true}},
		{backup.View{State: backup.StateUnreadable, Reason: writeError}, BackupFolder{State: Unreadable, Reason: new(writeError.Error()), IsPermissionMissing: true}},
		{
			backup.View{State: backup.StateReadOnly, Reason: errors.New("read-only file system"), FileSystem: "nfs4", FreeSize: 0, HasFreeSize: true},
			BackupFolder{State: ReadOnly, Reason: new("read-only file system"), FileSystem: new("nfs4"), FreeSize: new(int64(0))},
		},
		{
			backup.View{State: backup.StateUsable, FileSystem: "fuse.sshfs", FreeSize: freeSize, HasFreeSize: true, IsOnDataDisk: true},
			BackupFolder{State: Writable, FileSystem: new("fuse.sshfs"), FreeSize: new(freeSize), IsOnDataDisk: true},
		},
		{backup.View{State: backup.StateUsable, FileSystem: "fuse.<b>"}, BackupFolder{State: Writable}},
		{backup.View{State: backup.StateUsable, FileSystem: strings.Repeat("x", 33)}, BackupFolder{State: Writable}},
		{backup.View{State: backup.StateUsable, FileSystem: "ext4\n"}, BackupFolder{State: Writable}},
	} {
		if folder := newBackupFolder(testCase.view); !reflect.DeepEqual(folder, testCase.want) {
			test.Errorf("%+v becomes %+v, want %+v", testCase.view, folder, testCase.want)
		}
	}
}

// AC-8, AC-12: a backup that can't be restored here is in the list, with the reason, and the last backup is the
// newest that is complete and the hub's own.
func TestTheListSaysWhatCannotBeRestored(test *testing.T) {
	const ownKeyID, otherKeyID = "0123456789abcdef", "fedcba9876543210"
	createdAt := func(day int) time.Time { return time.Date(2026, 12, day, 18, 40, 0, 0, time.UTC) }
	databases := []backup.Database{{Name: "elohim.db", Size: 1, SchemaVersion: 1}, {Name: "audit.db", Size: 1, SchemaVersion: 1}}
	fileFrom := func(day int, keyID string, formatVersion int, fileDatabases []backup.Database, isIncomplete bool) backup.File {
		return backup.File{
			Name: fmt.Sprintf("backup of day %d", day), Size: 10, IsIncomplete: isIncomplete,
			Manifest: backup.Manifest{FormatVersion: formatVersion, HubVersion: "v0.1.0", CreatedAt: createdAt(day), MasterKeyID: keyID, Databases: fileDatabases},
		}
	}
	withHistory := []backup.Database{databases[0], databases[1], {Name: "metrics.db", Size: 1, SchemaVersion: 1}}
	newerDatabases := []backup.Database{{Name: "elohim.db", Size: 1, SchemaVersion: 9999}, databases[1]}
	backups, lastBackupAt := newBackups([]backup.File{
		fileFrom(20, "", 2, nil, false),
		fileFrom(19, ownKeyID, 1, databases, true),
		fileFrom(18, otherKeyID, 1, withHistory, false),
		fileFrom(17, ownKeyID, 1, newerDatabases, false),
		fileFrom(16, ownKeyID, 1, withHistory, false),
	}, ownKeyID)
	want := []Backup{
		{MetricHistory: Unknown, Problem: new(BackupProblemNewerVersion)},
		{MetricHistory: NotIncluded, Problem: new(BackupProblemIncomplete)},
		{MetricHistory: Included, Problem: new(BackupProblemOtherMasterKey), MasterKeyId: new(otherKeyID)},
		{MetricHistory: NotIncluded, Problem: new(BackupProblemNewerVersion)},
		{MetricHistory: Included},
	}
	for backupIndex := range want {
		day := 20 - backupIndex
		want[backupIndex].Name, want[backupIndex].CreatedAt = fmt.Sprintf("backup of day %d", day), createdAt(day)
		want[backupIndex].HubVersion, want[backupIndex].Size = "v0.1.0", 10
	}
	if !reflect.DeepEqual(backups, want) {
		test.Errorf("the list is\n%+v\nwant\n%+v", backups, want)
	}
	if lastBackupAt == nil || !lastBackupAt.Equal(createdAt(17)) {
		test.Errorf("the last backup is from %v, want %v", lastBackupAt, createdAt(17))
	}
}

// Decision "Replaced data that the button can't restore": the answer has the reason beforehand, in the form
// that a backup has it.
func TestTheAnswerSaysWhyReplacedDataCannotBeRestored(test *testing.T) {
	const keyID = "0123456789abcdef"
	replacedAt := time.Date(2026, 12, 10, 18, 40, 0, 0, time.UTC)
	for _, testCase := range []struct {
		restorableError error
		keyID           string
		want            ReplacedData
	}{
		{nil, keyID, ReplacedData{}},
		{&restore.KeyNeededError{MasterKeyID: keyID}, keyID, ReplacedData{Problem: new(ReplacedDataProblemOtherMasterKey), MasterKeyId: new(keyID)}},
		{&restore.KeyNeededError{}, "", ReplacedData{Problem: new(ReplacedDataProblemOtherMasterKey)}},
		{fmt.Errorf("%w: put it there", restore.ErrKeyFileMounted), keyID, ReplacedData{Problem: new(ReplacedDataProblemMasterKeyFileMounted), MasterKeyId: new(keyID)}},
		{&restore.NewerDataError{HubVersion: "v0.0.9"}, keyID, ReplacedData{Problem: new(ReplacedDataProblemNewerVersion)}},
		{errors.New("it has no database"), keyID, ReplacedData{Problem: new(ReplacedDataProblemOther), Reason: new("it has no database")}},
	} {
		want := testCase.want
		want.ReplacedAt, want.HubVersion, want.Size, want.IsLastWorking = replacedAt, "v0.0.9", 1000, true
		answer := newReplacedData(restore.ReplacedData{ReplacedAt: replacedAt, HubVersion: "v0.0.9", Size: 1000, IsLastWorking: true, MasterKeyID: testCase.keyID}, testCase.restorableError)
		if !reflect.DeepEqual(*answer, want) {
			test.Errorf("with the error %v the answer is %+v, want %+v", testCase.restorableError, *answer, want)
		}
	}
}

// AC-5: the page learns of a restore without the space for it what deleting the replaced data would free,
// and whether that can be done.
func TestAFailureForWantOfSpace(test *testing.T) {
	failedAt := time.Date(2026, 12, 27, 15, 4, 5, 0, time.UTC)
	failure := backupruns.Failure{
		Run: backupruns.Run{Kind: backupruns.KindRestore, StartedAt: failedAt.Add(-time.Minute), DataName: testBackupName}, FailedAt: failedAt,
	}
	for _, testCase := range []struct {
		cause error
		want  *MissingSpace
	}{
		{errors.New("no space"), nil},
		{&wrappingError{&restore.NoSpaceError{ReplacedSize: 7, IsReplacedLastWorking: true}}, &MissingSpace{ReplacedDataSize: 7, IsReplacedDataLastWorking: true}},
		{&wrappingError{&restore.NoSpaceError{DeletionError: errors.New("a damaged note")}}, &MissingSpace{DeletionProblem: new("a damaged note")}},
	} {
		failure.Cause = testCase.cause
		answer := newBackupFailure(failure)
		want := &BackupFailure{
			Kind: BackupRunKindRestore, StartedAt: failure.StartedAt, FailedAt: failedAt, RestoredName: new(testBackupName), Reason: "no space", MissingSpace: testCase.want,
		}
		if !reflect.DeepEqual(answer, want) {
			test.Errorf("the failure is %+v with %+v, want %+v with %+v", answer, answer.MissingSpace, want, want.MissingSpace)
		}
	}
}

// wrappingError has a *restore.NoSpaceError below it, whose own cause only package restore can set.
type wrappingError struct{ spaceError *restore.NoSpaceError }

func (*wrappingError) Error() string { return "no space" }

func (wrappingError *wrappingError) Unwrap() error { return wrappingError.spaceError }

// Decision "The sign-in page says so": before anybody has signed in, the hub says to which time its data
// was restored, and that is all: not the name of the backup, which has the hub's version.
func TestTheSignInPageSaysThatDataWasRestored(test *testing.T) {
	api := newAccountAPI(test)
	readStep := func() string {
		response := api.sendWith("", "", http.MethodGet, stepPath, "")
		if response.Code != http.StatusOK {
			test.Fatalf("GET %s answers %d %s", stepPath, response.Code, response.Body)
		}
		return strings.TrimSpace(response.Body.String())
	}
	if step := readStep(); step != `{}` {
		test.Errorf("without a restore the answer is %s, want {}", step)
	}
	for _, testCase := range []struct{ dataName, want string }{
		{testBackupName, `{"restored":{"dataFrom":"2026-12-17T09:30:00Z","isReplacedData":false}}`},
		{restore.ReplacedDataName, `{"restored":{"dataFrom":"2026-12-17T09:30:00Z","isReplacedData":true}}`},
	} {
		_, storeError := api.mainDatabase.ExecContext(context.Background(), `
			INSERT OR REPLACE INTO last_restore (id, restore_id, restored_at, backup_name, backup_created_at, backup_hub_version) VALUES (1, 'x', 0, ?, ?, 'v0.1.0')`,
			testCase.dataName, time.Date(2026, 12, 17, 9, 30, 0, 0, time.UTC).UnixMilli())
		if storeError != nil {
			test.Fatal(storeError)
		}
		if step := readStep(); step != testCase.want {
			test.Errorf("after a restore of %s the answer is %s, want %s", testCase.dataName, step, testCase.want)
		}
	}
}

// AC-6: the setting for the metric history goes through the settings' API.
func TestTheSettingForTheMetricHistory(test *testing.T) {
	api := newSettingsAPI(test)
	for _, testCase := range []struct{ body, want string }{
		{`{"backupIncludesMetricHistory": false}`, `"backupIncludesMetricHistory":false`},
		{`{"backupIncludesMetricHistory": null}`, `"backupIncludesMetricHistory":true`},
	} {
		response := api.patch(testCase.body)
		checkSettingsResponse(test, response)
		if body := api.get(test); body != response.Body.String() || !json.Valid([]byte(body)) || !strings.Contains(body, testCase.want) {
			test.Errorf("after %s the settings are %s, want %s in it", testCase.body, body, testCase.want)
		}
	}
	if response := api.patch(`{"backupIncludesMetricHistory": "yes"}`); response.Code != http.StatusBadRequest {
		test.Errorf("a text for the setting answers %d, want 400", response.Code)
	}
}
