package hub

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"time"

	"elohim/internal/hub/accounts"
	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
	"elohim/internal/hub/machines"
	"elohim/internal/hub/restore"
)

// finishRestore finishes a restore that was interrupted while it moved the hub's data, or
// deletes what is left of one that never counted. After an error, the hub can't use its data.
func finishRestore(ctx context.Context, hubData *restore.HubData, logger *slog.Logger) error {
	wasUnfinished, finishError := hubData.FinishSwap(ctx)
	if finishError != nil {
		return finishError
	}
	if wasUnfinished {
		logger.Info("finished a restore that was interrupted")
	}
	if clearError := hubData.ClearAway(); clearError != nil {
		logger.Warn("couldn't delete what an interrupted restore left", "error", clearError)
	}
	return nil
}

// completeRestore does the hub's part of a restore, if this is the first start with the restored
// data, and reports whether it is. The databases have to be migrated, and nobody can have signed
// in yet. An interruption can leave the audit entry without the rest, and the next start then
// writes another one. Everything else is done once.
func completeRestore(
	ctx context.Context, hubData *restore.HubData, mainDatabase *sql.DB, auditLog *audit.Log, logger *slog.Logger,
) (wasRestored bool, completeError error) {
	awaited, awaitedError := hubData.AwaitedRestore()
	if awaitedError != nil || awaited == nil {
		return false, awaitedError
	}
	var isCompleted bool
	readError := mainDatabase.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM last_restore WHERE restore_id = ?)", awaited.ID).Scan(&isCompleted)
	if readError != nil {
		return false, fmt.Errorf("looking for the restore in the main database: %w", readError)
	}
	if isCompleted {
		return true, nil // an earlier start failed after it
	}
	if auditError := auditLog.Append(ctx, awaited.AuditEntry()); auditError != nil {
		return false, auditError
	}
	changeError := database.InTransaction(ctx, mainDatabase, func(transaction *sql.Tx) error {
		now := time.Now()
		if endError := accounts.EndRestoredSignIns(ctx, transaction, now, awaited.Order.CodeStep); endError != nil {
			return endError
		}
		if endError := machines.EndRestoredTokens(ctx, transaction, now); endError != nil {
			return endError
		}
		if awaitError := machines.AwaitAllAgents(ctx, transaction); awaitError != nil {
			return awaitError
		}
		return storeRestore(ctx, transaction, *awaited)
	})
	if changeError != nil {
		return false, fmt.Errorf("completing the restore: %w", changeError)
	}
	logger.Info("the hub's data was restored", "from", awaited.Content.BackupName, "created_at", awaited.Content.CreatedAt, "hub_version", awaited.Content.HubVersion)
	return true, nil
}

// storeRestore stores the restore as the last one, whose notice nobody has dismissed: the restored
// database can have an earlier one, with a dismissal.
func storeRestore(ctx context.Context, transaction *sql.Tx, completed restore.Restore) error {
	_, storeError := transaction.ExecContext(ctx, `
		INSERT INTO last_restore (id, restore_id, restored_at, backup_name, backup_created_at, backup_hub_version) VALUES (1, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET restore_id = excluded.restore_id, restored_at = excluded.restored_at, backup_name = excluded.backup_name,
			backup_created_at = excluded.backup_created_at, backup_hub_version = excluded.backup_hub_version, notice_dismissed_at = NULL`,
		completed.ID, completed.RestoredAt.UnixMilli(), completed.Content.BackupName, completed.Content.CreatedAt.UnixMilli(), completed.Content.HubVersion)
	if storeError != nil {
		return fmt.Errorf("storing what was restored: %w", storeError)
	}
	return nil
}
