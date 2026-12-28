package agents

import (
	"context"
	"crypto/x509"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"elohim/internal/hub/database"
	"elohim/internal/hub/machines"
)

// certificateRole says what a stored agent certificate is to its machine.
type certificateRole string

const (
	// roleCurrent is the machine's current certificate: the one its agent is
	// known, or was last told, to hold.
	roleCurrent certificateRole = "current"
	// rolePending is a certificate a renewal issued that the agent hasn't
	// presented yet. Until it does the hub accepts both: the certificate may
	// not have arrived. The first handshake that presents it promotes it to
	// current (promotePending), and the one it replaces is no longer
	// accepted.
	rolePending certificateRole = "pending"
)

// storedCertificate is a certificate the hub issued to a machine and still
// accepts from it.
type storedCertificate struct {
	role        certificateRole
	certificate *x509.Certificate
	// presented says the agent has presented the certificate in a verified
	// handshake, so it is known to have arrived.
	presented bool
}

// machineFacts is what the dialer knows about a machine before it dials:
// where its agent is, and what the agent may present. It never holds the
// token's hash.
type machineFacts struct {
	id          string
	displayName string
	// address is the registered hostname or IP, in stored form.
	address string
	port    int
	// certificates are the certificates accepted from the agent: its current
	// one and, after a renewal, the pending one. Empty until the machine is
	// enrolled.
	certificates   []storedCertificate
	tokenExpiresAt time.Time
	// tokenSpent says the token was used, or ended by a refused enrollment
	// on an enrolled machine or by a restore of the hub.
	tokenSpent bool
	// tokenRejected says an enrollment with the token was refused. Only a
	// machine that isn't enrolled has it stored.
	tokenRejected bool
}

// current returns the machine's current certificate; found is false when
// the hub has issued it none.
func (facts machineFacts) current() (current storedCertificate, found bool) {
	for _, stored := range facts.certificates {
		if stored.role == roleCurrent {
			return stored, true
		}
	}
	return storedCertificate{}, false
}

// enrolled reports whether the machine's agent is known to hold its current
// certificate: it has presented it in a verified handshake. A certificate
// that was issued and never seen since doesn't make a machine enrolled: it
// may not have arrived.
func (facts machineFacts) enrolled() bool {
	current, found := facts.current()
	return found && current.presented
}

// newestIssueTime returns when the newest certificate that is stored for the
// machine was issued, to the second; the zero time without any.
func (facts machineFacts) newestIssueTime() time.Time {
	var newest time.Time
	for _, stored := range facts.certificates {
		if issuedAt := stored.certificate.NotBefore; issuedAt.After(newest) {
			newest = issuedAt
		}
	}
	return newest
}

// awaitsConfirmation reports whether the hub issued the machine a
// certificate that its agent hasn't presented yet, with no rejection since.
// Either the agent comes back with the certificate, or it comes back
// pending, its enrollment interrupted, and is refused for its used token.
func (facts machineFacts) awaitsConfirmation() bool {
	current, found := facts.current()
	return found && !current.presented && !facts.tokenRejected
}

// expectsEnrollment reports whether an agent may enroll now: the machine
// holds a token that is unused, unexpired and not rejected. That is so for a
// machine awaiting its first enrollment, and for an enrolled one that was
// given a new token.
func (facts machineFacts) expectsEnrollment(now time.Time) bool {
	return !facts.tokenSpent && !facts.tokenRejected && now.Before(facts.tokenExpiresAt)
}

// asksPendingAgent reports whether a pending agent, one presenting a
// certificate from outside the agent CA, is asked for its token: when an
// enrollment is expected, and when one may have been interrupted. In the
// second case the token is used and the answer is a refusal, which is how
// an interrupted enrollment becomes a rejected token.
func (facts machineFacts) asksPendingAgent(now time.Time) bool {
	return facts.expectsEnrollment(now) || facts.awaitsConfirmation()
}

// dialed reports whether the hub dials the machine now. An enrolled machine
// always is: nothing about a token takes it offline. Any other is dialed
// only while an agent could still enroll or confirm an enrollment, so an
// expired or rejected token stops the dialing until a new one is issued.
func (facts machineFacts) dialed(now time.Time) bool {
	return facts.enrolled() || facts.asksPendingAgent(now)
}

// errAddressChanged is returned by storeFinding for a machine that isn't at the
// dialed address and port any more.
var errAddressChanged = errors.New("the machine has another address or port now")

// errAddressUnknown is why an attempt ends when the hub can't read whether the
// machine still is at the dialed address and port.
var errAddressUnknown = errors.New("the machine's address can't be read")

