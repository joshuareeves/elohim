package machines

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
	"elohim/internal/shared/version"
)

// UpdateTimeout is how long after its request an update has failed unless the
// agent reports the target version, by the hub's clock.
const UpdateTimeout = 10 * time.Minute

// UpdateOffer is the release that the hub can update agents to, with what an
// agent needs to fetch and check it.
type UpdateOffer struct {
	// Version is the release's version without a "v", e.g. "0.3.0".
	Version string
	// Manifest and ManifestSignature are the files as they were signed.
	Manifest          []byte
	ManifestSignature []byte
	// ReleaseFilesURL and AgentImageRepository are the settings of those
	// names, each empty when it has no value.
	ReleaseFilesURL      string
	AgentImageRepository string
	// ReleaseRedirectServers is the setting of that name.
	ReleaseRedirectServers []string
}

// UpdateOrder is an update that was requested and recorded, for the dialer to
// tell the machine's agent about.
type UpdateOrder struct {
	// ID is the update's, a lower-cased rand.Text.
	ID          string
	RequestedAt time.Time
	Offer       UpdateOffer
}

// UpdateRefusal is the fixed code, in the audit log, of why a request to
// update a machine was refused.
type UpdateRefusal string

const (
	// RefusalNoVerifiedRelease means the hub has no verified release.
	RefusalNoVerifiedRelease UpdateRefusal = "noVerifiedRelease"
	// RefusalNotUp means the machine's state isn't StateUp.
	RefusalNotUp UpdateRefusal = "notUp"
	// RefusalVersionUnknown means the hub has no report of the machine's agent.
	RefusalVersionUnknown UpdateRefusal = "versionUnknown"
	// RefusalAlreadyOnRelease means the agent runs the hub's release.
	RefusalAlreadyOnRelease UpdateRefusal = "alreadyOnRelease"
	// RefusalUpdateInProgress means the machine's last update hasn't ended.
	RefusalUpdateInProgress UpdateRefusal = "updateInProgress"
)

// UpdateRefusedError is returned (wrapped) by RequestUpdate for a machine
// that can't be updated now.
type UpdateRefusedError struct {
	Refusal UpdateRefusal
}

func (refusedError *UpdateRefusedError) Error() string {
	return fmt.Sprintf("the machine can't be updated now: %s", refusedError.Refusal)
}

