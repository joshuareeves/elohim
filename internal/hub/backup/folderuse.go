package backup

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"
)

const (
	// progressLimit is how long a backup, or the reading or deleting of one, waits for one
	// file operation before it has failed.
	progressLimit = 60 * time.Second
	// stopLimit is how long one that is to stop gets to delete what it has written, and how
	// long one of its file operations may take then before it counts as one that hangs.
	stopLimit = 2 * time.Second
)

// ErrUnanswered is for a backup, or the reading or deleting of one, that was given up because
// a file operation didn't end within progressLimit.
var ErrUnanswered = fmt.Errorf("the folder of the backups hasn't answered for %d seconds", int(progressLimit.Seconds()))

// folderUse is one use of the folder of the backups: a look at it, a backup, or the reading or
// deleting of one. Each of its file operations goes through run, those on the hub's own disk
// too, so that whoever waits for the use can tell whether it gets on.
type folderUse struct {
	// folder is the path of the folder.
	folder string
	// beforeOperation is FolderConfig.BeforeOperation.
	beforeOperation func()
	startedAt       time.Time
	// lastProgress is when a file operation last ended, or runApart began, in nanoseconds since
	// startedAt.
	lastProgress atomic.Int64
	// isDecided is whether the use has succeeded or was given up, whichever came first
	// (finish, Folder.giveUp).
	isDecided atomic.Bool
}

func newFolderUse(folder string, beforeOperation func()) *folderUse {
	return &folderUse{folder: folder, beforeOperation: beforeOperation, startedAt: time.Now()}
}

// run runs one file operation, which may hang. Of an error of package os it leaves out the
// path (WithoutPath).
func (use *folderUse) run(operation func() error) error {
	use.beforeOperation()
	operationError := operation()
	use.endSilence()
	return WithoutPath(operationError)
}

// endSilence has silence count from now.
func (use *folderUse) endSilence() {
	use.lastProgress.Store(int64(time.Since(use.startedAt)))
}

// silence returns for how long no file operation has ended.
func (use *folderUse) silence() time.Duration {
	return time.Since(use.startedAt) - time.Duration(use.lastProgress.Load())
}

// finish is the last step of a use that has succeeded. It returns an error if the use was
// given up before. Whatever it made has to be deleted then, since whoever waited for it was
// told that it failed.
func (use *folderUse) finish() error {
	if !use.isDecided.CompareAndSwap(false, true) {
		return fmt.Errorf("it was given up: %w", context.Canceled)
	}
	return nil
}

// ErrInUse is for a backup, or the reading or deleting of one, that is refused because an
// earlier one goes on: it may have been given up, and still be waiting for a share that hangs.
var ErrInUse = errors.New("an earlier backup or restore hasn't finished with the folder of the backups yet")

// beginUse returns the one use that Backup, Read and DeletePartialFiles may have of the
// folder at a time. It ends with endUse or runApart.
func (folder *Folder) beginUse() (*folderUse, error) {
	folder.mutex.Lock()
	defer folder.mutex.Unlock()
	if folder.currentUse != nil {
		return nil, ErrInUse
	}
	folder.currentUse = newFolderUse(folder.config.Path, folder.config.BeforeOperation)
	return folder.currentUse, nil
}

func (folder *Folder) endUse() {
	folder.mutex.Lock()
	defer folder.mutex.Unlock()
	folder.currentUse, folder.isStuck = nil, false
}

// giveUp has the use count as failed, although its work goes on, and reports whether it did.
// It didn't if the work has ended, or only has to say so.
func (folder *Folder) giveUp(use *folderUse) bool {
	folder.mutex.Lock()
	defer folder.mutex.Unlock()
	if folder.currentUse != use || !use.isDecided.CompareAndSwap(false, true) {
		return false
	}
	folder.isStuck = true
	return true
}

// runApart runs work, the file operations of use, and returns its error. It waits only as
// long as they get on: if one doesn't end within progressLimit, it returns ErrUnanswered.
// Once ctx has ended, it waits only for stopLimit more, and not even that if one operation has
// taken that long. Its error then wraps that of ctx.
//
// Work that was given up goes on until its operation ends. Its context has ended by then, and
// it has to check that before each step that others can see, so that it only cleans up. Until
// it has ended, beginUse refuses another use, so there is never more than one such goroutine.
//
// This is an exception to docs/standards/quality.md §7, by which somebody waits for every
// goroutine. docs/specs/m2/backup.md makes it for a backup, the reading of one, the deleting of
// partial files at the start, and a look (joinLook): nothing can end a file operation on a
// share that hangs, and neither the hub's stop nor anything else is to wait for it.
func (folder *Folder) runApart(ctx context.Context, use *folderUse, work func(workContext context.Context) error) error {
	// What came before, such as the copies for a backup, was no file operation of work.
	use.endSilence()
	workContext, cancelWork := context.WithCancel(ctx)
	ended := make(chan error, 1) // buffered, since nobody may receive from it any more
	go func() {
		defer cancelWork()
		workError := work(workContext)
		// Before the result, so that whoever gets it can use the folder again.
		folder.endUse()
		ended <- workError
	}()

	timer := time.NewTimer(progressLimit)
	defer timer.Stop()
	stopped := ctx.Done()
	var stoppedAt time.Time
	for {
		select {
		case workError := <-ended:
			return workError
		case <-stopped:
			stopped, stoppedAt = nil, time.Now() // nil, so that this happens only once
		case <-timer.C:
		}
		remainingTime := progressLimit - use.silence()
		if !stoppedAt.IsZero() {
			remainingTime = stopLimit - max(use.silence(), time.Since(stoppedAt))
		}
		if remainingTime > 0 {
			timer.Reset(remainingTime)
			continue
		}
		if !folder.giveUp(use) {
			return <-ended
		}
		cancelWork()
		if contextError := ctx.Err(); contextError != nil {
			return fmt.Errorf("waiting for the folder of the backups: %w", contextError)
		}
		return ErrUnanswered
	}
}
