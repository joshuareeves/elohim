package machines

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// EndRestoredTokens ends every enrollment token that is unused in a main database that was just
// restored, in the transaction that completes the restore. The database is from an earlier time,
// and doesn't know which of them were used since: those would work a second time. They count as
// used, which no clock changes, and as expired by now, which is what the page shows. IssueToken
// gives their machines a new one, and still knows the old one as the token before it. Unlike
// that, it audits nothing and wakes no dialer: the caller has an entry for the whole restore, and
// calls it before anything dials.
func EndRestoredTokens(ctx context.Context, transaction *sql.Tx, now time.Time) error {
	// One that ran out before keeps its time, but is ended too: the clock may be wrong now.
	_, updateError := transaction.ExecContext(ctx,
		"UPDATE machines SET token_used_at = ?, token_expires_at = min(token_expires_at, ?) WHERE token_used_at IS NULL", now.UnixMilli(), now.UnixMilli())
	if updateError != nil {
		return fmt.Errorf("ending all unused enrollment tokens: %w", updateError)
	}
	return nil
}

// AwaitAllAgents has every machine of a main database that was just restored count as one whose
// agent hasn't answered since (Machine.IsAwaitedSinceRestore), in the transaction that completes
// the restore. The dialer ends that for each at its first answered heartbeat, so call it before
// anything dials.
func AwaitAllAgents(ctx context.Context, transaction *sql.Tx) error {
	if _, updateError := transaction.ExecContext(ctx, "UPDATE machines SET awaited_since_restore = 1"); updateError != nil {
		return fmt.Errorf("marking all agents as awaited: %w", updateError)
	}
	return nil
}
