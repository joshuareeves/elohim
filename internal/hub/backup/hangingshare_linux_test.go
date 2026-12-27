package backup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"elohim/internal/hub/vault/vaulttest"
)

// Tests of a share that hangs or is slow. They run on synctest's clock, which only goes on
// while everything waits, so that the times in them are exact on every machine.

// shareStandIn stands in for a share: its beforeOperation is FolderConfig.BeforeOperation.
type shareStandIn struct {
	// duration is how long each file operation takes.
	duration time.Duration
	answers  chan struct{}

	// mutex guards the fields below.
	mutex sync.Mutex
	// hangsFrom is the number of the first operation, from 1, that hangs, or 0. All later ones
	// hang too, until answer is called.
	hangsFrom int
	// operationCount is how many operations have begun, and waitingCount how many of them
	// haven't ended. maximumWaitingCount is the most that waited at the same time.
	operationCount, waitingCount, maximumWaitingCount int
}

func newShareStandIn(hangsFrom int, duration time.Duration) *shareStandIn {
	return &shareStandIn{duration: duration, hangsFrom: hangsFrom, answers: make(chan struct{})}
}

func (standIn *shareStandIn) beforeOperation() {
	standIn.mutex.Lock()
	standIn.operationCount++
	standIn.waitingCount++
	standIn.maximumWaitingCount = max(standIn.maximumWaitingCount, standIn.waitingCount)
	hangs := standIn.hangsFrom > 0 && standIn.operationCount >= standIn.hangsFrom
	standIn.mutex.Unlock()
	time.Sleep(standIn.duration)
	if hangs {
		<-standIn.answers
	}
	standIn.mutex.Lock()
	defer standIn.mutex.Unlock()
	standIn.waitingCount--
}

// begunCount returns how many operations have begun.
func (standIn *shareStandIn) begunCount() int {
	standIn.mutex.Lock()
	defer standIn.mutex.Unlock()
	return standIn.operationCount
}

// hangFrom has the operation with this number, and all later ones, hang.
func (standIn *shareStandIn) hangFrom(operationNumber int) {
	standIn.mutex.Lock()
	defer standIn.mutex.Unlock()
	standIn.hangsFrom = operationNumber
}

// answer has the share answer again, and waits until all that waited for it has ended.
func (standIn *shareStandIn) answer() {
	close(standIn.answers)
	synctest.Wait()
}

// checkCounts fails the test unless at most wantMaximum operations waited at the same time.
func (standIn *shareStandIn) checkCounts(test *testing.T, wantMaximum int) {
	test.Helper()
	standIn.mutex.Lock()
	defer standIn.mutex.Unlock()
	if standIn.maximumWaitingCount > wantMaximum {
		test.Errorf("%d file operations waited for the share at the same time, want at most %d", standIn.maximumWaitingCount, wantMaximum)
	}
}

// lasting returns how long operation takes.
func lasting(operation func()) time.Duration {
	startedAt := time.Now()
	operation()
	return time.Since(startedAt)
}

// checkLook looks at the folder, and fails the test unless that takes at most lookLimit and
// gives wantStuck.
func checkLook(test *testing.T, folder *Folder, wantStuck bool) View {
	test.Helper()
	var view View
	if duration := lasting(func() { view = lookAt(test, folder) }); duration > lookLimit {
		test.Errorf("a look took %s, want at most %s", duration, lookLimit)
	}
	if view.IsStuck != wantStuck {
		test.Errorf("a file operation is stuck: %t, want %t", view.IsStuck, wantStuck)
	}
	return view
}

// checkInUse fails the test unless the folder refuses a backup and the reading of one at
// once, without touching anything.
func checkInUse(test *testing.T, folder *Folder, hub testHub) {
	test.Helper()
	duration := lasting(func() {
		if _, backupError := folder.Backup(context.Background(), hub.config, true); !errors.Is(backupError, ErrInUse) {
			test.Errorf("the error of another backup is %v, want %v", backupError, ErrInUse)
		}
		if _, readError := folder.Read(context.Background(), testName, test.TempDir(), hub.config.KeyVault); !errors.Is(readError, ErrInUse) {
			test.Errorf("the error of reading a backup is %v, want %v", readError, ErrInUse)
		}
	})
	if duration != 0 {
		test.Errorf("the refusals took %s, want none", duration)
	}
}

