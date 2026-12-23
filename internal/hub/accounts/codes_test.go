package accounts

import (
	"context"
	"encoding/base32"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/boombuler/barcode/qr"
)

// Tests for spec m2/second-factor; AC numbers refer to it.

// AC-2: a code of the app is six ASCII digits and nothing else. A library that
// ignored a space would let a used code through again.
func TestOnlySixDigitsAreACode(test *testing.T) {
	if code, detail := ParseCode(CodeFromAuthenticator, "012345"); detail != "" || code.text != "012345" || code.Kind() != CodeFromAuthenticator {
		test.Errorf("six digits are read as %+v (%q)", code, detail)
	}
	for _, typed := range []string{
		"", "12345", "1234567", "123 456", " 123456", "123456 ", "123456\n", "\n123456", "123456\x00", "12345a", "+12345", "-12345", "12.345",
		"１２３４５６", "١٢٣٤٥٦", "123456123456", strings.Repeat("1", 16_000),
	} {
		if code, detail := ParseCode(CodeFromAuthenticator, typed); detail != "Must be 6 digits." || code != (Code{}) {
			test.Errorf("%.40q is read as %+v (%q), want it refused", typed, code, detail)
		}
	}
}

// Decisions: a recovery code is typed with or without dashes and in any case. What
// can't be one is refused, also letters whose capital is one of A to Z.
func TestTheFormsOfARecoveryCode(test *testing.T) {
	want, detail := ParseCode(CodeFromRecovery, "ABCDEFGHIJKL2345")
	if detail != "" {
		test.Fatal(detail)
	}
	for _, typed := range []string{"ABCD-EFGH-IJKL-2345", "abcd-efgh-ijkl-2345", "abcdefghijkl2345", "ABCDEFGH-ijkl2345", "-ABCDEFGHIJKL2345--"} {
		if code, detail := ParseCode(CodeFromRecovery, typed); detail != "" || code != want {
			test.Errorf("%q is read as %+v (%q), want %+v", typed, code, detail, want)
		}
	}
	for _, typed := range []string{
		"", "----", "ABCD-EFGH-IJKL-234", "ABCD-EFGH-IJKL-23456", "ABCD EFGH IJKL 2345", "ABCD-EFGH-IJKL-2341", "ABCD-EFGH-IJKL-0345",
		"ABCD-EFGH-IJKL-234\u017f", "ABCD-EFGH-IJKL-234\u0131", "ABCD-EFGH-IJKL-2345\n", "ABCD\u2010EFGH\u2010IJKL\u20102345", "123456",
	} {
		if code, detail := ParseCode(CodeFromRecovery, typed); detail == "" || code != (Code{}) {
			test.Errorf("%q is read as %+v, want it refused", typed, code)
		}
	}
}

// Decisions: the codes are those of every authenticator app. The secret and the codes
// are the ones of RFC 6238, appendix B, of whose eight digits an app with six shows
// the last ones.
func TestTheCodesAreThoseOfTheStandard(test *testing.T) {
	secret := []byte("12345678901234567890")
	for seconds, shownText := range map[int64]string{
		59: "287082", 1111111109: "081804", 1111111111: "050471", 1234567890: "005924", 2000000000: "279037", 20000000000: "353130",
	} {
		code, _ := ParseCode(CodeFromAuthenticator, shownText)
		step, isFound, matchError := matchingStep(secret, code, 0, time.Unix(seconds, 0))
		if matchError != nil || !isFound || step != seconds/30 {
			test.Errorf("at %d the code %s is that of step %d (%v, %v), want %d", seconds, shownText, step, isFound, matchError, seconds/30)
		}
	}
}

// AC-2: the codes of the hub's own time step, of the one before and of the one after
// are accepted, and no others, and none that isn't later than the last one used.
func TestWhichTimeStepsAreAccepted(test *testing.T) {
	secret := []byte("12345678901234567890")
	now := time.Unix(1234567890, 0)
	currentStep := now.Unix() / 30
	for stepDistance := int64(-3); stepDistance <= 3; stepDistance++ {
		shownStep := currentStep + stepDistance
		code := codeOfSecret(test, secret, time.Unix(shownStep*30, 0))
		for lastUsedStep, isLater := range map[int64]bool{0: true, shownStep - 1: true, shownStep: false, shownStep + 1: false} {
			_, isFound, matchError := matchingStep(secret, code, lastUsedStep, now)
			if want := isLater && stepDistance >= -1 && stepDistance <= 1; matchError != nil || isFound != want {
				test.Errorf("the code %d steps away, after the step %+d, is accepted: %v (%v), want %v", stepDistance, lastUsedStep-shownStep, isFound, matchError, want)
			}
		}
	}
}

