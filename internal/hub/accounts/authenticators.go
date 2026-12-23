package accounts

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base32"
	"errors"
	"fmt"
	"image/color"
	"strings"
	"time"

	"github.com/boombuler/barcode/qr"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/hotp"
	"github.com/pquerna/otp/totp"
)

const (
	// authenticatorSecretBytes is as long as SHA-1's result, as RFC 4226
	// recommends.
	authenticatorSecretBytes = 20
	// authenticatorIssuer is whose code an authenticator app says that it shows.
	authenticatorIssuer = "Elohim"
	// secretNamePrefix starts the names of the authenticators' secrets in the vault.
	secretNamePrefix = "authenticators/"

	// timeStepSeconds is how long an authenticator app shows each code.
	timeStepSeconds = 30
	// acceptedStepDistance is how many time steps before and after the hub's own
	// have a code that is accepted, for clocks that are slightly off.
	acceptedStepDistance = 1
)

// authenticatorCodes are what every authenticator app makes: others ignore what a
// QR code says about the algorithm and the number of digits.
var authenticatorCodes = hotp.ValidateOpts{Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1}

// ErrSecondFactorOff is returned for what only a user whose second factor is on can
// do.
var ErrSecondFactorOff = errors.New("the user's second factor is off")

// authenticator is a user's authenticator app, as it is stored.
type authenticator struct {
	secretName string
	// lastUsedStep is the time step of the last code that was used.
	lastUsedStep int64
}

// authenticator returns the user's authenticator, or ErrSecondFactorOff.
func (store *Store) authenticator(ctx context.Context, userID string) (authenticator, error) {
	var current authenticator
	readError := store.mainDatabase.QueryRowContext(ctx, "SELECT secret_name, last_used_step FROM authenticators WHERE user_id = ?", userID).
		Scan(&current.secretName, &current.lastUsedStep)
	if errors.Is(readError, sql.ErrNoRows) {
		return authenticator{}, ErrSecondFactorOff
	}
	if readError != nil {
		return authenticator{}, fmt.Errorf("reading the user's authenticator: %w", readError)
	}
	return current, nil
}

// hasSecondFactor says whether the user's second factor is on.
func hasSecondFactor(ctx context.Context, querier rowQuerier, userID string) (bool, error) {
	var isOn bool
	readError := querier.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM authenticators WHERE user_id = ?)", userID).Scan(&isOn)
	if readError != nil {
		return false, fmt.Errorf("looking for the user's authenticator: %w", readError)
	}
	return isOn, nil
}

// newAuthenticatorSecret returns a new secret and the name to store it under.
func newAuthenticatorSecret() (name string, secret []byte) {
	secret = make([]byte, authenticatorSecretBytes)
	// It never returns an error: without random numbers it ends the program.
	_, _ = rand.Read(secret)
	return secretNamePrefix + strings.ToLower(rand.Text()), secret
}

// matchingStep returns the time step that an authenticator with this secret shows
// the code in, if it's later than lastUsedStep and close enough to now. It shows no
// recovery code in any.
func matchingStep(secret []byte, code Code, lastUsedStep int64, now time.Time) (step int64, isFound bool, checkError error) {
	if code.kind != CodeFromAuthenticator {
		return 0, false, nil // the library takes another length for an error
	}
	encodedSecret := base32.StdEncoding.EncodeToString(secret)
	currentStep := now.Unix() / timeStepSeconds
	// All of them, whichever fits, so that the time says nothing about the code.
	for candidate := currentStep - acceptedStepDistance; candidate <= currentStep+acceptedStepDistance; candidate++ {
		//nolint:gosec // G115: a negative step, of a clock before 1970, only gives another code.
		isMatch, validateError := hotp.ValidateCustom(code.text, uint64(candidate), encodedSecret, authenticatorCodes)
		if validateError != nil {
			return 0, false, fmt.Errorf("checking a code: %w", validateError)
		}
		if isMatch && candidate > lastUsedStep && !isFound {
			step, isFound = candidate, true
		}
	}
	return step, isFound, nil
}

// useStep marks the time step as used, so that no code up to it is accepted again.
// It returns ErrWrongCode if one from it or a later one was used in the meantime, or
// if the user has another authenticator by now.
func (authenticator authenticator) useStep(ctx context.Context, transaction *sql.Tx, userID string, step int64) error {
	updateResult, updateError := transaction.ExecContext(ctx,
		"UPDATE authenticators SET last_used_step = ? WHERE user_id = ? AND secret_name = ? AND last_used_step < ?", step, userID, authenticator.secretName, step)
	return changedOne(updateResult, updateError, "marking a code as used", ErrWrongCode)
}

// changedOne returns nil if a statement, which gave result and statementError,
// changed anything, and otherwise unchangedError. doing says what it was for.
func changedOne(result sql.Result, statementError error, doing string, unchangedError error) error {
	if statementError != nil {
		return fmt.Errorf("%s: %w", doing, statementError)
	}
	changedRows, countError := result.RowsAffected()
	if countError != nil {
		return fmt.Errorf("%s: %w", doing, countError)
	}
	if changedRows == 0 {
		return unchangedError
	}
	return nil
}

// drawQRCode returns the QR code with which an authenticator app takes the secret
// over, under this name. Each text is a row, with a 1 for each dark module and a 0
// for each light one, without the margin that a QR code needs.
func drawQRCode(secret []byte, accountName string) ([]string, error) {
	key, keyError := totp.Generate(totp.GenerateOpts{
		Issuer: authenticatorIssuer, AccountName: accountName, Secret: secret,
		Period: timeStepSeconds, Digits: authenticatorCodes.Digits, Algorithm: authenticatorCodes.Algorithm,
	})
	if keyError != nil {
		// Without the library's error, which can quote the content, secret included. So
		// can the one of qr.Encode below.
		return nil, errors.New("the content of an authenticator's QR code can't be made")
	}
	image, encodeError := qr.Encode(key.URL(), qr.M, qr.Auto)
	if encodeError != nil {
		return nil, errors.New("an authenticator's QR code can't be drawn")
	}
	size := image.Bounds().Dx()
	rows := make([]string, 0, size)
	for y := range size {
		row := make([]byte, 0, size)
		for x := range size {
			module := byte('0')
			if image.At(x, y) == color.Black {
				module = '1'
			}
			row = append(row, module)
		}
		rows = append(rows, string(row))
	}
	return rows, nil
}
