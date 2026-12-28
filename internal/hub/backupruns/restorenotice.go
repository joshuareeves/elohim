package backupruns

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
	"elohim/internal/hub/restore"
)

// ErrUnknownNotice is for dismissing the notice about a restore that isn't the hub's last one.
var ErrUnknownNotice = errors.New("the hub's last restore is another one")

// RestoreNotice is what the hub says about its last restore until an Admin dismisses it. Before
// anybody has signed in, only DataFrom and IsReplacedData may be given out.
type RestoreNotice struct {
	// RestoreID tells the restore from every other one.
	RestoreID string
	// DataFrom is the time of the restored data.
	DataFrom time.Time
	// IsReplacedData is whether it's the data that an earlier restore had replaced, and not a backup.
	IsReplacedData bool
}

// RestoreNotice returns the notice about the hub's last restore, or nil if there was none, or an Admin
// has dismissed it. It only reads the database, not the folder of the backups.
func (runner *Runner) RestoreNotice(ctx context.Context) (*RestoreNotice, error) {
	notice := &RestoreNotice{}
	var dataName string
	var createdAt int64
	readError := runner.config.MainDatabase.QueryRowContext(ctx,
		"SELECT restore_id, backup_name, backup_created_at FROM last_restore WHERE notice_dismissed_at IS NULL").
		Scan(&notice.RestoreID, &dataName, &createdAt)
	if errors.Is(readError, sql.ErrNoRows) {
		return nil, nil
	}
	if readError != nil {
		return nil, fmt.Errorf("reading what the hub was restored to: %w", readError)
	}
	notice.DataFrom, notice.IsReplacedData = time.UnixMilli(createdAt).UTC(), dataName == restore.ReplacedDataName
	return notice, nil
}

// DismissRestoreNotice ends the notice about the restore with this ID for everybody, and audits it as
// caller's doing. It does nothing if somebody else was faster. It returns ErrUnknownNotice if the
// hub's last restore is another one: whoever saw the notice hasn't seen the one that there is now.
func (runner *Runner) DismissRestoreNotice(ctx context.Context, restoreID string, caller audit.Caller) error {
	dismissError := database.InTransaction(ctx, runner.config.MainDatabase, func(transaction *sql.Tx) error {
		// A write that changes nothing, so the transaction holds the write lock before it reads
		// (database.InTransaction).
		var dataName string
		var createdAt int64
		var isDismissed bool
		readError := transaction.QueryRowContext(ctx, `
			UPDATE last_restore SET restore_id = restore_id WHERE restore_id = ?
			RETURNING backup_name, backup_created_at, notice_dismissed_at IS NOT NULL`, restoreID).
			Scan(&dataName, &createdAt, &isDismissed)
		if errors.Is(readError, sql.ErrNoRows) {
			return ErrUnknownNotice
		}
		if readError != nil {
			return fmt.Errorf("reading the last restore: %w", readError)
		}
		if isDismissed {
			return nil
		}
		if _, updateError := transaction.ExecContext(ctx, "UPDATE last_restore SET notice_dismissed_at = ?", runner.config.Now().UnixMilli()); updateError != nil {
			return fmt.Errorf("storing the dismissal: %w", updateError)
		}
		return runner.config.AuditLog.Append(ctx, audit.Entry{
			Action: "restore_notice.dismissed", TargetType: "backup", TargetName: dataName, Result: audit.ResultSuccess,
			Details: map[string]any{"createdAt": time.UnixMilli(createdAt).UTC().Format(time.RFC3339)},
		}.By(caller))
	})
	if dismissError != nil {
		return fmt.Errorf("dismissing the notice about a restore: %w", dismissError)
	}
	return nil
}
