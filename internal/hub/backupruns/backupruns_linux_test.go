package backupruns

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/backup"
	"elohim/internal/hub/restore"
	"elohim/internal/hub/settings"
)

// Tests for spec m2/backup, ACs 5, 6, 12 and 13; AC numbers refer to it. internal/hub has those of a
// whole restore from the page.

// goodCode stands in for a right code, whose use it counts.
type goodCode struct{ useCount atomic.Int64 }

func (code *goodCode) use() (codeStep int64, useError error) {
	code.useCount.Add(1)
	return testOrder.CodeStep, nil
}

// holdFolder has the file operations on the folder of the backups wait, but for the first skippedCount.
// It returns a channel that is closed once one does, and the function that lets them go on.
func (hub *testHub) holdFolder(test *testing.T, skippedCount int64) (held <-chan struct{}, letGo func()) {
	test.Helper()
	holding, mayGoOn := make(chan struct{}), make(chan struct{})
	var holdOnce sync.Once
	var operationCount atomic.Int64
	beforeOperation := func() {
		if operationCount.Add(1) > skippedCount {
			holdOnce.Do(func() { close(holding) })
			<-mayGoOn
		}
	}
	hub.beforeOperation.Store(&beforeOperation)
	letGo = sync.OnceFunc(func() {
		hub.beforeOperation.Store(nil)
		close(mayGoOn)
	})
	test.Cleanup(letGo)
	return holding, letGo
}

// lookSize returns how many file operations a look at the folder takes, which comes before a backup,
// or the reading of one.
func (hub *testHub) lookSize(test *testing.T) int64 {
	test.Helper()
	var operationCount atomic.Int64
	beforeOperation := func() { operationCount.Add(1) }
	hub.beforeOperation.Store(&beforeOperation)
	defer hub.beforeOperation.Store(nil)
	hub.status(test)
	return operationCount.Load()
}

// checkEntries fails the test unless the entries about what users have ordered are these.
func (hub *testHub) checkEntries(test *testing.T, want ...audit.Entry) {
	test.Helper()
	if entries := hub.entries(test); !reflect.DeepEqual(entries, want) {
		test.Errorf("audited are\n%+v\nwant\n%+v", entries, want)
	}
}

// entryOf returns the entry about something that testCaller has ordered.
func entryOf(action, dataName string, result audit.Result, details map[string]any) audit.Entry {
	return audit.Entry{Action: action, TargetType: "backup", TargetName: dataName, Result: result, Details: details}.By(testCaller)
}

// AC-6, AC-12: a backup begins at once and goes on in the background. The status has it until it's in
// the list, and it's audited as the user's, with its name.
func TestABackupRunsInTheBackground(test *testing.T) {
	hub := newTestHub(test)
	if startError := hub.StartBackup(context.Background(), testCaller); startError != nil {
		test.Fatal(startError)
	}
	status := hub.waitUntilIdle(test)
	if len(status.Folder.Listing.Backups) != 1 || status.LastFailure != nil {
		test.Fatalf("the status is %+v, want one backup and no failure", status)
	}
	file := status.Folder.Listing.Backups[0]
	if file.Name != testName || !file.Manifest.HasHistory() {
		test.Errorf("the backup is %+v, want %s with the metric history", file, testName)
	}
	hub.checkEntries(test, entryOf("backup.created", testName, audit.ResultSuccess, map[string]any{"size": float64(file.Size), "includesMetricHistory": true}))
}

// Decision "The metric history": a running backup keeps the value of the setting that it started with.
func TestARunningBackupKeepsTheSetting(test *testing.T) {
	hub := newTestHub(test)
	for _, isIncluded := range []bool{true, false} {
		if _, updateError := hub.config.Settings.Update(context.Background(), settings.Update{BackupIncludesMetricHistory: new(isIncluded)}, nil, testCaller); updateError != nil {
			test.Fatal(updateError)
		}
		if startError := hub.StartBackup(context.Background(), testCaller); startError != nil {
			test.Fatal(startError)
		}
		if _, updateError := hub.config.Settings.Update(context.Background(), settings.Update{BackupIncludesMetricHistory: new(!isIncluded)}, nil, testCaller); updateError != nil {
			test.Fatal(updateError)
		}
		status := hub.waitUntilIdle(test)
		if status.LastFailure != nil {
			test.Fatal(status.LastFailure.Cause)
		}
		file := status.Folder.Listing.Backups[0]
		if file.Manifest.HasHistory() != isIncluded {
			test.Errorf("a backup that began while the setting was %t has the metric history: %t", isIncluded, file.Manifest.HasHistory())
		}
		if removeError := os.Remove(filepath.Join(hub.backupDirectory, testName)); removeError != nil {
			test.Fatal(removeError)
		}
	}
}