// Decisions: ten recovery codes, each of 16 letters and digits in groups of four, of
// which the hub stores only the hash.
func TestRecoveryCodesAreStoredAsHashes(test *testing.T) {
	store := newTestStore(test)
	user := store.addProtectedUser(test, "Olga", RoleAdmin)
	wantForm := regexp.MustCompile(`^[A-Z2-7]{4}(-[A-Z2-7]{4}){3}$`)
	wantHashes := make([]string, 0, 10)
	for _, shownCode := range user.recoveryCodes {
		if !wantForm.MatchString(shownCode) {
			test.Errorf("a recovery code is %q, want groups of four", shownCode)
		}
		wantHashes = append(wantHashes, string(recoveryCode(test, shownCode).hash()))
	}
	rows, queryError := store.mainDatabase.QueryContext(context.Background(), "SELECT code_hash FROM recovery_codes ORDER BY code_hash")
	if queryError != nil {
		test.Fatal(queryError)
	}
	defer func() {
		if closeError := rows.Close(); closeError != nil {
			test.Error(closeError)
		}
	}()
	storedHashes := make([]string, 0, 10)
	for rows.Next() {
		var storedHash string
		if scanError := rows.Scan(&storedHash); scanError != nil {
			test.Fatal(scanError)
		}
		storedHashes = append(storedHashes, storedHash)
	}
	slices.Sort(wantHashes)
	if rowsError := rows.Err(); rowsError != nil || len(slices.Compact(wantHashes)) != 10 || !slices.Equal(storedHashes, wantHashes) {
		test.Errorf("stored are %d values (%v), want the hashes of ten different codes", len(storedHashes), rowsError)
	}
}

// AC-15: the error for a QR code that can't be drawn has nothing of what it was for: the
// library's own quotes all of it, with the secret.
func TestTheErrorOfAQRCodeHasNoSecret(test *testing.T) {
	secret := []byte("12345678901234567890")
	for _, accountName := range []string{"", strings.Repeat("maple", 1000)} {
		rows, drawError := drawQRCode(secret, accountName)
		if drawError == nil {
			test.Fatalf("a name of %d characters gives a QR code of %d rows, want an error", len(accountName), len(rows))
		}
		for _, content := range []string{base32.StdEncoding.EncodeToString(secret), "maple", "otpauth"} {
			if strings.Contains(drawError.Error(), content) {
				test.Errorf("the error for a name of %d characters quotes %q", len(accountName), content)
			}
		}
	}
}

// Decisions: the QR code gives the app the secret, the issuer Elohim and the name of
// the entry, and says what every app does anyway.
func TestTheQRCodeHasTheSecretAndTheName(test *testing.T) {
	secret := []byte("12345678901234567890")
	const accountName = "maple 2026-12-22"
	rows, drawError := drawQRCode(secret, accountName)
	if drawError != nil {
		test.Fatal(drawError)
	}
	wantContent := "otpauth://totp/Elohim:maple%202026-12-22?algorithm=SHA1&digits=6&issuer=Elohim&period=30&secret=" +
		base32.StdEncoding.EncodeToString(secret)
	if parsed, parseError := url.Parse(wantContent); parseError != nil || parsed.Path != "/Elohim:"+accountName {
		test.Fatalf("the expected content says %v (%v)", parsed, parseError)
	}
	want, encodeError := qr.Encode(wantContent, qr.M, qr.Auto)
	if encodeError != nil {
		test.Fatal(encodeError)
	}
	if len(rows) != want.Bounds().Dy() {
		test.Fatalf("the QR code has %d rows, want %d", len(rows), want.Bounds().Dy())
	}
	for y, row := range rows {
		for x, module := range row {
			red, _, _, _ := want.At(x, y).RGBA()
			if isDark := red == 0; len(row) != len(rows) || isDark != (module == '1') || !isDark && module != '0' {
				test.Fatalf("the row %d is %q, want 1 for a dark module and 0 for a light one", y, row)
			}
		}
	}
	// The square in the corner, as every QR code has it.
	if corner := rows[0][:8] + rows[1][:8]; corner != "11111110"+"10000010" {
		test.Errorf("the corner is %q, want the pattern that finds a QR code", corner)
	}
}
