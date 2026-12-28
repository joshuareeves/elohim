package httpserver

import (
	"context"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"elohim/internal/hub/accounts"
	"elohim/internal/hub/accounts/accountstest"
	"elohim/internal/hub/audit"
	"elohim/internal/hub/restore"
)

// Tests for spec m2/backup, AC 14: the notice after a restore. internal/hub has those of whole restores.

const restoreNoticePath = "/api/v1/restore-notice"

// storeRestore stores a restore as the hub's last one, as its start after one does.
func (api wholeAPI) storeRestore(test *testing.T, restoreID, dataName string) {
	test.Helper()
	_, storeError := api.mainDatabase.ExecContext(context.Background(), `
		INSERT OR REPLACE INTO last_restore (id, restore_id, restored_at, backup_name, backup_created_at, backup_hub_version) VALUES (1, ?, 0, ?, ?, 'v0.1.0')`,
		restoreID, dataName, time.Date(2026, 12, 17, 9, 30, 0, 0, time.UTC).UnixMilli())
	if storeError != nil {
		test.Fatal(storeError)
	}
}

// AC-14: every role reads to which time the hub was restored, with a folder of the backups that can't
// be read, and without the name of the backup. Without a restore there is no notice.
func TestTheNoticeAfterARestore(test *testing.T) {
	api := newWholeAPI(test)
	if removeError := os.RemoveAll(api.backupDirectory); removeError != nil {
		test.Fatal(removeError)
	}
	sessionTokens := map[accounts.Role]string{}
	for _, role := range []accounts.Role{accounts.RoleViewer, accounts.RoleOperator, accounts.RoleAdmin} {
		sessionTokens[role] = api.signInAs(test, accountstest.AddUser(test, api.mainDatabase, string(role), role)).Token
	}
	check := func(want string) {
		test.Helper()
		for role, sessionToken := range sessionTokens {
			response, _ := api.serveWatched(http.MethodGet, restoreNoticePath, "", sessionToken)
			if body := strings.TrimSpace(response.Body.String()); response.Code != http.StatusOK || body != want {
				test.Errorf("the %s gets %d %s, want %s", role, response.Code, body, want)
			}
		}
	}

	check(`{}`)
	api.storeRestore(test, "first", testBackupName)
	check(`{"current":{"id":"first","restored":{"dataFrom":"2026-12-17T09:30:00Z","isReplacedData":false}}}`)
	api.storeRestore(test, "second", restore.ReplacedDataName)
	check(`{"current":{"id":"second","restored":{"dataFrom":"2026-12-17T09:30:00Z","isReplacedData":true}}}`)
}