// storeFinding runs store, which writes something that an attempt to reach
// machine found out, in a transaction on elohim.db. Nothing is written, and the
// error is errAddressChanged, if the machine's address or port isn't the one
// that was dialed any more: the change can't come between the check and the
// write. Use it for whatever an attempt stores about a machine, except for what
// it finishes after a change (attemptUntilMoved).
//
// The dialer is woken for such a machine. That is for a wake-up that was lost,
// as the registry wakes it after every change: the attempt then still ends.
func (dialer *Dialer) storeFinding(ctx context.Context, machine machineFacts, store func(transaction *sql.Tx) error) error {
	storeError := database.InTransaction(ctx, dialer.mainDatabase, func(transaction *sql.Tx) error {
		// A write that changes nothing, so the transaction holds the write
		// lock from here on (database.InTransaction).
		confirmation, confirmError := transaction.ExecContext(ctx,
			"UPDATE machines SET id = id WHERE id = ? AND address = ? AND port = ?", machine.id, machine.address, machine.port)
		if confirmError != nil {
			return fmt.Errorf("checking the address of machine %s: %w", machine.id, confirmError)
		}
		confirmedRows, countError := confirmation.RowsAffected()
		if countError != nil {
			return fmt.Errorf("checking the address of machine %s: %w", machine.id, countError)
		}
		if confirmedRows == 0 {
			return errAddressChanged
		}
		return store(transaction)
	})
	if errors.Is(storeError, errAddressChanged) {
		dialer.Wake(machine.id)
	}
	return storeError
}

// isAtDialedAddress reports whether the machine's address and port still are
// the ones that were dialed.
func isAtDialedAddress(ctx context.Context, mainDatabase *sql.DB, machine machineFacts) (bool, error) {
	var isThere bool
	scanError := mainDatabase.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM machines WHERE id = ? AND address = ? AND port = ?)",
		machine.id, machine.address, machine.port).Scan(&isThere)
	if scanError != nil {
		return false, fmt.Errorf("checking the address of machine %s: %w", machine.id, scanError)
	}
	return isThere, nil
}

// findRejectionCause returns how it comes that an agent presented the certificate
// that verdict refused, as far as that is certain: machines.RejectionUnexplained
// otherwise, and with an error.
//
// The user is told to give an agent a new token if its certificate is one that
// the hub issued and lost by a restore (spec m2/backup). It has to be signed by
// the agent CA, and issued no earlier than the newest one that is stored for the
// machine, so a stolen key that was replaced since doesn't get that advice. It
// names the machine, or one that the restored hub doesn't know. The time of the
// backup says nothing here: after a second restore, the agent can have a
// certificate from before it.
//
// Nobody has proven to hold the certificate's key (connectionAttempt.verifyAgent).
func findRejectionCause(ctx context.Context, mainDatabase *sql.DB, machine machineFacts, verdict peerVerdict) (machines.RejectionCause, error) {
	namedID := machine.id
	switch verdict.rejection {
	case rejectionNotCurrent:
	case rejectionWrongMachine:
		if namedID = machineNamedBy(verdict.certificate); namedID == "" {
			return machines.RejectionUnexplained, nil
		}
	case rejectionNotFromAgentCA:
		return machines.RejectionUnexplained, nil
	}
	var isNamedKnown, wasRestored bool
	scanError := mainDatabase.QueryRowContext(ctx,
		"SELECT EXISTS (SELECT 1 FROM machines WHERE id = ?), EXISTS (SELECT 1 FROM last_restore)", namedID).Scan(&isNamedKnown, &wasRestored)
	switch {
	case scanError != nil:
		return machines.RejectionUnexplained, fmt.Errorf("looking for the machine that a certificate names: %w", scanError)
	case isNamedKnown && namedID != machine.id:
		return machines.RejectionOfOtherMachine, nil
	case wasRestored && !verdict.certificate.NotBefore.Before(machine.newestIssueTime()):
		return machines.RejectionNewerThanRestore, nil
	}
	return machines.RejectionUnexplained, nil
}

// machineIDs returns the ID of every registered machine.
func machineIDs(ctx context.Context, mainDatabase *sql.DB) (_ []string, listError error) {
	rows, queryError := mainDatabase.QueryContext(ctx, "SELECT id FROM machines")
	if queryError != nil {
		return nil, fmt.Errorf("listing the machines to dial: %w", queryError)
	}
	defer func() {
		if closeError := rows.Close(); closeError != nil {
			listError = errors.Join(listError, fmt.Errorf("listing the machines to dial: %w", closeError))
		}
	}()
	var ids []string
	for rows.Next() {
		var id string
		if scanError := rows.Scan(&id); scanError != nil {
			return nil, fmt.Errorf("listing the machines to dial: %w", scanError)
		}
		ids = append(ids, id)
	}
	if rowsError := rows.Err(); rowsError != nil {
		return nil, fmt.Errorf("listing the machines to dial: %w", rowsError)
	}
	return ids, nil
}

