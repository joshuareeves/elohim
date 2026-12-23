package accounts

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
)

const (
	// AllowanceLifetime is how long an allowance (AllowSignIns) lasts at most.
	AllowanceLifetime = 2 * time.Minute
	// MaximumAllowanceFailures is how many failed sign-ins end an allowance.
	MaximumAllowanceFailures = 5
)

// addressAllowedAction is the action of the audit entry for an allowance.
const addressAllowedAction = "address.allowed"

// The details of the audit entry for a sign-in that counted for an allowance.
const (
	// waitSkippedDetail is on every one that would otherwise have had to wait.
	waitSkippedDetail = "waitSkipped"
	// clientGoneDetail is on a failed one whose client gave up, so that nobody
	// was told whether the password was right.
	clientGoneDetail = "clientGone"
)

// AllowSignIns lets sign-ins from address skip the waits that failed attempts
// cause, at the password and at the code, but neither of these nor the hashing
// queue. It's how the command "login allow", in a process of its own, gets a user
// past the waits while the hub runs. It ends after AllowanceLifetime, with the first
// sign-in from the address that succeeds as a whole, or after
// MaximumAllowanceFailures at either step, and begins afresh if the address has an
// allowance already.
//
// address must have the form in which the hub records its callers' addresses: IPv4
// as such, never in IPv6 form, and without a zone. It stands for itself only, also
// if it's in an IPv6 network whose failures are counted together.
func (store *Store) AllowSignIns(ctx context.Context, address string) error {
	allowError := database.InTransaction(ctx, store.mainDatabase, func(transaction *sql.Tx) error {
		now := store.now()
		// Those that are over go too: nothing else deletes them.
		_, deleteError := transaction.ExecContext(ctx, "DELETE FROM sign_in_allowances WHERE address = ? OR created_at <= ? OR created_at > ?",
			address, now.Add(-AllowanceLifetime).UnixMilli(), now.UnixMilli())
		if deleteError != nil {
			return fmt.Errorf("deleting earlier allowances: %w", deleteError)
		}
		_, insertError := transaction.ExecContext(ctx, "INSERT INTO sign_in_allowances (address, id, created_at, failure_count) VALUES (?, ?, ?, 0)",
			address, strings.ToLower(rand.Text()), now.UnixMilli())
		if insertError != nil {
			return fmt.Errorf("storing the allowance: %w", insertError)
		}
		return store.auditLog.Append(ctx, audit.Entry{
			ActorType: audit.ActorSystem, Action: addressAllowedAction, TargetType: "address", TargetID: address, Result: audit.ResultSuccess,
		})
	})
	if allowError != nil {
		return fmt.Errorf("allowing sign-ins from %s: %w", address, allowError)
	}
	return nil
}

// findAllowance returns the ID of the address's allowance, or "" if there is none.
// It only reads. An allowance from the future is over: the clock was set back, and it
// could last for long.
func (store *Store) findAllowance(ctx context.Context, sourceIP string) (allowanceID string, readError error) {
	now := store.now()
	readError = store.mainDatabase.QueryRowContext(ctx,
		"SELECT id FROM sign_in_allowances WHERE address = ? AND failure_count < ? AND created_at > ? AND created_at <= ?",
		sourceIP, MaximumAllowanceFailures, now.Add(-AllowanceLifetime).UnixMilli(), now.UnixMilli()).Scan(&allowanceID)
	if errors.Is(readError, sql.ErrNoRows) {
		return "", nil
	}
	if readError != nil {
		return "", fmt.Errorf("looking for an allowance: %w", readError)
	}
	return allowanceID, nil
}

// useAllowance counts a password or a code from sourceIP as a failure of the
// address's allowance, and returns the allowance's ID, or "" if there is none. It
// counts before anyone knows whether it fails, as the limits do, so that no more than
// MaximumAllowanceFailures get through at the same time. A successful sign-in deletes
// the allowance; call takeBackAllowance for what is no failure either.
func (store *Store) useAllowance(ctx context.Context, sourceIP string) (allowanceID string, useError error) {
	// Every sign-in comes here, also during a wait, so it only reads unless there is
	// an allowance: a write would keep others from writing.
	allowanceID, readError := store.findAllowance(ctx, sourceIP)
	if readError != nil && ctx.Err() != nil {
		// The client has gone. Its attempt still counts, as one without an allowance.
		return "", nil
	}
	if readError != nil || allowanceID == "" {
		return "", readError
	}
	// Also for a client that has gone, or it could try without being counted.
	updateResult, updateError := store.mainDatabase.ExecContext(context.WithoutCancel(ctx),
		"UPDATE sign_in_allowances SET failure_count = failure_count + 1 WHERE id = ? AND failure_count < ?", allowanceID, MaximumAllowanceFailures)
	if updateError != nil {
		return "", fmt.Errorf("counting a sign-in with an allowance: %w", updateError)
	}
	updatedRows, countError := updateResult.RowsAffected()
	if countError != nil {
		return "", fmt.Errorf("counting a sign-in with an allowance: %w", countError)
	}
	if updatedRows == 0 {
		// Other sign-ins have ended it since it was read.
		return "", nil
	}
	return allowanceID, nil
}

// takeBackAttempt makes the attempt count as no failure, neither for the limits nor
// for the allowance that it used, if any.
func (store *Store) takeBackAttempt(ctx context.Context, attempt passwordAttempt) {
	attempt.takeBack()
	store.takeBackAllowance(ctx, attempt.allowanceID, attempt.sourceIP)
}

// takeBackAllowance gives the allowance the failure back that useAllowance counted
// for it, unless allowanceID is "" or the allowance has ended.
func (store *Store) takeBackAllowance(ctx context.Context, allowanceID, sourceIP string) {
	if allowanceID == "" {
		return
	}
	// By its ID: a new allowance for the address has a count of its own.
	_, updateError := store.mainDatabase.ExecContext(context.WithoutCancel(ctx),
		"UPDATE sign_in_allowances SET failure_count = failure_count - 1 WHERE id = ?", allowanceID)
	if updateError != nil {
		// The caller has a result of its own to return. This error costs one of the
		// allowance's failures, and the command gives new ones.
		store.logger.Warn("a sign-in that didn't fail still counts for its allowance", "source_ip", sourceIP, "error", updateError)
	}
}

// endAllowance deletes the allowance of sourceIP, if it has one, in the transaction
// that begins a session for a sign-in from there.
func endAllowance(ctx context.Context, transaction *sql.Tx, sourceIP string) error {
	if _, deleteError := transaction.ExecContext(ctx, "DELETE FROM sign_in_allowances WHERE address = ?", sourceIP); deleteError != nil {
		return fmt.Errorf("ending the address's allowance: %w", deleteError)
	}
	return nil
}