// RequestUpdate records that the machine's agent is to be updated to offer,
// the hub's current release, or nil if it has no verified one, and has the
// dialer tell the agent. What becomes of it shows in the machine's
// UpdateStatus: the agent may still refuse. sourceIP is the caller's address,
// for the audit entry ("" if unknown).
//
// It returns an error wrapping ErrNotFound if no machine has this ID, and one
// wrapping an *UpdateRefusedError, which is audited as a failure, if the
// machine can't be updated now. Of several requests at once one is recorded
// and the others are refused: the checks and the change are one transaction.
func (registry *Registry) RequestUpdate(ctx context.Context, machineID string, offer *UpdateOffer, sourceIP string) error {
	// Before the row, as in List: a machine that is up has its report stored.
	// Only an enrolled machine is ever ConnectionUp, so that is StateUp.
	connection := registry.dialer.Connections()[machineID]
	// As precise as it's stored.
	now := registry.now().Truncate(time.Millisecond)
	entry := audit.Entry{
		ActorType: audit.ActorAnonymous, Action: "machine.update_requested", TargetType: "machine", TargetID: machineID, SourceIP: sourceIP,
	}
	var order UpdateOrder
	requestError := database.InTransaction(ctx, registry.mainDatabase, func(transaction *sql.Tx) error {
		// The first statement is a write that changes nothing, so the
		// transaction holds the write lock and no other request can come
		// between the checks and the change.
		var address string
		var port int
		var agentVersion sql.NullString
		var last storedUpdate
		scanError := transaction.QueryRowContext(ctx, `
			UPDATE machines SET update_id = update_id WHERE id = ?
			RETURNING address, port, display_name, agent_version, update_id, update_target_version, update_requested_at, update_ended_at, update_failure`,
			machineID).
			Scan(&address, &port, &entry.TargetName, &agentVersion, &last.id, &last.targetVersion, &last.requestedAt, &last.endedAt, &last.failure)
		if errors.Is(scanError, sql.ErrNoRows) {
			return ErrNotFound
		}
		if scanError != nil {
			return fmt.Errorf("reading the machine: %w", scanError)
		}
		isOverdue := last.goesOn() && last.isOverdue(now)
		switch {
		case offer == nil:
			return &UpdateRefusedError{Refusal: RefusalNoVerifiedRelease}
		case connection.statusAt(address, port) != ConnectionUp:
			return &UpdateRefusedError{Refusal: RefusalNotUp}
		case !agentVersion.Valid:
			return &UpdateRefusedError{Refusal: RefusalVersionUnknown}
		case RunsRelease(agentVersion.String, offer.Version):
			return &UpdateRefusedError{Refusal: RefusalAlreadyOnRelease}
		case last.goesOn() && !isOverdue:
			return &UpdateRefusedError{Refusal: RefusalUpdateInProgress}
		}
		if isOverdue {
			// The dialer hasn't recorded it yet, and couldn't once it's
			// replaced.
			if endError := endUpdate(ctx, transaction, registry.auditLog, machineID, last.id.String, UpdateTimedOut, now); endError != nil {
				return endError
			}
		}
		order = UpdateOrder{ID: strings.ToLower(rand.Text()), RequestedAt: now, Offer: *offer}
		_, updateError := transaction.ExecContext(ctx, `
			UPDATE machines SET update_id = ?, update_target_version = ?, update_requested_at = ?, update_ended_at = NULL, update_failure = NULL
			WHERE id = ?`, order.ID, offer.Version, now.UnixMilli(), machineID)
		if updateError != nil {
			return fmt.Errorf("storing the update: %w", updateError)
		}
		entry.Result = audit.ResultSuccess
		entry.Details = map[string]any{"updateId": order.ID, "targetVersion": offer.Version}
		return registry.auditLog.Append(ctx, entry)
	})
	if refused, isRefused := errors.AsType[*UpdateRefusedError](requestError); isRefused {
		entry.Result = audit.ResultFailure
		entry.Details = map[string]any{"cause": string(refused.Refusal)}
		if appendError := registry.auditLog.Append(ctx, entry); appendError != nil {
			return fmt.Errorf("auditing a refused update: %w", appendError)
		}
	}
	if requestError != nil {
		return fmt.Errorf("requesting an update: %w", requestError)
	}
	registry.dialer.SendUpdate(machineID, order)
	return nil
}

// RunsRelease reports whether agentVersion, the version in an agent's report,
// is the build of releaseVersion, a release's version without its "v". A
// version that isn't a release, such as "dev", is the build of none.
func RunsRelease(agentVersion, releaseVersion string) bool {
	agentRelease, versionError := version.Release(agentVersion)
	return versionError == nil && agentRelease == releaseVersion
}

// EndUpdate records the outcome of the machine's update updateID at now: that
// it succeeded, with UpdateFailureNone, or why it failed. It's audited with
// the change, once: nothing happens if the update has an outcome already or
// another one has replaced it.
func EndUpdate(
	ctx context.Context, mainDatabase *sql.DB, auditLog *audit.Log, machineID, updateID string, failure UpdateFailure, now time.Time,
) error {
	return database.InTransaction(ctx, mainDatabase, func(transaction *sql.Tx) error {
		return endUpdate(ctx, transaction, auditLog, machineID, updateID, failure, now)
	})
}

// endUpdate is EndUpdate in a transaction of the caller's.
func endUpdate(
	ctx context.Context, transaction *sql.Tx, auditLog *audit.Log, machineID, updateID string, failure UpdateFailure, now time.Time,
) error {
	var displayName, targetVersion string
	scanError := transaction.QueryRowContext(ctx, `
		UPDATE machines SET update_ended_at = ?, update_failure = ? WHERE id = ? AND update_id = ? AND update_ended_at IS NULL
		RETURNING display_name, update_target_version`,
		now.UnixMilli(), sql.NullString{String: string(failure), Valid: failure != UpdateFailureNone}, machineID, updateID).
		Scan(&displayName, &targetVersion)
	if errors.Is(scanError, sql.ErrNoRows) {
		return nil
	}
	if scanError != nil {
		return fmt.Errorf("storing the outcome of an update of machine %s: %w", machineID, scanError)
	}
	entry := audit.Entry{
		ActorType:  audit.ActorSystem,
		Action:     "machine.update_succeeded",
		TargetType: "machine",
		TargetID:   machineID,
		TargetName: displayName,
		Result:     audit.ResultSuccess,
		Details:    map[string]any{"updateId": updateID, "targetVersion": targetVersion},
	}
	if failure != UpdateFailureNone {
		entry.Action, entry.Result, entry.Details["reason"] = "machine.update_failed", audit.ResultFailure, string(failure)
	}
	return auditLog.Append(ctx, entry)
}