// AC-1, AC-5: at whatever file operation the share hangs, a backup is refused after
// lookLimit, or fails after progressLimit. As long as the operation hangs, looks go on and
// others are refused. Once the share answers, nothing is left of the backup, and the next one
// succeeds without a restart.
func TestBackupOntoAShareThatHangs(test *testing.T) {
	hub := newTestHub(test)
	unusableCount, unansweredCount := 0, 0
	for hangsFrom, hasSucceeded := 1, false; !hasSucceeded; hangsFrom++ {
		fixture := newFolderFixture(test)
		fixture.config.DataDirectory = hub.config.DataDirectory
		synctest.Test(test, func(test *testing.T) {
			standIn := newShareStandIn(hangsFrom, 0)
			fixture.config.BeforeOperation = standIn.beforeOperation
			folder := fixture.open(test)
			var backupError error
			duration := lasting(func() { _, backupError = folder.Backup(context.Background(), hub.config, true) })
			switch {
			case backupError == nil:
				hasSucceeded = true
				return
			case errors.Is(backupError, ErrUnusable) && duration == lookLimit:
				unusableCount++
				checkLook(test, folder, false)
			case errors.Is(backupError, ErrUnanswered) && duration == progressLimit:
				unansweredCount++
				checkLook(test, folder, true)
				checkInUse(test, folder, hub)
			default:
				test.Errorf("operation %d hangs: after %s the backup's error is %v", hangsFrom, duration, backupError)
			}
			checkNoPath(test, backupError)
			standIn.checkCounts(test, 2)

			standIn.answer()
			if names := fileNames(test, fixture.config.Path); len(names) != 0 {
				test.Errorf("operation %d hung: the failed backup left %v", hangsFrom, names)
			}
			checkNoCopies(test, hub)
			checkLook(test, folder, false)
			if _, nextError := folder.Backup(context.Background(), hub.config, true); nextError != nil {
				test.Errorf("operation %d hung: the next backup fails: %v", hangsFrom, nextError)
			}
		})
	}
	// Those of a look, and those of the writing: three databases, and what is around them.
	if unusableCount < 5 || unansweredCount < 20 {
		test.Errorf("the share hung at %d operations of the look and at %d of the writing, so the test shows little", unusableCount, unansweredCount)
	}
}

// AC-1: the same for the reading of a backup.
func TestReadFromAShareThatHangs(test *testing.T) {
	hub := newTestHub(test)
	forged := newForgery(hub.config.KeyVault)
	unusableCount, unansweredCount := 0, 0
	for hangsFrom, hasSucceeded := 1, false; !hasSucceeded; hangsFrom++ {
		fixture, destination := newFolderFixture(test), test.TempDir()
		fixture.config.Path = forged.write(test)
		fixture.addMount("8:17", fixture.config.Path, "ext4")
		synctest.Test(test, func(test *testing.T) {
			standIn := newShareStandIn(hangsFrom, 0)
			fixture.config.BeforeOperation = standIn.beforeOperation
			folder := fixture.open(test)
			var readError error
			duration := lasting(func() { _, readError = folder.Read(context.Background(), testName, destination, hub.config.KeyVault) })
			switch {
			case readError == nil:
				hasSucceeded = true
				forged.checkDatabases(test, destination)
				return
			case errors.Is(readError, ErrUnusable) && duration == lookLimit:
				unusableCount++
			case errors.Is(readError, ErrUnanswered) && duration == progressLimit:
				unansweredCount++
				checkLook(test, folder, true)
				checkInUse(test, folder, hub)
			default:
				test.Errorf("operation %d hangs: after %s the error is %v", hangsFrom, duration, readError)
			}
			checkNoPath(test, readError)

			standIn.answer()
			if names := fileNames(test, destination); len(names) != 0 {
				test.Errorf("operation %d hung: the reading that was given up left %v", hangsFrom, names)
			}
			if _, nextError := folder.Read(context.Background(), testName, destination, hub.config.KeyVault); nextError != nil {
				test.Errorf("operation %d hung: the next reading fails: %v", hangsFrom, nextError)
			}
		})
	}
	if unusableCount < 5 || unansweredCount < 10 {
		test.Errorf("the share hung at %d operations of the look and at %d of the reading, so the test shows little", unusableCount, unansweredCount)
	}
}

