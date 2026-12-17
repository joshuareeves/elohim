package agents

import (
	"context"
	"crypto/x509"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// certificateRole says what a stored agent certificate is to its machine.
type certificateRole string

// roleCurrent is the machine's current certificate: the only one the hub
// accepts from its agent. Renewal adds the role of a certificate that was
// issued and not yet presented.
const roleCurrent certificateRole = "current"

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
	// certificates are the certificates accepted from the agent; empty
	// until the machine is enrolled.
	certificates   []storedCertificate
	tokenExpiresAt time.Time
	// tokenSpent says the token was used, or ended by a refused enrollment
	// on an enrolled machine.
	tokenSpent bool
	// tokenRejected says an enrollment with the token was refused. Only a
	// machine that isn't enrolled has it stored.
	tokenRejected bool
}

// current returns the machine's current certificate; found is false when
// the hub has issued it none.
func (machine machineFacts) current() (current storedCertificate, found bool) {
	for _, stored := range machine.certificates {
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
func (machine machineFacts) enrolled() bool {
	current, found := machine.current()
	return found && current.presented
}

// awaitsConfirmation reports whether the hub issued the machine a
// certificate that its agent hasn't presented yet, with no rejection since.
// Either the agent comes back with the certificate, or it comes back
// pending, its enrollment interrupted, and is refused for its used token.
func (machine machineFacts) awaitsConfirmation() bool {
	current, found := machine.current()
	return found && !current.presented && !machine.tokenRejected
}

// expectsEnrollment reports whether an agent may enroll now: the machine
// holds a token that is unused, unexpired and not rejected. That is so for a
// machine awaiting its first enrollment, and for an enrolled one that was
// given a new token.
func (machine machineFacts) expectsEnrollment(now time.Time) bool {
	return !machine.tokenSpent && !machine.tokenRejected && now.Before(machine.tokenExpiresAt)
}

// asksPendingAgent reports whether a pending agent, one presenting a
// certificate from outside the agent CA, is asked for its token: when an
// enrollment is expected, and when one may have been interrupted. In the
// second case the token is used and the answer is a refusal, which is how
// an interrupted enrollment becomes a rejected token.
func (machine machineFacts) asksPendingAgent(now time.Time) bool {
	return machine.expectsEnrollment(now) || machine.awaitsConfirmation()
}

// dialed reports whether the hub dials the machine now. An enrolled machine
// always is: nothing about a token takes it offline. Any other is dialed
// only while an agent could still enroll or confirm an enrollment, so an
// expired or rejected token stops the dialing until a new one is issued.
func (machine machineFacts) dialed(now time.Time) bool {
	return machine.enrolled() || machine.asksPendingAgent(now)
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

// loadCertificates reads the certificates the hub accepts from a machine's
// agent.
func loadCertificates(ctx context.Context, mainDatabase *sql.DB, machineID string) (_ []storedCertificate, loadError error) {
	rows, queryError := mainDatabase.QueryContext(ctx,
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
// already.
func markPresented(ctx context.Context, mainDatabase *sql.DB, machineID string, presented storedCertificate, now time.Time) error {
	_, updateError := mainDatabase.ExecContext(ctx, `
		UPDATE agent_certificates SET first_presented_at = ?
		WHERE machine_id = ? AND role = ? AND certificate = ? AND first_presented_at IS NULL`,
		now.UnixMilli(), machineID, string(presented.role), presented.certificate.Raw)
	if updateError != nil {
		return fmt.Errorf("recording that machine %s presented its certificate: %w", machineID, updateError)
	}
	return nil
}