// AC-12: the status never says that a backup has ended while its list was read before that, since the
// page would show neither the backup nor a failure.
func TestABackupThatEndsDuringALook(test *testing.T) {
	hub := newTestHub(test)
	letEnd := hub.startWaiting(test, KindBackup, "")
	held, letGo := hub.holdFolder(test, 0)
	statuses := make(chan Status, 1)
	go func() {
		status, statusError := hub.Status(context.Background())
		if statusError != nil {
			test.Error(statusError)
		}
		statuses <- status
	}()
	<-held
	letEnd()
	hub.reservations.Wait()
	letGo()
	if status := <-statuses; status.Current == nil {
		test.Error("the status says that nothing runs, with a list from before the end")
	}
	if status := hub.status(test); status.Current != nil {
		test.Errorf("after the end the status says that %+v runs", status.Current)
	}
}

// AC-5: while a backup or a restore runs, another one and the deleting are refused, also by the errors
// of the folder's own check. The status says what runs. A refusal uses up no code and isn't audited: nothing
// was attempted.
func TestOnlyOneRunsAtATime(test *testing.T) {
	hub := newTestHub(test)
	hub.backUp(test)
	folder := hub.addReplacedData(test, hub.goodNote())
	entriesBefore := hub.entries(test)
	for _, kind := range []Kind{KindBackup, KindRestore} {
		letEnd := hub.startWaiting(test, kind, testName)
		if current := hub.status(test).Current; current == nil || *current != (Run{Kind: kind, StartedAt: testTime, DataName: testName}) {
			test.Errorf("during a %s the status has %+v", kind, current)
		}
		code := &goodCode{}
		orderErrors := []error{
			hub.StartBackup(context.Background(), testCaller),
			hub.StartRestore(context.Background(), testName, testCaller, code.use),
			hub.StartRestore(context.Background(), restore.ReplacedDataName, testCaller, code.use),
			hub.DeleteReplacedData(context.Background(), testCaller),
		}
		for orderIndex, orderError := range orderErrors {
			if !errors.Is(orderError, ErrBusy) {
				test.Errorf("during a %s order %d gives %v, want %v", kind, orderIndex, orderError, ErrBusy)
			}
		}
		if _, inspectError := os.Stat(folder); inspectError != nil || code.useCount.Load() != 0 {
			test.Errorf("during a %s an order has used %d codes or deleted the data (%v)", kind, code.useCount.Load(), inspectError)
		}
		letEnd()
		hub.waitUntilIdle(test)
	}
	hub.checkEntries(test, entriesBefore...)
	hub.backUpAgain(test)
}

// Decision "A share that hangs never holds up the hub": while a backup that was given up still waits
// for the share, only what needs the folder is refused. That's the folder's state, so it's audited.
func TestAStuckFolderDoesNotKeepTheReplacedData(test *testing.T) {
	hub := newTestHub(test)
	hub.backUp(test)
	hub.addReplacedData(test, hub.goodNote())
	held, letGo := hub.holdFolder(test, hub.lookSize(test))
	stoppingContext, stopReading := context.WithCancel(context.Background())
	readEnded := make(chan error, 1)
	go func() {
		_, readError := hub.config.Data.ReadBackup(stoppingContext, hub.config.Folder, testName, hub.config.KeyVault)
		readEnded <- readError
	}()
	<-held
	stopReading()
	if readError := <-readEnded; readError == nil {
		test.Fatal("the reading from the share that hangs has worked")
	}
	hub.beforeOperation.Store(nil) // the look works again, and one operation still hangs
	if status := hub.status(test); !status.Folder.IsStuck {
		test.Fatalf("the folder is %+v, want it to be stuck", status.Folder)
	}
	code := &goodCode{}
	for _, orderError := range []error{hub.StartBackup(context.Background(), testCaller), hub.StartRestore(context.Background(), testName, testCaller, code.use)} {
		if !errors.Is(orderError, backup.ErrInUse) || code.useCount.Load() != 0 {
			test.Errorf("an order gives %v and uses %d codes, want %v and none", orderError, code.useCount.Load(), backup.ErrInUse)
		}
	}
	hub.checkEntries(test, hub.entries(test)[0],
		entryOf("backup.created", "", audit.ResultFailure, map[string]any{"reason": backup.ErrInUse.Error(), "includesMetricHistory": true}),
		entryOf("backup.restored", testName, audit.ResultFailure, map[string]any{"reason": backup.ErrInUse.Error()}))
	if startError := hub.StartRestore(context.Background(), restore.ReplacedDataName, testCaller, code.use); startError != nil {
		test.Errorf("restoring the replaced data gives %v", startError)
	}
	waitUntil(test, "the hub is to stop", func() bool { return hub.stopCount.Load() == 1 })
	letGo()
}

