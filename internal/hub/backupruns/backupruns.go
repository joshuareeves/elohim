// Package backupruns runs what is ordered on the page for backups: a backup, a restore, or the
// deleting of the data that a restore replaced (docs/specs/m2/backup.md). Only one of them runs at a
// time. A backup and a restore go on in the background, and Runner.Status says how they stand.
//
// The work itself is that of the packages backup and restore. A restore ends here with data that is
// ready to take the place of the hub's: package hub then closes the databases, swaps the data and
// starts again.
package backupruns

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/backup"
	"elohim/internal/hub/restore"
	"elohim/internal/hub/settings"
	"elohim/internal/hub/vault"
)

var (
	// ErrBusy is for a backup, a restore or a deletion that is refused because another one goes on,
	// or because the hub is stopping.
	ErrBusy = errors.New("a backup or a restore is running")
	// ErrUnknownData is for restoring a backup that isn't in the folder, or replaced data that isn't
	// there. It doesn't repeat the name.
	ErrUnknownData = errors.New("there is no such backup")
)

// RefusedError is returned for a restore, or a deletion, that the state of the data or of the hub
// doesn't allow. Nothing was done, and no code was used up. Its text says why, and what a client sent
// isn't in it.
type RefusedError struct {
	reason error
}

// Error implements error.
func (refusedError *RefusedError) Error() string { return refusedError.reason.Error() }

// Unwrap returns the error of package backup or restore.
func (refusedError *RefusedError) Unwrap() error { return refusedError.reason }

// Kind is what a Run is.
type Kind string

// The kinds.
const (
	KindBackup  Kind = "backup"
	KindRestore Kind = "restore"
)

// Run is a backup or a restore.
type Run struct {
	Kind      Kind
	StartedAt time.Time
	// DataName is the name of the backup that is restored, or restore.ReplacedDataName. It's empty
	// for a backup.
	DataName string
}

// Failure is a run that has failed.
type Failure struct {
	Run
	FailedAt time.Time
	// Cause never names a path in the folder of the backups. It can be a *restore.NoSpaceError.
	Cause error
}

// ReadyRestore is a restore whose data is ready for restore.HubData.Swap. The hub's audit log has its
// entry already.
type ReadyRestore struct {
	Run
	Source *restore.Source
	Order  restore.Order
}

// Failed returns the restore as one that has failed at that time because of cause.
func (readyRestore *ReadyRestore) Failed(failedAt time.Time, cause error) *Failure {
	return &Failure{Run: readyRestore.Run, FailedAt: failedAt, Cause: cause}
}

// Config is what NewRunner needs of the hub.
type Config struct {
	// Folder is the folder of the backups, which lives as long as the process.
	Folder *backup.Folder
	// Data is the hub's data, whose methods nobody else may call while the runner works.
	Data          *restore.HubData
	DataDirectory string
	// InContainer is whether the hub runs in the container of its image.
	InContainer  bool
	MainDatabase *sql.DB
	KeyVault     *vault.Vault
	Settings     *settings.Store
	AuditLog     *audit.Log
	// HubVersion is version.String().
	HubVersion string
	// LastFailure is a run that has failed before the hub started again within its process, or nil.
	LastFailure *Failure
	// StopHub has the hub stop, once a restore is ready. Runner.Stop then returns the restore.
	StopHub func()
	Now     func() time.Time
	Logger  *slog.Logger
}

// Runner runs the backups and restores of one start of the hub. It's safe for concurrent use.
type Runner struct {
	config Config
	// workContext ends when the hub stops, and with it the work in the background.
	workContext context.Context
	cancelWork  context.CancelFunc
	// reservations counts who has reserved the runner, for Stop to wait on.
	reservations sync.WaitGroup

	// mutex guards the fields below.
	mutex sync.Mutex
	// isReserved is whether something runs, or is about to (reserve).
	isReserved bool
	// current is what runs, or nil.
	current *Run
	// lastFailure is the last run if it has failed, and otherwise nil.
	lastFailure *Failure
	// ready is the restore that the hub stops for, or nil.
	ready *ReadyRestore
}