// The hub's stop waits for nothing that is stuck on the share: a backup that is to stop ends
// at once if its file operation has hung for stopLimit, and otherwise after at most that.
func TestStopDuringABackupOntoAShareThatHangs(test *testing.T) {
	hub := newTestHub(test)
	for _, stopAfter := range []time.Duration{0, time.Second, 10 * time.Second} {
		for hangsFrom, hasSucceeded := 1, false; !hasSucceeded; hangsFrom++ {
			fixture := newFolderFixture(test)
			synctest.Test(test, func(test *testing.T) {
				standIn := newShareStandIn(hangsFrom, 0)
				fixture.config.BeforeOperation = standIn.beforeOperation
				folder := fixture.open(test)
				stopContext, stop := context.WithTimeout(context.Background(), stopAfter)
				defer stop()
				if stopAfter == 0 {
					// Not before the backup has begun, which would end it before its file.
					stopContext, stop = context.WithCancel(context.Background())
					defer stop()
					standInOperation := fixture.config.BeforeOperation
					folder.config.BeforeOperation = func() {
						if standIn.begunCount()+1 == hangsFrom {
							stop()
						}
						standInOperation()
					}
				}
				var backupError error
				duration := lasting(func() { _, backupError = folder.Backup(stopContext, hub.config, false) })
				hasSucceeded = backupError == nil
				isUnusable := errors.Is(backupError, ErrUnusable) && duration <= lookLimit
				if !hasSucceeded && !isUnusable && (!errors.Is(backupError, stopContext.Err()) || duration > max(stopAfter, stopLimit)) {
					test.Errorf("operation %d hangs: %s after the start, which is %s before the stop, the backup's error is %v", hangsFrom, duration, stopAfter, backupError)
				}
				standIn.answer()
				if names := fileNames(test, fixture.config.Path); !hasSucceeded && len(names) != 0 {
					test.Errorf("operation %d hung: the backup left %v", hangsFrom, names)
				}
				checkNoCopies(test, hub)
			})
		}
	}
}

// checkStopError fails the test unless stopError is wantError, that of a context, with a text
// that also says what was stopped.
func checkStopError(test *testing.T, stopError, wantError error) {
	test.Helper()
	if !errors.Is(stopError, wantError) || fmt.Sprint(stopError) == wantError.Error() {
		test.Errorf("the error is %v, want %v with what was stopped", stopError, wantError)
	}
}

// checkNotInUse fails the test if work on the folder goes on.
func checkNotInUse(test *testing.T, folder *Folder) {
	test.Helper()
	if _, useError := folder.beginUse(); useError != nil {
		test.Error("work on the folder goes on")
		return
	}
	folder.endUse()
}

// AC-5: a backup that is stopped while the share answers has deleted everything by the time
// that Backup returns, so that a normal stop of the hub leaves nothing. That the copies took
// longer than stopLimit doesn't count.
func TestStoppedBackupCleansUpBeforeItReturns(test *testing.T) {
	const operationDuration = 100 * time.Millisecond
	hub := newTestHub(test)
	hub.config.Now = func() time.Time {
		time.Sleep(stopLimit + time.Second)
		return testTime
	}
	for stopAfter, hasSucceeded := operationDuration/2, false; !hasSucceeded; stopAfter += operationDuration {
		fixture := newFolderFixture(test)
		synctest.Test(test, func(test *testing.T) {
			fixture.config.BeforeOperation = newShareStandIn(0, operationDuration).beforeOperation
			stopContext, stop := context.WithTimeout(context.Background(), stopAfter)
			defer stop()
			folder := fixture.open(test)
			_, backupError := folder.Backup(stopContext, hub.config, true)
			hasSucceeded = backupError == nil
			if names := fileNames(test, fixture.config.Path); !hasSucceeded && (!errors.Is(backupError, context.DeadlineExceeded) || len(names) != 0) {
				test.Errorf("stopped after %s: the error is %v, and %v is left", stopAfter, backupError, names)
			}
			checkNoCopies(test, hub)
			checkNotInUse(test, folder)
			time.Sleep(lookLimit) // in which the look that the backup began with ends
		})
	}
}