// AC-12: a code is only used up once nothing else keeps the restore from beginning: not for data that
// isn't there, that this hub can't restore, or while the folder is missing.
func TestTheCodeIsUsedLast(test *testing.T) {
	hub := newTestHub(test)
	hub.backUp(test)
	brokenName := "elohim-backup-20261201T000000Z-v0.1.0.tar"
	path, brokenPath, size := filepath.Join(hub.backupDirectory, testName), filepath.Join(hub.backupDirectory, brokenName), hub.backupSize(test)
	if breakError := errors.Join(os.Rename(path, brokenPath), os.Truncate(brokenPath, size-10)); breakError != nil {
		test.Fatal(breakError)
	}
	hub.backUp(test)
	code := &goodCode{}
	checkRefused := func(dataName string, wantError error) {
		test.Helper()
		startError := hub.StartRestore(context.Background(), dataName, testCaller, code.use)
		if !errors.Is(startError, wantError) || code.useCount.Load() != 0 {
			test.Errorf("restoring %q gives %v and uses %d codes, want %v and none", dataName, startError, code.useCount.Load(), wantError)
		}
		if startError != nil && dataName != "" && strings.Contains(startError.Error(), dataName) {
			test.Errorf("the error %q repeats the name", startError)
		}
	}
	for _, dataName := range []string{"", "../master.key", "elohim-backup-20261201T000000Z-v0.2.0.tar", restore.ReplacedDataName} {
		checkRefused(dataName, ErrUnknownData)
	}
	checkRefused(brokenName, backup.ErrDamaged)
	folder := hub.addReplacedData(test, `{"replacedAt": "2026-12-20T18:40:00Z", "hubVersion": "v0.0.9", "masterKeyId": "", "wasLastWorking": 1}`)
	startError := hub.StartRestore(context.Background(), restore.ReplacedDataName, testCaller, code.use)
	if refusedError, isRefused := errors.AsType[*RefusedError](startError); !isRefused || !strings.Contains(refusedError.Error(), "damaged") || code.useCount.Load() != 0 {
		test.Errorf("replaced data with a damaged note gives %v, want that it's refused as damaged", startError)
	}
	if removeError := errors.Join(os.RemoveAll(folder), os.RemoveAll(hub.backupDirectory)); removeError != nil {
		test.Fatal(removeError)
	}
	checkRefused(testName, backup.ErrUnusable)
	entries := hub.entries(test)[2:] // after the two backups
	refusedNames := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.Action != "backup.restored" || entry.Result != audit.ResultFailure || entry.ActorID != testCaller.UserID || entry.Details["reason"] == "" {
			test.Errorf("audited is %+v, want a restore that failed", entry)
		}
		refusedNames = append(refusedNames, entry.TargetName)
	}
	// Not the names that no data has: these are only what a client sent.
	if want := []string{brokenName, restore.ReplacedDataName, testName}; !slices.Equal(refusedNames, want) {
		test.Errorf("audited are failed restores of %q, want %q", refusedNames, want)
	}

	wrongCodeError := errors.New("a wrong code")
	hub.addReplacedData(test, hub.goodNote())
	startError = hub.StartRestore(context.Background(), restore.ReplacedDataName, testCaller, func() (int64, error) { return 0, wrongCodeError })
	if !errors.Is(startError, wrongCodeError) {
		test.Errorf("a wrong code gives %v, want its error", startError)
	}
	if status := hub.status(test); status.Current != nil || hub.stopCount.Load() != 0 {
		test.Errorf("after refusals %+v runs, and the hub was stopped %d times", status.Current, hub.stopCount.Load())
	}
}