// NewRunner returns a runner whose work ends early once ctx does. The caller calls Stop before it
// closes the databases.
func NewRunner(ctx context.Context, config Config) *Runner {
	workContext, cancelWork := context.WithCancel(ctx)
	return &Runner{config: config, workContext: workContext, cancelWork: cancelWork, lastFailure: config.LastFailure}
}

// Stop ends what runs, waits for it, and has everything refused from then on. It returns the restore
// that the hub has stopped for, or nil. A backup, or the reading of one, ends within seconds, on a
// share that hangs too.
func (runner *Runner) Stop() *ReadyRestore {
	runner.mutex.Lock()
	runner.cancelWork()
	runner.mutex.Unlock()
	runner.reservations.Wait()
	runner.mutex.Lock()
	defer runner.mutex.Unlock()
	return runner.ready
}

// reserve has everything else refused until release, or until the run that start begins has ended. It
// returns ErrBusy if something else has done so, or if the hub is stopping.
func (runner *Runner) reserve() error {
	runner.mutex.Lock()
	defer runner.mutex.Unlock()
	if runner.isReserved || runner.workContext.Err() != nil {
		return ErrBusy
	}
	runner.isReserved = true
	runner.reservations.Add(1)
	return nil
}

// release ends a reservation without a run. Nothing may work with the databases for it after that, since
// Stop no longer waits.
func (runner *Runner) release() {
	runner.mutex.Lock()
	defer runner.mutex.Unlock()
	runner.isReserved = false
	runner.reservations.Done()
}

// start runs work in the background, for whoever has the reservation, which ends with it. It's the
// goroutine that Stop waits for, and that has work's context end.
func (runner *Runner) start(kind Kind, dataName string, work func(ctx context.Context, run Run) *Failure) {
	run := Run{Kind: kind, StartedAt: runner.config.Now(), DataName: dataName}
	runner.mutex.Lock()
	runner.current, runner.lastFailure = &run, nil
	runner.mutex.Unlock()
	go func() {
		defer runner.reservations.Done()
		failure := work(runner.workContext, run)
		runner.mutex.Lock()
		defer runner.mutex.Unlock()
		if runner.ready != nil {
			return // it goes on until the hub has stopped
		}
		runner.current, runner.lastFailure, runner.isReserved = nil, failure, false
	}()
}

// fail logs and audits a run that has failed because of cause, and returns the failure. entryFor
// returns the audit entry.
func (runner *Runner) fail(ctx context.Context, run Run, caller audit.Caller, cause error, entryFor func(cause error) audit.Entry) *Failure {
	if ctx.Err() != nil {
		cause = fmt.Errorf("the hub was stopped: %w", cause)
	}
	runner.config.Logger.Warn("a backup or a restore failed", "kind", string(run.Kind), "user_id", caller.UserID, "error", cause)
	runner.auditFailure(ctx, entryFor(cause))
	return &Failure{Run: run, FailedAt: runner.config.Now(), Cause: cause}
}

// auditFailure adds the entry about something that has failed to the audit log, also if ctx has ended.
// If that fails too, it's only logged: whoever has asked for it is told of the first failure.
func (runner *Runner) auditFailure(ctx context.Context, entry audit.Entry) {
	if auditError := runner.config.AuditLog.Append(context.WithoutCancel(ctx), entry); auditError != nil {
		runner.config.Logger.Error("couldn't write a failure into the audit log", "action", entry.Action, "error", auditError)
	}
}

