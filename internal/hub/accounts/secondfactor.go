package accounts

import (
	"context"
	"database/sql"
	"encoding/base32"
	"errors"
	"fmt"
	"time"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
	"elohim/internal/hub/vault"
)

// setupLifetime is how long after its start an authenticator's setup can be
// confirmed.
const setupLifetime = 30 * time.Minute

// The actions of the audit entries for changes of a second factor.
const (
	setupStartedAction          = "second_factor.setup_started"
	setupCancelledAction        = "second_factor.setup_cancelled"
	secondFactorOnAction        = "second_factor.turned_on"
	authenticatorReplacedAction = "second_factor.replaced"
	secondFactorOffAction       = "second_factor.turned_off"
	recoveryCodesRenewedAction  = "recovery_codes.renewed"
	// changeRefusedAction is for a wrong password or code that a change needed.
	changeRefusedAction = "second_factor.change_refused"
	// firstCodeRefusedAction is for a wrong first code of a new authenticator.
	firstCodeRefusedAction = "second_factor.first_code_refused"
)

const (
	// attemptedDetail is the action that a refused change would have been.
	attemptedDetail = "attempted"
	// replacementDetail says whether a setup is to replace an authenticator.
	replacementDetail = "isReplacement"
)

var (
	// ErrSecondFactorOn is returned for turning on a second factor that is on.
	ErrSecondFactorOn = errors.New("the user's second factor is on already")
	// ErrSecondFactorRequired is returned for turning off a second factor that the
	// user's role has to have.
	ErrSecondFactorRequired = errors.New("the user's role needs a second factor")
	// ErrNoAuthenticatorSetup is returned if the session has no setup of an
	// authenticator: none was started, or it ran out, was confirmed, replaced or
	// cancelled, or the user confirmed another one.
	ErrNoAuthenticatorSetup = errors.New("the session has no setup of an authenticator")
)

// SecondFactor is how a user's second factor stands.
type SecondFactor struct {
	IsOn bool
	// IsRequired says that the user can't turn it off.
	IsRequired        bool
	RecoveryCodesLeft int
}

// isSecondFactorRequired says whether the role has to have a second factor. One that
// the hub doesn't know has to.
func isSecondFactorRequired(role Role) bool { return role != RoleViewer }