// AC-5: that also goes for a stop during a file operation that takes almost stopLimit: what
// follows it has the rest of stopLimit, counted from the stop.
func TestStopDuringALongOperation(test *testing.T) {
	const operationDuration, longDuration = 100 * time.Millisecond, stopLimit - 100*time.Millisecond
	hub := newTestHub(test)
	for longOperation, hasSucceeded := 1, false; !hasSucceeded; longOperation++ {
		fixture := newFolderFixture(test)
		synctest.Test(test, func(test *testing.T) {
			stopContext, stop := context.WithCancel(context.Background())
			defer stop()
			operationCount := 0
			fixture.config.BeforeOperation = func() {
				if operationCount++; operationCount != longOperation {
					time.Sleep(operationDuration)
					return
				}
				time.Sleep(longDuration - operationDuration)
				stop()
				time.Sleep(operationDuration)
			}
			folder := fixture.open(test)
			_, backupError := folder.Backup(stopContext, hub.config, true)
			hasSucceeded = backupError == nil
			if names := fileNames(test, fixture.config.Path); !hasSucceeded && len(names) != 0 {
				test.Errorf("stopped during operation %d: %v is left", longOperation, names)
			}
			if !hasSucceeded {
				checkStopError(test, backupError, context.Canceled)
			}
			checkNoCopies(test, hub)
			checkNotInUse(test, folder)
			time.Sleep(lookLimit) // in which the look that the backup began with ends
		})
	}
}

// The same for the reading of a backup. That the look before it took longer than stopLimit
// doesn't count.
func TestStoppedReadCleansUpBeforeItReturns(test *testing.T) {
	const operationDuration = 150 * time.Millisecond
	forged := newForgery(vaulttest.Open(test, nil))
	backupFolder := forged.write(test)
	for stopAfter, hasSucceeded := operationDuration/2, false; !hasSucceeded; stopAfter += operationDuration {
		fixture, destination := newFolderFixture(test), test.TempDir()
		fixture.config.Path = backupFolder
		synctest.Test(test, func(test *testing.T) {
			fixture.config.BeforeOperation = newShareStandIn(0, operationDuration).beforeOperation
			folder := fixture.open(test)
			lookDuration := lasting(func() { lookAt(test, folder) })
			if lookDuration <= stopLimit || lookDuration >= lookLimit {
				test.Fatalf("a look takes %s, so the test shows little", lookDuration)
			}
			stopContext, stop := context.WithTimeout(context.Background(), stopAfter)
			defer stop()
			_, readError := folder.Read(stopContext, testName, destination, forged.keyVault)
			if hasSucceeded = readError == nil; !hasSucceeded {
				checkStopError(test, readError, context.DeadlineExceeded)
				if names := fileNames(test, destination); len(names) != 0 {
					test.Errorf("stopped after %s: %v is left", stopAfter, names)
				}
			}
			checkNotInUse(test, folder)
			time.Sleep(lookLimit) // in which the look that the reading began with ends
		})
	}
}

// presentNames returns the same names as fileNames, to ask whether one is among them.
func presentNames(test *testing.T, folder string) map[string]struct{} {
	test.Helper()
	names := fileNames(test, folder)
	present := make(map[string]struct{}, len(names))
	for _, name := range names {
		present[name] = struct{}{}
	}
	return present
}

// hangingOnce returns what to call before each file operation, of which the one with the
// number hangsAt hangs until answers is closed. From then on it fails the test if anything
// new appears in folder, apart from what that operation itself did, or if a backup that this
// gave its name isn't deleted by the very next one.
func hangingOnce(test *testing.T, folder string, hangsAt int, answers <-chan struct{}) (beforeOperation func()) {
	test.Helper()
	operationCount := 0
	var namesBefore, namesAfter map[string]struct{}
	return func() {
		operationCount++
		switch {
		case operationCount < hangsAt:
		case operationCount == hangsAt:
			namesBefore = presentNames(test, folder)
			<-answers
		case operationCount == hangsAt+1:
			namesAfter = presentNames(test, folder)
		default:
			for _, name := range fileNames(test, folder) {
				_, wasThereBefore := namesBefore[name]
				_, wasThereAfter := namesAfter[name]
				if !wasThereAfter || !wasThereBefore && fileNamePattern.MatchString(name) {
					test.Errorf("operation %d hung, and before operation %d there is %s", hangsAt, operationCount, name)
				}
			}
		}
	}
}