// StartBackup begins a backup of the hub in the background, with the metric history if the setting
// for that is on now. It returns ErrBusy, or the errors of backup.Folder.CheckWritable. Whatever
// fails later is in Status. Each failure but ErrBusy is in the audit log as caller's doing.
func (runner *Runner) StartBackup(ctx context.Context, caller audit.Caller) error {
	if callerError := caller.Check(); callerError != nil {
		return callerError
	}
	if reserveError := runner.reserve(); reserveError != nil {
		return reserveError
	}
	values, prepareError := runner.config.Settings.Get(ctx)
	if prepareError == nil {
		prepareError = runner.config.Folder.CheckWritable(ctx)
	}
	if prepareError != nil {
		runner.auditFailure(ctx, backupFailureEntry(caller, values.BackupIncludesMetricHistory, prepareError))
		runner.release()
		return prepareError
	}
	runner.start(KindBackup, "", func(ctx context.Context, run Run) *Failure {
		return runner.backUp(ctx, run, caller, values.BackupIncludesMetricHistory)
	})
	return nil
}

// createdAction is the action of the audit entries about backups.
const createdAction = "backup.created"

func (runner *Runner) backUp(ctx context.Context, run Run, caller audit.Caller, includesHistory bool) *Failure {
	file, backupError := runner.config.Folder.Backup(ctx, backup.Config{
		DataDirectory: runner.config.DataDirectory, KeyVault: runner.config.KeyVault, HubVersion: runner.config.HubVersion, Now: runner.config.Now,
	}, includesHistory)
	if backupError == nil {
		// Only now is its name known. The backup is there, also if the hub is stopping.
		auditError := runner.config.AuditLog.Append(context.WithoutCancel(ctx), audit.Entry{
			Action: createdAction, TargetType: "backup", TargetName: file.Name, Result: audit.ResultSuccess,
			Details: map[string]any{"size": file.Size, "includesMetricHistory": includesHistory},
		}.By(caller))
		if auditError == nil {
			return nil
		}
		backupError = fmt.Errorf("the backup is in the folder, but the audit log couldn't be written: %w", auditError)
	}
	return runner.fail(ctx, run, caller, backupError, func(cause error) audit.Entry { return backupFailureEntry(caller, includesHistory, cause) })
}

// backupFailureEntry returns the audit entry about a backup that failed, or couldn't begin, because of
// cause.
func backupFailureEntry(caller audit.Caller, includesHistory bool, cause error) audit.Entry {
	return audit.Entry{
		Action: createdAction, TargetType: "backup", Result: audit.ResultFailure,
		Details: map[string]any{"reason": cause.Error(), "includesMetricHistory": includesHistory},
	}.By(caller)
}

// StartRestore begins to restore the backup called dataName, or the replaced data
// (restore.ReplacedDataName), in the background. It only takes data for which the hub has the master
// key. Once the data is ready, it calls Config.StopHub.
//
// useCode uses up the code that caller gave for the restore and returns its time step. It's called
// once, and only if nothing but the code can keep the restore from beginning. Its error is returned as
// it is, and is for useCode to audit. The others are ErrBusy and backup.ErrInUse, ErrUnknownData, and a
// *RefusedError. Whatever fails later is in Status. Each failure but ErrBusy and ErrUnknownData is in
// the audit log as caller's doing.
func (runner *Runner) StartRestore(ctx context.Context, dataName string, caller audit.Caller, useCode func() (codeStep int64, useError error)) error {
	if callerError := caller.Check(); callerError != nil {
		return callerError
	}
	if reserveError := runner.reserve(); reserveError != nil {
		return reserveError
	}
	// nil for a backup, which is only read in the background.
	source, findError := runner.findData(ctx, dataName)
	if findError != nil {
		// An unknown name is only what a client sent. It's no failure of a restore.
		if !errors.Is(findError, ErrUnknownData) {
			runner.auditFailure(ctx, restore.FailureEntry(dataName, restore.Order{Caller: &caller}, findError))
		}
		runner.release()
		return findError
	}
	codeStep, codeError := useCode()
	if codeError != nil {
		runner.release()
		return codeError
	}
	order := restore.Order{Caller: &caller, CodeStep: codeStep}
	runner.start(KindRestore, dataName, func(ctx context.Context, run Run) *Failure { return runner.restore(ctx, run, source, order) })
	return nil
}