// AC-14: an Admin dismisses the notice for everybody, also on the sign-in page, and the audit log has who
// and about which backup. Dismissing it again changes nothing, and nor does the ID of another restore:
// the notice about the newer one, which that Admin hasn't seen, stays.
func TestDismissingTheNotice(test *testing.T) {
	admin := newBackupAdmin(test)
	readNotice := func() string {
		return strings.TrimSpace(admin.send(http.MethodGet, restoreNoticePath, "").Body.String())
	}
	readStep := func() string {
		return strings.TrimSpace(admin.api.serveSignedOut(http.MethodGet, stepPath, "", "").Body.String())
	}
	dismissals := func() []audit.Record {
		var found []audit.Record
		for _, record := range admin.api.auditRecords(test) {
			if record.Action == "restore_notice.dismissed" {
				found = append(found, record)
			}
		}
		return found
	}
	admin.checkRefused(test, http.MethodDelete, restoreNoticePath+"/first", "", http.StatusNotFound, "The hub's last restore is another one.")
	admin.api.storeRestore(test, "first", testBackupName)
	admin.api.storeRestore(test, "second", testBackupName)
	admin.checkRefused(test, http.MethodDelete, restoreNoticePath+"/first", "", http.StatusNotFound, "The hub's last restore is another one.")
	if notice, step := readNotice(), readStep(); !strings.Contains(notice, `"id":"second"`) || !strings.Contains(step, "restored") || len(dismissals()) != 0 {
		test.Errorf("after dismissing an older notice this one is %s, the sign-in page has %s, and %d dismissals are audited", notice, step, len(dismissals()))
	}

	dismissedAt := admin.api.current.UnixMilli()
	for range 2 {
		if response := admin.send(http.MethodDelete, restoreNoticePath+"/second", ""); response.Code != http.StatusNoContent {
			test.Fatalf("dismissing the notice answers %d %s, want 204", response.Code, response.Body)
		}
		if notice, step := readNotice(), readStep(); notice != `{}` || step != `{}` {
			test.Errorf("after the dismissal the notice is %s and the sign-in page has %s, want none", notice, step)
		}
		admin.api.current = admin.api.current.Add(time.Second)
	}
	// The restore stays stored, so that a refused host can still say why.
	var storedID string
	var storedAt int64
	readError := admin.api.mainDatabase.QueryRowContext(context.Background(), "SELECT restore_id, notice_dismissed_at FROM last_restore").Scan(&storedID, &storedAt)
	if readError != nil || storedID != "second" || storedAt != dismissedAt {
		test.Errorf("the restore %q is stored as dismissed at %d (%v), want the second one at %d", storedID, storedAt, readError, dismissedAt)
	}

	entries := dismissals()
	if len(entries) != 1 {
		test.Fatalf("%d dismissals are audited, want 1", len(entries))
	}
	entry := entries[0]
	if entry.ActorType != audit.ActorUser || entry.ActorName != "Admin" || entry.TargetType != "backup" || entry.TargetName != testBackupName ||
		entry.Result != audit.ResultSuccess || entry.Details["createdAt"] != "2026-12-17T09:30:00Z" {
		test.Errorf("the entry is %+v, want the Admin's, about the backup", entry)
	}
}

// AC-14: two Admins who dismiss the notice at once both have it dismissed, and the audit log has the one
// who did it.
func TestTwoAdminsDismissTheNoticeAtOnce(test *testing.T) {
	api := newWholeAPI(test)
	api.storeRestore(test, "first", testBackupName)
	var dismissing sync.WaitGroup
	for _, name := range []string{"maple", "birch"} {
		dismissing.Go(func() {
			if dismissError := api.runner.DismissRestoreNotice(context.Background(), "first", audit.Caller{UserID: "id-of-" + name, Username: name, SessionID: "session-of-" + name, SourceIP: "192.0.2.7"}); dismissError != nil {
				test.Errorf("%s couldn't dismiss it: %v", name, dismissError)
			}
		})
	}
	dismissing.Wait()
	dismissalCount := 0
	for _, record := range api.auditRecords(test) {
		if record.Action == "restore_notice.dismissed" {
			dismissalCount++
		}
	}
	if dismissalCount != 1 {
		test.Errorf("%d dismissals are audited, want 1", dismissalCount)
	}
}

// AC-14: a dismissal that can't be audited isn't stored.
func TestADismissalWithoutItsAuditEntry(test *testing.T) {
	admin := newBackupAdmin(test)
	admin.api.storeRestore(test, "first", testBackupName)
	if _, executeError := admin.api.auditDatabase.ExecContext(context.Background(), "DROP TABLE audit_entries"); executeError != nil {
		test.Fatal(executeError)
	}
	if response := admin.send(http.MethodDelete, restoreNoticePath+"/first", ""); response.Code != http.StatusInternalServerError {
		test.Errorf("without an audit log the dismissal answers %d, want 500", response.Code)
	}
	if notice := admin.send(http.MethodGet, restoreNoticePath, "").Body.String(); !strings.Contains(notice, `"id":"first"`) {
		test.Errorf("the notice is %s, want it as before", notice)
	}
}