// AC-6, AC-13: a restore leaves the hub's data as it is, has the hub stop, and stands in its audit log. It
// goes on until the hub has stopped, so nothing else begins.
func TestARestoreHasTheHubStop(test *testing.T) {
	for _, dataName := range []string{testName, restore.ReplacedDataName} {
		hub := newTestHub(test)
		hub.backUp(test)
		hub.addReplacedData(test, hub.goodNote())
		code := &goodCode{}
		if startError := hub.StartRestore(context.Background(), dataName, testCaller, code.use); startError != nil {
			test.Fatal(startError)
		}
		waitUntil(test, "the hub is to stop", func() bool { return hub.stopCount.Load() == 1 })
		if status := hub.status(test); status.Current == nil || *status.Current != (Run{Kind: KindRestore, StartedAt: testTime, DataName: dataName}) || status.LastFailure != nil {
			test.Errorf("restoring %s: the status has %+v and the failure %+v, want the restore", dataName, status.Current, status.LastFailure)
		}
		if startError := hub.StartBackup(context.Background(), testCaller); !errors.Is(startError, ErrBusy) {
			test.Errorf("restoring %s: a backup gives %v, want %v", dataName, startError, ErrBusy)
		}
		ready := hub.Stop()
		if ready == nil || ready.Order != testOrder && *ready.Order.Caller != testCaller || ready.Order.CodeStep != testOrder.CodeStep ||
			ready.Source.Content().BackupName != dataName || code.useCount.Load() != 1 {
			test.Fatalf("restoring %s: ready is %+v after %d codes, want the restore with its order", dataName, ready, code.useCount.Load())
		}
		wantEntry := entryOf("backup.restored", dataName, audit.ResultSuccess, map[string]any{"createdAt": "2026-12-27T15:04:05Z", "hubVersion": "v0.1.0"})
		if dataName == restore.ReplacedDataName {
			wantEntry.Details = map[string]any{"createdAt": "2026-12-20T18:40:00Z", "hubVersion": "v0.0.9"}
		}
		hub.checkEntries(test, hub.entries(test)[0], wantEntry)
	}
}

// AC-5, AC-6: what fails in the background is in the status with its reason, until something else begins,
// and in the audit log. A backup with a wrong seal changes nothing and leaves nothing.
func TestAFailureShowsInTheStatus(test *testing.T) {
	hub := newTestHub(test)
	hub.backUp(test)
	path := filepath.Join(hub.backupDirectory, testName)
	file, openError := os.OpenFile(filepath.Clean(path), os.O_WRONLY, 0)
	if openError != nil {
		test.Fatal(openError)
	}
	_, writeError := file.WriteAt([]byte("damaged"), hub.backupSize(test)/2)
	if damageError := errors.Join(writeError, file.Close()); damageError != nil {
		test.Fatal(damageError)
	}
	if startError := hub.StartRestore(context.Background(), testName, testCaller, (&goodCode{}).use); startError != nil {
		test.Fatal(startError)
	}
	failure := hub.waitUntilIdle(test).LastFailure
	if failure == nil || failure.Run != (Run{Kind: KindRestore, StartedAt: testTime, DataName: testName}) || !failure.FailedAt.Equal(testTime) || !errors.Is(failure.Cause, backup.ErrDamaged) {
		test.Fatalf("the last failure is %+v, want the restore's, as damaged", failure)
	}
	hub.checkEntries(test, hub.entries(test)[0], entryOf("backup.restored", testName, audit.ResultFailure, map[string]any{"reason": failure.Cause.Error()}))
	names, patternError := filepath.Glob(filepath.Join(hub.config.DataDirectory, "restored-data-*"))
	if patternError != nil {
		test.Fatal(patternError)
	}
	if len(names) != 0 || hub.stopCount.Load() != 0 || hub.Stop() != nil {
		test.Errorf("the failed restore has left %q, or the hub is to stop", names)
	}

	if logs := hub.logs.String(); !strings.Contains(logs, testCaller.UserID) || strings.Contains(logs, fmt.Sprintf("%q", testCaller.Username)) || strings.Contains(logs, testName) {
		test.Errorf("logged is %s, want the user's ID, without a name or that of the backup", logs)
	}

	// The hub starts again within the process: the failure is still there, until a backup begins.
	hub.config.LastFailure = failure
	hub.startAgain(test, context.Background())
	if status := hub.status(test); status.LastFailure != failure {
		test.Errorf("after the start the last failure is %+v, want %+v", status.LastFailure, failure)
	}
	hub.backUpAgain(test)
	if status := hub.status(test); status.LastFailure != nil {
		test.Errorf("after a backup the last failure is %+v, want none", status.LastFailure)
	}
}

