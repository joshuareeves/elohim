package accounts

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base32"
	"fmt"
	"regexp"
	"strings"
)

const (
	// recoveryCodeCount is how many recovery codes a user gets at a time.
	recoveryCodeCount = 10
	// recoveryCodeBytes is how many random bytes one has: as text they are 16
	// characters.
	recoveryCodeBytes = 10
	// recoveryCodeGroupLength is how many characters stand between two dashes.
	recoveryCodeGroupLength = 4
)

// CodeKind is where a user has a code from.
type CodeKind string

const (
	// CodeFromAuthenticator is one that the authenticator app shows.
	CodeFromAuthenticator CodeKind = "authenticator"
	// CodeFromRecovery is one of the recovery codes.
	CodeFromRecovery CodeKind = "recoveryCode"
)

// codeForms has what the text of each kind of code looks like. A recovery code's is
// without its dashes.
var codeForms = map[CodeKind]*regexp.Regexp{
	CodeFromAuthenticator: regexp.MustCompile(`^[0-9]{6}$`),
	CodeFromRecovery:      regexp.MustCompile(`^[A-Za-z2-7]{16}$`),
}

// Code is what a user gives to show that they have their second factor, in a form
// that a right one could have. Make one with ParseCode.
type Code struct {
	kind CodeKind
	// text is in capitals and without dashes.
	text string
}

// ParseCode returns the code that was typed, which may be any text from a client. If
// it can't be a code of this kind, whoever it's for, detail says what one looks like,
// for the API's client. Refuse it then: it's no guess, so nothing counts or audits it.
func ParseCode(kind CodeKind, typed string) (code Code, detail string) {
	if kind == CodeFromRecovery {
		typed = strings.ReplaceAll(typed, "-", "")
	}
	if !codeForms[kind].MatchString(typed) {
		if kind == CodeFromRecovery {
			return Code{}, "Must be 16 characters, with or without dashes: letters, and digits from 2 to 7."
		}
		return Code{}, "Must be 6 digits."
	}
	// After the check, since other letters have capitals from A to Z too.
	return Code{kind: kind, text: strings.ToUpper(typed)}, ""
}

// Kind returns where the user has the code from.
func (code Code) Kind() CodeKind { return code.kind }

// hash returns what the hub keeps of a recovery code. A fast hash is enough, as for
// a token (hashToken): 80 random bits can't be found by trying.
func (code Code) hash() []byte {
	hash := sha256.Sum256([]byte(code.text))
	return hash[:]
}

// replaceRecoveryCodes gives the user new recovery codes in place of those they had,
// and returns them as the user is to see them. They can't be read again.
func replaceRecoveryCodes(ctx context.Context, transaction *sql.Tx, userID string) ([]string, error) {
	if _, deleteError := transaction.ExecContext(ctx, "DELETE FROM recovery_codes WHERE user_id = ?", userID); deleteError != nil {
		return nil, fmt.Errorf("deleting the earlier recovery codes: %w", deleteError)
	}
	shownCodes := make([]string, 0, recoveryCodeCount)
	for range recoveryCodeCount {
		secret := make([]byte, recoveryCodeBytes)
		// It never returns an error: without random numbers it ends the program.
		_, _ = rand.Read(secret)
		code := Code{kind: CodeFromRecovery, text: base32.StdEncoding.EncodeToString(secret)}
		if _, insertError := transaction.ExecContext(ctx, "INSERT INTO recovery_codes (user_id, code_hash) VALUES (?, ?)", userID, code.hash()); insertError != nil {
			return nil, fmt.Errorf("storing a recovery code: %w", insertError)
		}
		shownCodes = append(shownCodes, inGroups(code.text))
	}
	return shownCodes, nil
}

// inGroups returns the text of a recovery code with its dashes.
func inGroups(text string) string {
	groups := make([]string, 0, len(text)/recoveryCodeGroupLength)
	for start := 0; start < len(text); start += recoveryCodeGroupLength {
		groups = append(groups, text[start:start+recoveryCodeGroupLength])
	}
	return strings.Join(groups, "-")
}

// rowQuerier reads one row: from the pool, or in a transaction.
type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, arguments ...any) *sql.Row
}

func countRecoveryCodes(ctx context.Context, querier rowQuerier, userID string) (int, error) {
	var count int
	if readError := querier.QueryRowContext(ctx, "SELECT COUNT(*) FROM recovery_codes WHERE user_id = ?", userID).Scan(&count); readError != nil {
		return 0, fmt.Errorf("counting recovery codes: %w", readError)
	}
	return count, nil
}