// AC-5: a backup that was given up only cleans up once the share answers. Whatever hung, it
// neither gets its name nor a partial file afterwards.
func TestBackupThatWasGivenUpShowsNothingNew(test *testing.T) {
	hub := newTestHub(test)
	for hangsAt, hasSucceeded := 1, false; !hasSucceeded; hangsAt++ {
		fixture := newFolderFixture(test)
		synctest.Test(test, func(test *testing.T) {
			answers := make(chan struct{})
			fixture.config.BeforeOperation = hangingOnce(test, fixture.config.Path, hangsAt, answers)
			_, backupError := fixture.open(test).Backup(context.Background(), hub.config, false)
			hasSucceeded = backupError == nil
			close(answers)
			synctest.Wait()
			if names := fileNames(test, fixture.config.Path); !hasSucceeded && len(names) != 0 {
				test.Errorf("operation %d hung: the backup left %v", hangsAt, names)
			}
			checkNoCopies(test, hub)
		})
	}
}

// AC-5: the same for the reading of a backup that is to stop: by the time that the share
// answers, somebody else may use the destination.
func TestReadThatWasGivenUpShowsNothingNew(test *testing.T) {
	forged := newForgery(vaulttest.Open(test, nil))
	backupFolder := forged.write(test)
	for hangsAt, hasSucceeded := 1, false; !hasSucceeded; hangsAt++ {
		fixture, destination := newFolderFixture(test), test.TempDir()
		fixture.config.Path = backupFolder
		synctest.Test(test, func(test *testing.T) {
			answers := make(chan struct{})
			fixture.config.BeforeOperation = hangingOnce(test, destination, hangsAt, answers)
			stopContext, stop := context.WithTimeout(context.Background(), time.Second)
			defer stop()
			_, readError := fixture.open(test).Read(stopContext, testName, destination, forged.keyVault)
			hasSucceeded = readError == nil
			close(answers)
			synctest.Wait()
			if hasSucceeded {
				return
			}
			checkStopError(test, readError, context.DeadlineExceeded)
			if names := fileNames(test, destination); len(names) != 0 {
				test.Errorf("operation %d hung: the reading left %v", hangsAt, names)
			}
		})
	}
}

// writeApart is the second half of Backup for a test about it alone: beforeOperation is called
// before each of its file operations.
func writeApart(test *testing.T, folder *Folder, hub testHub, beforeOperation func()) error {
	test.Helper()
	copies, copyError := makeCopies(context.Background(), hub.config, false)
	use, useError := folder.beginUse()
	if prepareError := errors.Join(copyError, useError); prepareError != nil {
		test.Fatal(prepareError)
	}
	use.beforeOperation = beforeOperation
	return folder.runApart(context.Background(), use, func(workContext context.Context) error {
		_, workError := copies.write(workContext, use)
		return workError
	})
}

// AC-1: a share that is slow but answers doesn't fail a backup, however long that takes in
// all.
func TestBackupOntoASlowShare(test *testing.T) {
	hub, fixture := newTestHub(test), newFolderFixture(test)
	synctest.Test(test, func(test *testing.T) {
		duration := lasting(func() {
			if writeError := writeApart(test, fixture.open(test), hub, newShareStandIn(0, progressLimit-time.Second).beforeOperation); writeError != nil {
				test.Errorf("the backup fails: %v", writeError)
			}
		})
		if duration < 10*progressLimit {
			test.Errorf("the backup took %s, too short to show anything", duration)
		}
	})
}