// AC-5, AC-6: a backup that can't be begun says why at once, and one that fails later says so in the
// status and in the audit log.
func TestABackupThatFails(test *testing.T) {
	hub := newTestHub(test)
	hub.backUp(test)
	// The next backup would have the same name, which it never replaces.
	if startError := hub.StartBackup(context.Background(), testCaller); startError != nil {
		test.Fatal(startError)
	}
	failure := hub.waitUntilIdle(test).LastFailure
	if failure == nil || failure.Kind != KindBackup || failure.DataName != "" {
		test.Fatalf("the last failure is %+v, want the backup's", failure)
	}
	hub.checkEntries(test, hub.entries(test)[0],
		entryOf("backup.created", "", audit.ResultFailure, map[string]any{"reason": failure.Cause.Error(), "includesMetricHistory": true}))
	if removeError := os.RemoveAll(hub.backupDirectory); removeError != nil {
		test.Fatal(removeError)
	}
	startError := hub.StartBackup(context.Background(), testCaller)
	if !errors.Is(startError, backup.ErrUnusable) {
		test.Fatalf("without the folder a backup gives %v, want %v", startError, backup.ErrUnusable)
	}
	hub.checkEntries(test, hub.entries(test)[0], hub.entries(test)[1],
		entryOf("backup.created", "", audit.ResultFailure, map[string]any{"reason": startError.Error(), "includesMetricHistory": true}))
}

// When the hub stops during a backup or the reading of one, Stop doesn't wait for a share that hangs,
// at the look or at the work itself, and both logs say why it has failed. Nothing begins after that.
func TestStoppingEndsWhatRuns(test *testing.T) {
	for _, kind := range []Kind{KindBackup, KindRestore} {
		for _, isHeldAtLook := range []bool{false, true} {
			hub := newTestHub(test)
			hub.backUp(test)
			var skippedCount int64
			if !isHeldAtLook {
				skippedCount = hub.lookSize(test)
			}
			if reserveError := hub.reserve(); reserveError != nil {
				test.Fatal(reserveError)
			}
			held, letGo := hub.holdFolder(test, skippedCount)
			hub.start(kind, testName, func(ctx context.Context, run Run) *Failure {
				if kind == KindBackup {
					return hub.Runner.backUp(ctx, run, testCaller, false)
				}
				return hub.restore(ctx, run, nil, testOrder)
			})
			<-held
			stoppedAt := time.Now()
			ready := hub.Stop()
			// At most 2 seconds. The rest is for a busy machine.
			if duration := time.Since(stoppedAt); duration > 20*time.Second {
				test.Errorf("%s: stopping takes %s", kind, duration)
			}
			letGo()
			if status := hub.status(test); ready != nil || hub.stopCount.Load() != 0 || status.LastFailure == nil || !errors.Is(status.LastFailure.Cause, context.Canceled) {
				test.Errorf("%s: after the stop ready is %+v and the failure %+v", kind, ready, status.LastFailure)
			}
			entries := hub.entries(test)
			last := entries[len(entries)-1]
			if reason := fmt.Sprint(last.Details["reason"]); last.Result != audit.ResultFailure || !strings.HasPrefix(reason, "the hub was stopped") {
				test.Errorf("%s: audited is %+v, want that the hub was stopped", kind, last)
			}
			if busyError := hub.StartBackup(context.Background(), testCaller); !errors.Is(busyError, ErrBusy) {
				test.Errorf("%s: after the stop a backup gives %v, want %v", kind, busyError, ErrBusy)
			}
		}
	}
}