// storedUpdate is a machine's last update as its row holds it.
type storedUpdate struct {
	id, targetVersion    sql.NullString
	requestedAt, endedAt sql.NullInt64
	failure              sql.NullString
}

// goesOn reports whether there is an update without a recorded outcome.
func (update storedUpdate) goesOn() bool {
	return update.id.Valid && !update.endedAt.Valid
}

// requestTime is when the update was requested. There must be one.
func (update storedUpdate) requestTime() time.Time {
	return time.UnixMilli(update.requestedAt.Int64)
}

// isOverdue reports whether the update has had its time at now.
func (update storedUpdate) isOverdue(now time.Time) bool {
	return IsUpdateOverdue(update.requestTime(), now)
}

// isRunning reports whether there is an update that still has time at now and
// whose target an agent of agentVersion doesn't run.
func (update storedUpdate) isRunning(agentVersion string, now time.Time) bool {
	return update.goesOn() && !update.isOverdue(now) && !RunsRelease(agentVersion, update.targetVersion.String)
}

// failedAt is when an update that failed did, also if the dialer hasn't
// recorded yet that its time is over.
func (update storedUpdate) failedAt() time.Time {
	if update.endedAt.Valid {
		return time.UnixMilli(update.endedAt.Int64)
	}
	return update.requestTime().Add(UpdateTimeout)
}

// IsUpdateOverdue reports whether an update requested at requestedAt has had
// its time at now: if its agent isn't on the target version, it failed with
// UpdateTimedOut.
func IsUpdateOverdue(requestedAt, now time.Time) bool {
	return now.Sub(requestedAt) >= UpdateTimeout
}

// UpdateState is where a machine's agent stands against the hub's release,
// with the values of the API's MachineUpdateState.
type UpdateState string

const (
	// UpdateAvailable means the agent's version differs from the hub's release.
	UpdateAvailable UpdateState = "available"
	// UpdateRunning means an update was requested and hasn't ended.
	UpdateRunning UpdateState = "updating"
	// UpdateFailed means the last update failed, and neither the agent nor the
	// hub's release has changed that since.
	UpdateFailed UpdateState = "failed"
)

// UpdateStatus is a machine's update state as List returns it.
type UpdateStatus struct {
	State UpdateState
	// TargetVersion is the release's version without a "v": of the one
	// available, or the one the update was or is to.
	TargetVersion string
	// RequestedAt is when the update was requested; the zero time for
	// UpdateAvailable.
	RequestedAt time.Time
	// Failure is set only for UpdateFailed.
	Failure UpdateFailure
}

// updateStatusOf is the one place a machine's update state is decided, from
// its last update, the version its agent reported, the hub's verified release
// and the time, so nothing stale is ever stored. It returns nil when there is
// no state to show: without a verified release ("") or a report (""), and for
// an agent that runs the release with no update to another one going on.
//
// An update past its time counts as failed before the dialer has recorded it,
// and one whose target the agent runs as ended.
func updateStatusOf(last storedUpdate, agentVersion, releaseVersion string, now time.Time) *UpdateStatus {
	if releaseVersion == "" || agentVersion == "" {
		return nil
	}
	if last.id.Valid && !RunsRelease(agentVersion, last.targetVersion.String) {
		status := UpdateStatus{State: UpdateRunning, TargetVersion: last.targetVersion.String, RequestedAt: last.requestTime()}
		failure := knownUpdateFailure(last.failure.String)
		if last.goesOn() {
			if !last.isOverdue(now) {
				return &status
			}
			failure = UpdateTimedOut
		}
		if failure != UpdateFailureNone && status.TargetVersion == releaseVersion {
			status.State, status.Failure = UpdateFailed, failure
			return &status
		}
	}
	if RunsRelease(agentVersion, releaseVersion) {
		return nil
	}
	return &UpdateStatus{State: UpdateAvailable, TargetVersion: releaseVersion}
}

// knownUpdateFailure returns the stored code, or UpdateFailureOther for one
// that this hub doesn't know, as after going back to an older version of it.
func knownUpdateFailure(stored string) UpdateFailure {
	failure := UpdateFailure(stored)
	if _, isKnown := updateFailures[failure]; isKnown || failure == UpdateFailureNone {
		return failure
	}
	return UpdateFailureOther
}