// AC-5: when the last file operation of a backup ends just before the backup is given up, or at
// the very same moment, either it succeeds, or it's gone.
func TestBackupThatEndsAsItIsGivenUp(test *testing.T) {
	hub, operationCount := newTestHub(test), 0
	countedError := writeApart(test, newFolderFixture(test).open(test), hub, func() { operationCount++ })
	if countedError != nil {
		test.Fatal(countedError)
	}
	successCount := 0
	const attemptCount = 50
	for attempt := range attemptCount {
		fixture := newFolderFixture(test)
		synctest.Test(test, func(test *testing.T) {
			remainingCount := operationCount
			writeError := writeApart(test, fixture.open(test), hub, func() {
				if remainingCount--; remainingCount == 0 {
					time.Sleep(progressLimit - time.Duration(attempt%2))
				}
			})
			synctest.Wait()
			names := fileNames(test, fixture.config.Path)
			if writeError == nil {
				successCount++
			}
			if writeError == nil != slices.Equal(names, []string{testName}) || writeError != nil && (!errors.Is(writeError, ErrUnanswered) || len(names) != 0) {
				test.Errorf("the backup's error is %v, and the folder has %v", writeError, names)
			}
		})
	}
	if successCount == 0 || successCount == attemptCount {
		test.Errorf("%d of %d backups succeeded, so the test shows only one side", successCount, attemptCount)
	}
}

// AC-5: a backup is either given up or successful, whichever comes first, and one that has
// ended leaves nothing that would count as stuck.
func TestUseIsDecidedOnce(test *testing.T) {
	folder := newFolderFixture(test).open(test)
	beginUse := func() *folderUse {
		use, useError := folder.beginUse()
		if useError != nil {
			test.Fatal(useError)
		}
		return use
	}
	successful := beginUse()
	if finishError := successful.finish(); finishError != nil || folder.giveUp(successful) || folder.isStuck {
		test.Errorf("a use that has succeeded (%v) can still be given up", finishError)
	}
	folder.endUse()
	failed := beginUse()
	folder.endUse()
	if folder.giveUp(failed) || folder.isStuck {
		test.Error("a use that has ended counts as stuck")
	}
	givenUp := beginUse()
	if !folder.giveUp(givenUp) || !folder.isStuck || givenUp.finish() == nil {
		test.Error("a use that was given up doesn't count as stuck, or can still succeed")
	}
	folder.endUse()
	if folder.isStuck {
		test.Error("a use that was given up and has ended still counts as stuck")
	}
}

// AC-1: a look takes at most lookLimit wherever the share hangs, and says then or at the
// next look that the folder doesn't answer. Any number of looks, also at the same time, leave
// one file operation waiting. Once the share answers, the next look has the backups.
func TestLookAtAShareThatHangs(test *testing.T) {
	keyVault := vaulttest.Open(test, nil)
	hangCount := 0
	for hangsFrom, hasEnded := 1, false; !hasEnded; hangsFrom++ {
		fixture := newFolderFixture(test)
		addForgery(test, fixture.config.Path, newForgery(keyVault), testTime)
		synctest.Test(test, func(test *testing.T) {
			standIn := newShareStandIn(hangsFrom, 0)
			fixture.config.BeforeOperation = standIn.beforeOperation
			folder := fixture.open(test)
			if view := checkLook(test, folder, false); view.State == StateUsable {
				hasEnded = true
				return
			}
			hangCount++
			var looks sync.WaitGroup
			for range 50 {
				looks.Go(func() {
					for range 20 {
						if view := checkLook(test, folder, false); view.State != StateUnanswered || len(view.Listing.Backups) != 0 {
							test.Errorf("operation %d hangs: the folder %s, want that it doesn't answer", hangsFrom, view.State)
						}
					}
				})
			}
			looks.Wait()
			standIn.checkCounts(test, 1)
			standIn.answer()
			if view := checkLook(test, folder, false); view.State != StateUsable || len(view.Listing.Backups) != 1 || view.IsListingOld {
				test.Errorf("operation %d hung: afterwards a look has %+v, want the backup", hangsFrom, view)
			}
		})
	}
	if hangCount < 10 {
		test.Errorf("the share hung at %d operations, so the test shows little", hangCount)
	}
}