// AC-6: Stop also waits for the audit entry of an order that is refused meanwhile, since the hub closes the
// databases after it. Another connection keeps the audit log from being written until the test has seen
// that Stop doesn't return.
func TestStoppingWaitsForTheEntryOfARefusal(test *testing.T) {
	for _, testCase := range []struct {
		action, dataName string
		order            func(hub *testHub) error
	}{
		{"backup.created", "", func(hub *testHub) error { return hub.StartBackup(context.Background(), testCaller) }},
		{"backup.restored", testName, func(hub *testHub) error {
			return hub.StartRestore(context.Background(), testName, testCaller, (&goodCode{}).use)
		}},
	} {
		hub := newTestHub(test)
		if removeError := os.Remove(hub.backupDirectory); removeError != nil {
			test.Fatal(removeError)
		}
		held, letGo := hub.holdFolder(test, 0)
		ordered := make(chan error, 1)
		go func() { ordered <- testCase.order(hub) }()
		<-held
		unlock := hub.lockAuditLog(test)
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			hub.Stop()
		}()
		letGo()
		select {
		case <-stopped:
			test.Errorf("%s: Stop has returned before the entry was written", testCase.action)
		case <-time.After(200 * time.Millisecond):
		}
		unlock()
		<-stopped
		// Without waiting for the order: the entry has to be there once Stop returns.
		entries := hub.entries(test)
		if len(entries) != 1 || entries[0].Action != testCase.action || entries[0].TargetName != testCase.dataName || entries[0].Result != audit.ResultFailure {
			test.Errorf("%s: after Stop audited are %+v, want the failure", testCase.action, entries)
		}
		if startError := <-ordered; !errors.Is(startError, backup.ErrUnusable) {
			test.Errorf("%s: the order gives %v, want %v", testCase.action, startError, backup.ErrUnusable)
		}
	}
}

// AC-5: of many orders at once, one begins, and only that one uses its code.
func TestManyOrdersAtOnce(test *testing.T) {
	hub := newTestHub(test)
	hub.backUp(test)
	hub.addReplacedData(test, hub.goodNote())
	code := &goodCode{}
	const orderCount = 20
	var begunCount atomic.Int64
	var orders sync.WaitGroup
	for range orderCount {
		orders.Go(func() {
			startError := hub.StartRestore(context.Background(), restore.ReplacedDataName, testCaller, code.use)
			if startError == nil {
				begunCount.Add(1)
			} else if !errors.Is(startError, ErrBusy) {
				test.Errorf("an order gives %v, want %v", startError, ErrBusy)
			}
		})
	}
	orders.Wait()
	if begunCount.Load() != 1 || code.useCount.Load() != 1 {
		test.Errorf("of %d restores %d began and %d codes were used, want one each", orderCount, begunCount.Load(), code.useCount.Load())
	}
}

// AC-6, AC-11: the replaced data can be deleted, which is audited before it's gone, and it's audited too if
// it can't be.
func TestDeletingTheReplacedData(test *testing.T) {
	hub := newTestHub(test)
	if deleteError := hub.DeleteReplacedData(context.Background(), testCaller); !errors.Is(deleteError, restore.ErrNoReplacedData) {
		test.Errorf("without replaced data deleting gives %v, want %v", deleteError, restore.ErrNoReplacedData)
	}
	wantEntries := make([]audit.Entry, 0, 3)
	var folder string
	for _, isNoteMissing := range []bool{false, true} {
		folder = hub.addReplacedData(test, `{}`)
		if isNoteMissing {
			if removeError := os.Remove(filepath.Join(folder, "replaced.json")); removeError != nil {
				test.Fatal(removeError)
			}
		}
		deleteError := hub.DeleteReplacedData(context.Background(), testCaller)
		if _, isRefused := errors.AsType[*RefusedError](deleteError); !isRefused {
			test.Fatalf("with a damaged note, or without one (%t), deleting gives %v, want that it's refused", isNoteMissing, deleteError)
		}
		wantEntries = append(wantEntries, entryOf("replaced_data.deleted", restore.ReplacedDataName, audit.ResultFailure, map[string]any{"reason": deleteError.Error()}))
		if status := hub.status(test); status.ReplacedError == nil || status.ReplacedError.Error() != deleteError.Error() {
			test.Errorf("the status says %v of the replaced data, want %v", status.ReplacedError, deleteError)
		}
		if removeError := os.RemoveAll(folder); removeError != nil {
			test.Fatal(removeError)
		}
	}
	hub.addReplacedData(test, hub.goodNote())
	if status := hub.status(test); status.ReplacedError != nil || status.ReplacedRestorableError != nil || status.ReplacedData.HubVersion != "v0.0.9" || status.ReplacedData.Size < 1000 {
		test.Errorf("the status has the replaced data %+v (%v)", status.ReplacedData, status.ReplacedError)
	}
	if deleteError := hub.DeleteReplacedData(context.Background(), testCaller); deleteError != nil {
		test.Fatal(deleteError)
	}
	if _, inspectError := os.Stat(folder); !errors.Is(inspectError, os.ErrNotExist) || !errors.Is(hub.status(test).ReplacedError, restore.ErrNoReplacedData) {
		test.Errorf("the replaced data is still there (%v)", inspectError)
	}
	hub.checkEntries(test, append(wantEntries,
		entryOf("replaced_data.deleted", restore.ReplacedDataName, audit.ResultSuccess, map[string]any{"replacedAt": "2026-12-20T18:40:00Z", "hubVersion": "v0.0.9"}))...)
}