// findData returns an error unless the hub can restore the data called dataName, as far as that shows
// before a backup is read. For the replaced data it returns the source, and nil for a backup.
func (runner *Runner) findData(ctx context.Context, dataName string) (*restore.Source, error) {
	if dataName == restore.ReplacedDataName {
		source, sourceError := runner.config.Data.ReplacedSource(ctx, nil)
		if errors.Is(sourceError, restore.ErrNoReplacedData) {
			return nil, ErrUnknownData
		}
		if sourceError == nil {
			sourceError = runner.config.Data.CheckSwappable(source)
		}
		if sourceError != nil {
			return nil, &RefusedError{reason: sourceError}
		}
		return source, nil
	}
	file, inspectError := runner.config.Folder.Inspect(ctx, dataName)
	switch {
	case errors.Is(inspectError, fs.ErrNotExist):
		return nil, ErrUnknownData
	case errors.Is(inspectError, backup.ErrInUse):
		return nil, inspectError
	case inspectError == nil:
		inspectError = file.CheckRestorable(runner.config.KeyVault.MasterKeyID())
	}
	if inspectError != nil {
		return nil, &RefusedError{reason: inspectError}
	}
	return nil, nil
}

// restore gets the data ready and has the hub stop. source is nil for a backup.
func (runner *Runner) restore(ctx context.Context, run Run, source *restore.Source, order restore.Order) *Failure {
	source, prepareError := runner.prepare(ctx, run.DataName, source, order)
	if prepareError != nil {
		return runner.fail(ctx, run, *order.Caller, prepareError, func(cause error) audit.Entry { return restore.FailureEntry(run.DataName, order, cause) })
	}
	runner.config.Logger.Info("the hub stops and starts again with restored data", "user_id", order.Caller.UserID)
	runner.mutex.Lock()
	runner.ready = &ReadyRestore{Run: run, Source: source, Order: order}
	runner.mutex.Unlock()
	runner.config.StopHub()
	return nil
}

// prepare reads the backup called dataName, unless source is there already, and adds the restore to the
// audit log that it is about to replace.
func (runner *Runner) prepare(ctx context.Context, dataName string, source *restore.Source, order restore.Order) (*restore.Source, error) {
	if source == nil {
		var readError error
		if source, readError = runner.config.Data.ReadBackup(ctx, runner.config.Folder, dataName, runner.config.KeyVault); readError != nil {
			return nil, readError
		}
		if checkError := runner.config.Data.CheckSwappable(source); checkError != nil {
			return nil, errors.Join(checkError, runner.config.Data.ClearAway())
		}
	}
	if auditError := runner.config.AuditLog.Append(ctx, source.AuditEntry(order)); auditError != nil {
		return nil, errors.Join(fmt.Errorf("writing the restore into the audit log: %w", auditError), runner.config.Data.ClearAway())
	}
	return source, nil
}

// DeleteReplacedData deletes the data that the last restore replaced. It returns once that is done, and
// audits it as caller's doing, before anything is gone. The errors are ErrBusy and
// restore.ErrNoReplacedData, a *RefusedError if nothing was deleted, such as for a damaged note, and
// whatever fails on the way, after which the hub's next start goes on with it. Each but the first two
// is in the audit log as a failure of caller's.
func (runner *Runner) DeleteReplacedData(ctx context.Context, caller audit.Caller) error {
	if callerError := caller.Check(); callerError != nil {
		return callerError
	}
	if reserveError := runner.reserve(); reserveError != nil {
		return reserveError
	}
	defer runner.release()
	deleteError := runner.deleteReplacedData(ctx, caller)
	if deleteError != nil && !errors.Is(deleteError, restore.ErrNoReplacedData) {
		runner.auditFailure(ctx, restore.DeletionFailureEntry(caller, deleteError))
	}
	return deleteError
}