// AC-1: a folder that answers, but has more to list than lookLimit allows, isn't one that
// doesn't answer. Whoever asks every few seconds, as the page does, gets the list as soon as
// it's complete, and keeps it while the next look goes on.
func TestLookAtASlowShareWithManyBackups(test *testing.T) {
	const backupCount = 100
	fixture, forged := newFolderFixture(test), newForgery(vaulttest.Open(test, nil))
	forged.shrink()
	for backupIndex := range backupCount {
		addForgery(test, fixture.config.Path, forged, testTime.Add(time.Duration(backupIndex)*time.Hour))
	}
	synctest.Test(test, func(test *testing.T) {
		fixture.config.BeforeOperation = newShareStandIn(0, 20*time.Millisecond).beforeOperation
		folder := fixture.open(test)
		var counts []int
		for range 10 {
			view := checkLook(test, folder, false)
			if view.State != StateUsable {
				test.Errorf("the folder %s, want it usable", view.State)
			}
			if count := len(view.Listing.Backups); len(counts) == 0 || counts[len(counts)-1] != count {
				counts = append(counts, count)
			}
			time.Sleep(5 * time.Second)
		}
		if !slices.Equal(counts, []int{0, backupCount}) {
			test.Errorf("one after the other, the looks have %v backups, want none and then always %d", counts, backupCount)
		}
		if view := checkLook(test, folder, false); !view.IsListingOld {
			test.Error("a look that hasn't ended doesn't say that its list is an older one")
		}
		time.Sleep(time.Minute) // in which that look ends
	})
}

// AC-1: a folder that stops answering in the middle of its list doesn't answer, although its
// state was known.
func TestLookAtAShareThatHangsInItsList(test *testing.T) {
	fixture := newFolderFixture(test)
	addForgery(test, fixture.config.Path, newForgery(vaulttest.Open(test, nil)), testTime)
	synctest.Test(test, func(test *testing.T) {
		standIn := newShareStandIn(0, 0)
		fixture.config.BeforeOperation = standIn.beforeOperation
		folder := fixture.open(test)
		if view := checkLook(test, folder, false); view.State != StateUsable {
			test.Fatalf("the folder %s", view.State)
		}
		standIn.hangFrom(2*standIn.begunCount() - 1) // the second last one of the next look
		if view := checkLook(test, folder, false); view.State != StateUnanswered || view.HasFreeSize {
			test.Errorf("the look has %+v, want only that the folder doesn't answer", view)
		}
		standIn.answer()
	})
}

// A look ends at once with the context of whoever asked, and goes on for the others.
func TestLookEndsWithItsContext(test *testing.T) {
	fixture := newFolderFixture(test)
	synctest.Test(test, func(test *testing.T) {
		fixture.config.BeforeOperation = newShareStandIn(0, 200*time.Millisecond).beforeOperation
		folder := fixture.open(test)
		cancelledContext, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		var looks sync.WaitGroup
		looks.Go(func() {
			duration := lasting(func() {
				if _, lookError := folder.Look(cancelledContext); !errors.Is(lookError, context.DeadlineExceeded) {
					test.Errorf("the error is %v, want that of the context", lookError)
				}
			})
			if duration != time.Second {
				test.Errorf("the look ended after %s, want 1s", duration)
			}
		})
		time.Sleep(100 * time.Millisecond) // so that it joins the other one
		if view := checkLook(test, folder, false); view.State != StateUsable || view.IsListingOld {
			test.Errorf("the look has %+v, want it complete", view)
		}
		looks.Wait()
	})
}

// AC-1: while a file is written, it's stored on its disk again and again. If all of it were
// stored at the end, that alone could take longer than progressLimit on a slow disk.
func TestWritingStoresInParts(test *testing.T) {
	use, operationCount := newTestUse(test.TempDir()), 0
	use.beforeOperation = func() { operationCount++ }
	file, createError := use.createFile(filepath.Join(use.folder, "file"))
	if createError != nil {
		test.Fatal(createError)
	}
	const chunkCount = 100
	operationCount = 0
	for range chunkCount {
		if _, writeError := file.Write(make([]byte, 1<<20)); writeError != nil {
			test.Fatal(writeError)
		}
	}
	if syncCount := operationCount - chunkCount; syncCount != chunkCount/16 {
		test.Errorf("100 MiB were stored in %d parts, want one each 16 MiB", syncCount)
	}
	details, inspectError := os.Stat(filepath.Join(use.folder, "file"))
	if closeError := errors.Join(inspectError, file.Close()); closeError != nil || details.Size() != chunkCount<<20 {
		test.Errorf("the file has %d bytes (%v)", details.Size(), closeError)
	}
}