// AC-6: an error of the disk that only shows once the deletion was allowed is audited too.
func TestADeletionThatFailsIsAudited(test *testing.T) {
	if os.Geteuid() == 0 {
		test.Skip("root can look into every folder")
	}
	hub := newTestHub(test)
	// The hub can't tell the size of the data then.
	snapshots := filepath.Join(hub.addReplacedData(test, hub.goodNote()), "snapshots")
	if createError := os.Mkdir(snapshots, 0); createError != nil {
		test.Fatal(createError)
	}

	deleteError := hub.DeleteReplacedData(context.Background(), testCaller)

	if _, isRefused := errors.AsType[*RefusedError](deleteError); isRefused || !errors.Is(deleteError, os.ErrPermission) {
		test.Fatalf("deleting gives %v, want %v", deleteError, os.ErrPermission)
	}
	hub.checkEntries(test, entryOf("replaced_data.deleted", restore.ReplacedDataName, audit.ResultFailure, map[string]any{"reason": deleteError.Error()}))
}

// AC-6: without a word in the audit log, no data is restored or deleted. A backup is there by then, so it
// fails and says that.
func TestWithoutTheAuditLogNothingIsChanged(test *testing.T) {
	hub := newTestHub(test)
	hub.backUp(test)
	folder := hub.addReplacedData(test, hub.goodNote())
	if _, renameError := hub.auditDatabase.ExecContext(context.Background(), "ALTER TABLE audit_entries RENAME TO elsewhere"); renameError != nil {
		test.Fatal(renameError)
	}

	for _, dataName := range []string{testName, restore.ReplacedDataName} {
		if startError := hub.StartRestore(context.Background(), dataName, testCaller, (&goodCode{}).use); startError != nil {
			test.Fatal(startError)
		}
		failure := hub.waitUntilIdle(test).LastFailure
		if failure == nil || !strings.HasPrefix(failure.Cause.Error(), "writing the restore into the audit log") || hub.stopCount.Load() != 0 {
			test.Errorf("restoring %s: the failure is %+v, want that it isn't audited, and the hub was stopped %d times", dataName, failure, hub.stopCount.Load())
		}
	}
	if deleteError := hub.DeleteReplacedData(context.Background(), testCaller); deleteError == nil {
		test.Error("the replaced data was deleted without an entry")
	}
	if _, inspectError := os.Stat(folder); inspectError != nil {
		test.Errorf("the replaced data is gone: %v", inspectError)
	}
	if removeError := os.Remove(filepath.Join(hub.backupDirectory, testName)); removeError != nil {
		test.Fatal(removeError)
	}
	if startError := hub.StartBackup(context.Background(), testCaller); startError != nil {
		test.Fatal(startError)
	}
	status := hub.waitUntilIdle(test)
	if status.LastFailure == nil || !strings.HasPrefix(status.LastFailure.Cause.Error(), "the backup is in the folder, but") || len(status.Folder.Listing.Backups) != 1 {
		test.Errorf("the backup gives %+v, want that it's there and isn't audited", status)
	}
}

// AC-6: nothing begins, and nothing is deleted, without a user who has ordered it.
func TestNothingRunsWithoutACaller(test *testing.T) {
	hub := newTestHub(test)
	folder := hub.addReplacedData(test, hub.goodNote())
	code := &goodCode{}
	nobody := audit.Caller{}
	orderErrors := []error{
		hub.StartBackup(context.Background(), nobody),
		hub.StartRestore(context.Background(), restore.ReplacedDataName, nobody, code.use),
		hub.DeleteReplacedData(context.Background(), nobody),
	}
	for orderIndex, orderError := range orderErrors {
		if orderError == nil {
			test.Errorf("order %d of nobody is taken", orderIndex)
		}
	}
	if _, inspectError := os.Stat(folder); inspectError != nil || code.useCount.Load() != 0 || hub.status(test).Current != nil {
		test.Errorf("nobody's orders have changed something (%v)", inspectError)
	}
}