// deleteReplacedData is DeleteReplacedData for whoever has the reservation. It doesn't audit a failure.
func (runner *Runner) deleteReplacedData(ctx context.Context, caller audit.Caller) error {
	checkError := runner.config.Data.CheckReplacedDeletable()
	if errors.Is(checkError, restore.ErrNoReplacedData) {
		return checkError
	}
	if checkError != nil {
		return &RefusedError{reason: checkError}
	}
	replacedData, findError := restore.FindReplacedData(runner.config.DataDirectory)
	if findError != nil {
		return findError
	}
	if auditError := runner.config.AuditLog.Append(ctx, replacedData.DeletionEntry(&caller)); auditError != nil {
		return auditError
	}
	return runner.config.Data.DeleteReplacedData()
}

// Status is what the page for backups shows.
type Status struct {
	InContainer bool
	Folder      backup.View
	// MasterKeyID is the ID of the hub's master key, for backup.File.CheckRestorable.
	MasterKeyID string
	// HistorySize is the size of the hub's metric history in bytes, as a backup would have it now.
	HistorySize int64
	// ReplacedData is the data that the last restore replaced, unless ReplacedError is set.
	ReplacedData restore.ReplacedData
	// ReplacedError is restore.ErrNoReplacedData, or why the hub can't use the replaced data.
	ReplacedError error
	// ReplacedRestorableError is why StartRestore would refuse the replaced data, or nil. It only
	// counts if ReplacedError is nil. It names no path.
	ReplacedRestorableError error
	// Current is what runs, or nil.
	Current *Run
	// LastFailure is the last run if it has failed, and otherwise nil. It's forgotten when the hub's
	// process ends.
	LastFailure *Failure
}

// Status looks at the folder of the backups, which takes at most a few seconds, and says how the rest
// stands. Call it only when somebody looks at the page (backup.Folder.Look). The only errors are those
// of ctx and of the hub's own disk.
func (runner *Runner) Status(ctx context.Context) (Status, error) {
	status := Status{InContainer: runner.config.InContainer, MasterKeyID: runner.config.KeyVault.MasterKeyID()}
	// Before the look: of a backup that ends meanwhile, the status then says that it still runs, and not
	// that it has ended without a file in the list.
	runner.mutex.Lock()
	status.Current, status.LastFailure = runner.current, runner.lastFailure
	runner.mutex.Unlock()
	var lookError error
	if status.Folder, lookError = runner.config.Folder.Look(ctx); lookError != nil {
		return Status{}, lookError
	}
	history, inspectError := os.Stat(filepath.Join(runner.config.DataDirectory, "metrics.db"))
	if inspectError != nil {
		return Status{}, fmt.Errorf("reading the size of the metric history: %w", inspectError)
	}
	status.HistorySize = history.Size()
	// In this order: if the data is deleted meanwhile, the second one says that there is none.
	status.ReplacedRestorableError = runner.config.Data.CheckReplacedRestorable(ctx)
	status.ReplacedData, status.ReplacedError = restore.FindReplacedData(runner.config.DataDirectory)
	if errors.Is(status.ReplacedError, fs.ErrNotExist) {
		status.ReplacedError = restore.ErrNoReplacedData // it was deleted between two looks
	}
	return status, nil
}

// LastRestore returns which data the hub was last restored to, or nil if it never was.
func (runner *Runner) LastRestore(ctx context.Context) (*restore.Content, error) {
	var createdAt int64
	content := &restore.Content{}
	readError := runner.config.MainDatabase.QueryRowContext(ctx, "SELECT backup_name, backup_created_at, backup_hub_version FROM last_restore").
		Scan(&content.BackupName, &createdAt, &content.HubVersion)
	if errors.Is(readError, sql.ErrNoRows) {
		return nil, nil
	}
	if readError != nil {
		return nil, fmt.Errorf("reading what the hub was restored to: %w", readError)
	}
	content.CreatedAt = time.UnixMilli(createdAt).UTC()
	return content, nil
}