// loadMachine reads what the dialer needs to know about a machine. found is
// false when no machine has this ID.
func loadMachine(ctx context.Context, mainDatabase *sql.DB, machineID string) (machine machineFacts, found bool, loadError error) {
	machine.id = machineID
	var tokenExpiresAt int64
	var tokenUsedAt, tokenRejectedAt sql.NullInt64
	scanError := mainDatabase.QueryRowContext(ctx, `
		SELECT display_name, address, port, token_expires_at, token_used_at, token_rejected_at
		FROM machines WHERE id = ?`, machineID).
		Scan(&machine.displayName, &machine.address, &machine.port, &tokenExpiresAt, &tokenUsedAt, &tokenRejectedAt)
	if errors.Is(scanError, sql.ErrNoRows) {
		return machineFacts{}, false, nil
	}
	if scanError != nil {
		return machineFacts{}, false, fmt.Errorf("reading machine %s: %w", machineID, scanError)
	}
	machine.tokenExpiresAt = time.UnixMilli(tokenExpiresAt)
	machine.tokenSpent = tokenUsedAt.Valid
	machine.tokenRejected = tokenRejectedAt.Valid

	certificates, certificatesError := loadCertificates(ctx, mainDatabase, machineID)
	if certificatesError != nil {
		return machineFacts{}, false, certificatesError
	}
	machine.certificates = certificates
	return machine, true, nil
}

// rowSource is what loadCertificates reads from: elohim.db, or a
// transaction on it.
type rowSource interface {
	QueryContext(ctx context.Context, query string, arguments ...any) (*sql.Rows, error)
}

// loadCertificates reads the certificates the hub accepts from a machine's
// agent.
func loadCertificates(ctx context.Context, source rowSource, machineID string) (_ []storedCertificate, loadError error) {
	rows, queryError := source.QueryContext(ctx,
		"SELECT role, certificate, first_presented_at FROM agent_certificates WHERE machine_id = ?", machineID)
	if queryError != nil {
		return nil, fmt.Errorf("reading the certificates of machine %s: %w", machineID, queryError)
	}
	defer func() {
		if closeError := rows.Close(); closeError != nil {
			loadError = errors.Join(loadError, fmt.Errorf("reading the certificates of machine %s: %w", machineID, closeError))
		}
	}()
	var certificates []storedCertificate
	for rows.Next() {
		var role string
		var encodedCertificate []byte
		var firstPresentedAt sql.NullInt64
		if scanError := rows.Scan(&role, &encodedCertificate, &firstPresentedAt); scanError != nil {
			return nil, fmt.Errorf("reading the certificates of machine %s: %w", machineID, scanError)
		}
		certificate, parseError := x509.ParseCertificate(encodedCertificate)
		if parseError != nil {
			return nil, fmt.Errorf("the stored %s certificate of machine %s: %w", role, machineID, parseError)
		}
		certificates = append(certificates, storedCertificate{role: certificateRole(role), certificate: certificate, presented: firstPresentedAt.Valid})
	}
	if rowsError := rows.Err(); rowsError != nil {
		return nil, fmt.Errorf("reading the certificates of machine %s: %w", machineID, rowsError)
	}
	return certificates, nil
}

// markPresented records that the agent presented the machine's certificate
// of role, this exact one, in a verified handshake, unless that is recorded
// already. It writes in transaction, the caller's.
func markPresented(ctx context.Context, transaction *sql.Tx, machineID string, presented storedCertificate, now time.Time) error {
	_, updateError := transaction.ExecContext(ctx, `
		UPDATE agent_certificates SET first_presented_at = ?
		WHERE machine_id = ? AND role = ? AND certificate = ? AND first_presented_at IS NULL`,
		now.UnixMilli(), machineID, string(presented.role), presented.certificate.Raw)
	if updateError != nil {
		return fmt.Errorf("recording that machine %s presented its certificate: %w", machineID, updateError)
	}
	return nil
}

// promotePending makes the machine's pending certificate, this exact one,
// its current certificate, first presented at now, and deletes the one it
// replaces, in transaction: nothing ever sees the machine without a
// current certificate. Call it when the agent has completed a handshake with
// the pending certificate. From then on the replaced certificate is refused
// like any other that isn't current.
func promotePending(ctx context.Context, transaction *sql.Tx, machineID string, pendingCertificate *x509.Certificate, now time.Time) error {
	_, deleteError := transaction.ExecContext(ctx,
		"DELETE FROM agent_certificates WHERE machine_id = ? AND role = ?", machineID, string(roleCurrent))
	if deleteError != nil {
		return fmt.Errorf("deleting the replaced certificate: %w", deleteError)
	}
	promotion, updateError := transaction.ExecContext(ctx, `
		UPDATE agent_certificates SET role = ?, first_presented_at = ?
		WHERE machine_id = ? AND role = ? AND certificate = ?`,
		string(roleCurrent), now.UnixMilli(), machineID, string(rolePending), pendingCertificate.Raw)
	if updateError != nil {
		return fmt.Errorf("making the pending certificate current: %w", updateError)
	}
	promotedRows, countError := promotion.RowsAffected()
	if countError != nil {
		return fmt.Errorf("making the pending certificate current: %w", countError)
	}
	if promotedRows != 1 {
		return errors.New("making the pending certificate current: it is no longer the machine's pending certificate")
	}
	return nil
}