// SecondFactor returns whether the user's second factor is on, whether they have to
// have one, and how many recovery codes they have left (0 while it's off). It only
// reads. IsRequired goes by the role in user, and not by the one that is stored.
func (store *Store) SecondFactor(ctx context.Context, user User) (SecondFactor, error) {
	secondFactor := SecondFactor{IsRequired: isSecondFactorRequired(user.Role)}
	readError := store.mainDatabase.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM authenticators WHERE user_id = ?), (SELECT COUNT(*) FROM recovery_codes WHERE user_id = ?)`, user.ID, user.ID).
		Scan(&secondFactor.IsOn, &secondFactor.RecoveryCodesLeft)
	if readError != nil {
		return SecondFactor{}, fmt.Errorf("reading how a second factor stands: %w", readError)
	}
	return secondFactor, nil
}

// StartTurningOn starts the setup of the first authenticator of the session's user,
// in place of any earlier setup of the session. It takes their current password.
// Nothing else changes until ConfirmAuthenticator.
//
// It returns ErrSecondFactorOn if they have an authenticator (StartReplacing is for
// that), and otherwise what ChangePassword does for a wrong password, which counts as
// it does there: ErrWrongPassword, a *WaitError or ErrHashingBusy. It returns
// ErrNoSession if the session has just ended.
func (store *Store) StartTurningOn(ctx context.Context, session Session, currentPassword, sourceIP string) error {
	isOn, readError := hasSecondFactor(ctx, store.mainDatabase, session.User.ID)
	if readError != nil {
		return readError
	}
	if isOn {
		return ErrSecondFactorOn
	}
	attempt, waitError := store.beginOwnPassword(session.User, sourceIP)
	if waitError != nil {
		return waitError
	}
	return store.runAttempt(ctx, passwordAttempt{
		countedAttempt: attempt, username: session.User.Username, sourceIP: sourceIP,
		failureEntry: refusedChange(session, setupStartedAction, sourceIP), failureMessage: "turning a second factor on failed: the password was wrong",
		isPasswordRight: func(hash passwordHash) bool { return hash.isOf(currentPassword) },
		complete: func(user User, hash passwordHash) error {
			return database.InTransaction(ctx, store.mainDatabase, func(transaction *sql.Tx) error {
				if startError := store.startSetup(ctx, transaction, session); startError != nil {
					return startError
				}
				if hashError := checkCurrentHash(ctx, transaction, user.ID, hash); hashError != nil {
					return hashError
				}
				isOn, readError := hasSecondFactor(ctx, transaction, user.ID)
				if readError != nil {
					return readError
				}
				if isOn {
					return ErrSecondFactorOn // since the look above
				}
				entry := userEntry(session, setupStartedAction, sourceIP)
				entry.Details = map[string]any{replacementDetail: false}
				return store.auditLog.Append(ctx, entry)
			})
		},
	})
}

// StartReplacing starts the setup of another authenticator for the session's user, in
// place of any earlier setup of the session. It takes a code, and a recovery code is
// spent even if the setup is never confirmed. The authenticator that they have stays
// valid until ConfirmAuthenticator.
//
// It returns ErrSecondFactorOff if they have none, ErrWrongCode, which is audited, a
// *WaitError if the user's codes have to wait, and ErrNoSession if the session has
// just ended. So do RenewRecoveryCodes and TurnOffSecondFactor.
func (store *Store) StartReplacing(ctx context.Context, session Session, code Code, sourceIP string) error {
	return store.changeWithCode(ctx, session, code, setupStartedAction, sourceIP, func(transaction *sql.Tx, details map[string]any) error {
		details[replacementDetail] = true
		return store.startSetup(ctx, transaction, session)
	})
}

// RenewRecoveryCodes gives the session's user ten new recovery codes, which cancel
// the ones they had, and returns them. Show them to the user: they can't be read
// again. It takes a code and returns errors as StartReplacing does. The user's
// sessions stay; their unfinished sign-ins end.
func (store *Store) RenewRecoveryCodes(ctx context.Context, session Session, code Code, sourceIP string) ([]string, error) {
	var recoveryCodes []string
	changeError := store.changeWithCode(ctx, session, code, recoveryCodesRenewedAction, sourceIP, func(transaction *sql.Tx, _ map[string]any) error {
		var replaceError error
		if recoveryCodes, replaceError = replaceRecoveryCodes(ctx, transaction, session.User.ID); replaceError != nil {
			return replaceError
		}
		return endUnfinishedSignIns(ctx, transaction, session.User.ID)
	})
	if changeError != nil {
		return nil, changeError
	}
	return recoveryCodes, nil
}

// TurnOffSecondFactor removes the authenticator and the recovery codes of the
// session's user, and ends their other sessions and their unfinished sign-ins. It
// returns ErrSecondFactorRequired, before it looks at anything, if their role has to
// have a second factor. It takes a code and returns errors as StartReplacing does.
func (store *Store) TurnOffSecondFactor(ctx context.Context, session Session, code Code, sourceIP string) error {
	if isSecondFactorRequired(session.User.Role) {
		return ErrSecondFactorRequired
	}
	var endedSessionIDs []string
	changeError := store.changeWithCode(ctx, session, code, secondFactorOffAction, sourceIP, func(transaction *sql.Tx, _ map[string]any) error {
		if removeError := removeSecondFactor(ctx, transaction, session.User.ID); removeError != nil {
			return removeError
		}
		var endError error
		endedSessionIDs, endError = endOtherSignIns(ctx, transaction, session)
		return endError
	})
	if changeError != nil {
		return changeError
	}
	store.reportEnded(endedSessionIDs)
	return nil
}

// removeSecondFactor deletes the user's authenticator, their setups of others, and their
// recovery codes. The authenticators' secrets go with their rows, without the master key.
func removeSecondFactor(ctx context.Context, transaction *sql.Tx, userID string) error {
	for _, statement := range []string{
		"DELETE FROM authenticators WHERE user_id = ?", "DELETE FROM authenticator_setups WHERE user_id = ?", "DELETE FROM recovery_codes WHERE user_id = ?",
	} {
		if _, deleteError := transaction.ExecContext(ctx, statement, userID); deleteError != nil {
			return fmt.Errorf("removing the second factor: %w", deleteError)
		}
	}
	return nil
}

// changeWithCode makes a change of the user's second factor that takes a code, in
// the transaction that uses the code up, and audits it as action, with the details
// that change adds.
func (store *Store) changeWithCode(
	ctx context.Context, session Session, code Code, action, sourceIP string, change func(transaction *sql.Tx, details map[string]any) error,
) error {
	return store.runCodeAttempt(ctx, codeAttempt{
		user: session.User, code: code, sourceIP: sourceIP,
		failureEntry: refusedChange(session, action, sourceIP), failureMessage: "a change of a second factor failed at the code",
		claim: func(transaction *sql.Tx) error { return claimSession(ctx, transaction, session.ID) },
		complete: func(transaction *sql.Tx, _ bool) error {
			details := map[string]any{codeDetail: string(code.kind)}
			if changeError := change(transaction, details); changeError != nil {
				return changeError
			}
			entry := userEntry(session, action, sourceIP)
			entry.Details = details
			return store.auditLog.Append(ctx, entry)
		},
	})
}

// claimSession is codeAttempt.claim for an attempt that needs the session.
func claimSession(ctx context.Context, transaction *sql.Tx, sessionID string) error {
	// It changes nothing, but the transaction has to begin with a write.
	updateResult, updateError := transaction.ExecContext(ctx, "UPDATE sessions SET id = id WHERE id = ?", sessionID)
	return changedOne(updateResult, updateError, "looking for the session", ErrNoSession)
}

// refusedChange returns the audit entry for a wrong password or code at the change
// that would have been audited as action.
func refusedChange(session Session, action, sourceIP string) audit.Entry {
	entry := userEntry(session, changeRefusedAction, sourceIP)
	entry.Result = audit.ResultFailure
	entry.Details = map[string]any{attemptedDetail: action}
	return entry
}

// checkSessionStored returns ErrNoSession if the session has ended since the request
// began. The transaction must have written before.
func checkSessionStored(ctx context.Context, transaction *sql.Tx, sessionID string) error {
	var isStored bool
	if readError := transaction.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM sessions WHERE id = ?)", sessionID).Scan(&isStored); readError != nil {
		return fmt.Errorf("looking for the session: %w", readError)
	}
	if !isStored {
		return ErrNoSession
	}
	return nil
}

// AuthenticatorSetup is what an authenticator app needs to make the user's codes.
// It's secret: give it to the client of its session or unfinished sign-in and to nobody
// else.
type AuthenticatorSetup struct {
	// Key is the secret as text, for an app that can't read the QR code.
	Key string
	// QRCode has a text for each row, with a 1 for each dark module and a 0 for each
	// light one, without the margin.
	QRCode []string
	// AccountName is what the app calls the entry, beside the issuer.
	AccountName string
	// Remaining is how long the setup can still be confirmed.
	Remaining time.Duration
}

// AuthenticatorSetup returns the setup of the session, as often as it's asked for, or
// ErrNoAuthenticatorSetup. Only this and SignInSetup, for an unfinished sign-in, give out
// an authenticator's secret.
func (store *Store) AuthenticatorSetup(ctx context.Context, session Session) (AuthenticatorSetup, error) {
	return store.shownSetup(ctx, setupOwner{sessionID: session.ID}, session.User)
}

// setupOwner is what a setup of an authenticator belongs to, and ends with: a session or
// an unfinished sign-in. The ID of the other is "".
type setupOwner struct {
	sessionID, signInID string
}

// shownSetup returns the owner's setup, which is one of user's, as they are to see it, or
// ErrNoAuthenticatorSetup.
func (store *Store) shownSetup(ctx context.Context, owner setupOwner, user User) (AuthenticatorSetup, error) {
	stored, readError := store.storedSetup(ctx, owner)
	if readError != nil {
		return AuthenticatorSetup{}, readError
	}
	isReplacement, readError := hasSecondFactor(ctx, store.mainDatabase, user.ID)
	if readError != nil {
		return AuthenticatorSetup{}, readError
	}
	accountName := user.Username
	if isReplacement {
		// Some apps would overwrite the entry of the same name, which is still needed.
		accountName = fmt.Sprintf("%s %s", accountName, stored.startedAt.UTC().Format(time.DateOnly))
	}
	qrCode, drawError := drawQRCode(stored.secret, accountName)
	if drawError != nil {
		return AuthenticatorSetup{}, drawError
	}
	return AuthenticatorSetup{
		Key: base32.StdEncoding.EncodeToString(stored.secret), QRCode: qrCode, AccountName: accountName,
		Remaining: max(0, stored.startedAt.Add(setupLifetime).Sub(store.now())),
	}, nil
}

// storedSetup is a setup of an authenticator that hasn't run out.
type storedSetup struct {
	secretName string
	secret     []byte
	startedAt  time.Time
}

// storedSetup returns the owner's setup, or ErrNoAuthenticatorSetup.
func (store *Store) storedSetup(ctx context.Context, owner setupOwner) (storedSetup, error) {
	now := store.now()
	var setup storedSetup
	var createdAt int64
	readError := store.mainDatabase.QueryRowContext(ctx,
		"SELECT secret_name, created_at FROM authenticator_setups WHERE (session_id = ? OR unfinished_sign_in_id = ?) AND created_at > ? AND created_at <= ?",
		owner.sessionID, owner.signInID, now.Add(-setupLifetime).UnixMilli(), now.UnixMilli()).Scan(&setup.secretName, &createdAt)
	if errors.Is(readError, sql.ErrNoRows) {
		return storedSetup{}, ErrNoAuthenticatorSetup
	}
	if readError != nil {
		return storedSetup{}, fmt.Errorf("reading an authenticator's setup: %w", readError)
	}
	setup.startedAt = time.UnixMilli(createdAt)
	setup.secret, readError = store.keyVault.Get(ctx, setup.secretName)
	if errors.Is(readError, vault.ErrNotFound) {
		return storedSetup{}, ErrNoAuthenticatorSetup // it has ended since it was read
	}
	if readError != nil {
		return storedSetup{}, fmt.Errorf("reading the secret of an authenticator's setup: %w", readError)
	}
	return setup, nil
}

// startSetup stores a new setup for the session, with a secret of its own, in place
// of any earlier one. It returns ErrNoSession if the session has ended.
func (store *Store) startSetup(ctx context.Context, transaction *sql.Tx, session Session) error {
	if deleteError := store.deleteEndedSetups(ctx, transaction); deleteError != nil {
		return deleteError
	}
	if _, deleteError := transaction.ExecContext(ctx, "DELETE FROM authenticator_setups WHERE session_id = ?", session.ID); deleteError != nil {
		return fmt.Errorf("deleting the session's earlier setup: %w", deleteError)
	}
	if sessionError := checkSessionStored(ctx, transaction, session.ID); sessionError != nil {
		return sessionError
	}
	return store.storeSetup(ctx, transaction, setupOwner{sessionID: session.ID}, session.User.ID, store.now())
}

// storeSetup stores a new setup, with a secret of its own, for an owner that has none.
// It runs out setupLifetime after startedAt.
func (store *Store) storeSetup(ctx context.Context, transaction *sql.Tx, owner setupOwner, userID string, startedAt time.Time) error {
	secretName, secret := newAuthenticatorSecret()
	if storeError := store.keyVault.PutInTransaction(ctx, transaction, secretName, secret); storeError != nil {
		return fmt.Errorf("storing the secret of an authenticator's setup: %w", storeError)
	}
	_, insertError := transaction.ExecContext(ctx, `
		INSERT INTO authenticator_setups (secret_name, user_id, session_id, unfinished_sign_in_id, created_at)
		VALUES (?, ?, nullif(?, ''), nullif(?, ''), ?)`, secretName, userID, owner.sessionID, owner.signInID, startedAt.UnixMilli())
	if insertError != nil {
		return fmt.Errorf("storing an authenticator's setup: %w", insertError)
	}
	return nil
}

// CancelSetup ends the setup of the session, whose secret goes with it, so that nobody
// at the same browser can confirm it any more. Other sessions keep theirs. It succeeds
// without a setup too, for one that has run out or was confirmed meanwhile, but
// changes and audits nothing then: read SecondFactor to know which. Of this call and
// ConfirmAuthenticator at the same time, only one has an effect.
func (store *Store) CancelSetup(ctx context.Context, session Session, sourceIP string) error {
	now := store.now()
	cancelError := database.InTransaction(ctx, store.mainDatabase, func(transaction *sql.Tx) error {
		deleteResult, deleteError := transaction.ExecContext(ctx,
			"DELETE FROM authenticator_setups WHERE session_id = ? AND created_at > ? AND created_at <= ?",
			session.ID, now.Add(-setupLifetime).UnixMilli(), now.UnixMilli())
		setupError := changedOne(deleteResult, deleteError, "deleting the session's setup", ErrNoAuthenticatorSetup)
		if errors.Is(setupError, ErrNoAuthenticatorSetup) {
			return nil
		}
		if setupError != nil {
			return setupError
		}
		return store.auditLog.Append(ctx, userEntry(session, setupCancelledAction, sourceIP))
	})
	if cancelError != nil {
		return fmt.Errorf("cancelling an authenticator's setup: %w", cancelError)
	}
	return nil
}

// deleteEndedSetups deletes every setup that has run out, and one from the future,
// which could last for long. Their secrets go with them.
func (store *Store) deleteEndedSetups(ctx context.Context, transaction *sql.Tx) error {
	now := store.now()
	_, deleteError := transaction.ExecContext(ctx, "DELETE FROM authenticator_setups WHERE created_at <= ? OR created_at > ?",
		now.Add(-setupLifetime).UnixMilli(), now.UnixMilli())
	if deleteError != nil {
		return fmt.Errorf("deleting the setups that have run out: %w", deleteError)
	}
	return nil
}

// ConfirmAuthenticator makes the authenticator of the session's setup the one of its
// user, with the first code that it shows. That turns the second factor on, and then
// it returns the user's recovery codes, to be shown to them: they can't be read again.
// If the authenticator replaces another one, the recovery codes stay and it returns
// none. The user's other sessions, unfinished sign-ins and setups end.
//
// It returns ErrNoAuthenticatorSetup, and ErrWrongCode for a wrong code, which is
// audited and counts for the address, but not towards the user's wrong codes: the
// secret is on the screen. It returns a *WaitError only for the address. Of calls at
// the same time, by whichever sessions of the user, only one succeeds.
func (store *Store) ConfirmAuthenticator(ctx context.Context, session Session, code Code, sourceIP string) ([]string, error) {
	setup, readError := store.storedSetup(ctx, setupOwner{sessionID: session.ID})
	if readError != nil {
		return nil, readError
	}
	attempt, waitError := store.limits.begin([]limitedKey{store.limits.address(sourceIP)})
	if waitError != nil {
		return nil, waitError
	}
	step, isRight, matchError := matchingStep(setup.secret, code, 0, store.now())
	if matchError != nil {
		attempt.takeBack()
		return nil, matchError
	}
	if !isRight {
		entry := userEntry(session, firstCodeRefusedAction, sourceIP)
		entry.Result = audit.ResultFailure
		store.logger.Warn("the first code of an authenticator was wrong", "source_ip", sourceIP, "user_id", session.User.ID)
		if auditError := store.recordStartedWaits(ctx, attempt, User{}, sourceIP, entry); auditError != nil {
			return nil, auditError
		}
		return nil, ErrWrongCode
	}
	attempt.takeBack()
	return store.replaceAuthenticator(ctx, session, setup.secretName, step, sourceIP)
}

// replaceAuthenticator makes the setup with secretName the authenticator of the
// session's user, whose code of this time step is used up by that. It returns what
// ConfirmAuthenticator does.
func (store *Store) replaceAuthenticator(ctx context.Context, session Session, secretName string, step int64, sourceIP string) ([]string, error) {
	userID := session.User.ID
	var recoveryCodes, endedSessionIDs []string
	replaceError := database.InTransaction(ctx, store.mainDatabase, func(transaction *sql.Tx) error {
		isReplacement, storeError := storeAuthenticator(ctx, transaction, userID, secretName, step)
		if storeError != nil {
			return storeError
		}
		if clearError := clearGuesses(ctx, transaction, userID); clearError != nil {
			return clearError
		}
		action := authenticatorReplacedAction
		if !isReplacement {
			action = secondFactorOnAction
			var codesError error
			if recoveryCodes, codesError = replaceRecoveryCodes(ctx, transaction, userID); codesError != nil {
				return codesError
			}
		}
		var endError error
		if endedSessionIDs, endError = endOtherSignIns(ctx, transaction, session); endError != nil {
			return endError
		}
		return store.auditLog.Append(ctx, userEntry(session, action, sourceIP))
	})
	if replaceError != nil {
		return nil, fmt.Errorf("confirming an authenticator: %w", replaceError)
	}
	store.reportEnded(endedSessionIDs)
	return recoveryCodes, nil
}

// storeAuthenticator makes the setup with secretName the authenticator of its user, whose
// code of this time step is used up by that, and ends all their setups. isReplacement
// says whether they had another one. It returns ErrNoAuthenticatorSetup if the setup has
// ended.
func storeAuthenticator(ctx context.Context, transaction *sql.Tx, userID, secretName string, step int64) (isReplacement bool, storeError error) {
	deleteResult, deleteError := transaction.ExecContext(ctx, "DELETE FROM authenticators WHERE user_id = ?", userID)
	if deleteError != nil {
		return false, fmt.Errorf("deleting the replaced authenticator: %w", deleteError)
	}
	replacedCount, countError := deleteResult.RowsAffected()
	if countError != nil {
		return false, fmt.Errorf("deleting the replaced authenticator: %w", countError)
	}
	insertResult, insertError := transaction.ExecContext(ctx, `
		INSERT INTO authenticators (user_id, secret_name, last_used_step)
		SELECT user_id, secret_name, ? FROM authenticator_setups WHERE user_id = ? AND secret_name = ?`, step, userID, secretName)
	if setupError := changedOne(insertResult, insertError, "storing an authenticator", ErrNoAuthenticatorSetup); setupError != nil {
		return false, setupError
	}
	if _, setupsError := transaction.ExecContext(ctx, "DELETE FROM authenticator_setups WHERE user_id = ?", userID); setupsError != nil {
		return false, fmt.Errorf("ending the user's setups: %w", setupsError)
	}
	return replacedCount > 0, nil
}
