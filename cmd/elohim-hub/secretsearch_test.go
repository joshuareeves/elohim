package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"

	"golang.org/x/text/unicode/norm"

	"elohim/internal/hub/database"
)

// The search of m2/accounts-and-sessions AC-16 and m2/second-factor AC-15 for secrets in
// what the hub gives out and stores. secrets_test.go collects that from the real program.

// secretKind is what a secret is. It decides which places may have it.
type secretKind string

const (
	passwordSecret         secretKind = "password"
	derivedPasswordSecret  secretKind = "derived password" // in lower case, or normalized
	passwordHashSecret     secretKind = "password hash"
	passwordDigestSecret   secretKind = "password digest"
	sessionTokenSecret     secretKind = "session token"
	sessionTokenHashSecret secretKind = "session token hash"
	setupTokenSecret       secretKind = "setup token"
	setupTokenHashSecret   secretKind = "setup token hash"

	authenticatorKeySecret      secretKind = "authenticator key"
	authenticatorKeyHashSecret  secretKind = "authenticator key hash"
	authenticatorCodeSecret     secretKind = "authenticator code"
	authenticatorCodeHashSecret secretKind = "authenticator code hash"
	recoveryCodeSecret          secretKind = "recovery code"
	recoveryCodeHashSecret      secretKind = "recovery code hash"
	recoveryCodeDigestSecret    secretKind = "recovery code digest" // of what the hub doesn't store a hash of
	temporaryPasswordSecret     secretKind = "temporary password"
	signInTokenSecret           secretKind = "sign-in token" // of an unfinished sign-in
	signInTokenHashSecret       secretKind = "sign-in token's hash"
)

// secret is a value that may be only in the places for its kind.
type secret struct {
	kind  secretKind
	value []byte
	// forms has the value as it is, as "raw", and in each other form of searchedForms that
	// differs from it.
	forms map[string][]byte
}

func newSecret(kind secretKind, value []byte) secret {
	forms := make(map[string][]byte, len(searchedForms))
	for formName, encode := range searchedForms {
		if encoded := []byte(encode(value)); formName == "raw" || !bytes.Equal(encoded, value) {
			forms[formName] = encoded
		}
	}
	return secret{kind: kind, value: value, forms: forms}
}

// passwordSecrets are a password, the texts that the hub makes of what is typed, and
// the SHA-256 of each. Passwords are hashed in NFC. The login limits count a username,
// which may be a password, by the SHA-256 of its lower case (package accounts). The
// hash that the hub stores isn't among them: addStoredHashes reads it.
func passwordSecrets(password string) []secret {
	texts := []string{password}
	for _, derived := range []string{norm.NFC.String(password), strings.ToLower(password)} {
		if derived != password {
			texts = append(texts, derived)
		}
	}
	secrets := make([]secret, 0, 2*len(texts))
	for textIndex, text := range texts {
		kind := passwordSecret
		if textIndex > 0 {
			kind = derivedPasswordSecret
		}
		digest := sha256.Sum256([]byte(text))
		secrets = append(secrets, newSecret(kind, []byte(text)), newSecret(passwordDigestSecret, digest[:]))
	}
	return secrets
}

// tokenSecrets are a token, as its text and as the bytes that the text stands for,
// and its hash.
func tokenSecrets(test *testing.T, tokenKind, hashKind secretKind, token string) []secret {
	test.Helper()
	tokenBytes, decodeError := hex.DecodeString(token)
	if decodeError != nil {
		test.Fatalf("a %s isn't hex", tokenKind) // not the error, which could quote it
	}
	hash := sha256.Sum256([]byte(token))
	return []secret{newSecret(tokenKind, []byte(token)), newSecret(tokenKind, tokenBytes), newSecret(hashKind, hash[:])}
}

// groupedSecrets are a secret that the hub makes as base 32: in capitals and in lower
// case, each whole and in groups of four characters with each of separators between them,
// and as the bytes that the text stands for. Each has its SHA-256 after it, as digestKind. The
// first one is whole and in capitals.
func groupedSecrets(test *testing.T, kind, digestKind secretKind, text string, separators ...string) []secret {
	test.Helper()
	const groupLength = 4
	whole := strings.ToUpper(strings.ReplaceAll(text, "-", ""))
	textBytes, decodeError := base32.StdEncoding.DecodeString(whole)
	if decodeError != nil {
		test.Fatalf("a %s isn't base 32", kind) // not the error, as in tokenSecrets
	}
	groups := make([]string, 0, len(whole)/groupLength)
	for start := 0; start < len(whole); start += groupLength {
		groups = append(groups, whole[start:min(start+groupLength, len(whole))])
	}
	spellings := make([]string, 0, 3+2*len(separators))
	spellings = append(spellings, whole, strings.ToLower(whole), string(textBytes))
	for _, separator := range separators {
		inGroups := strings.Join(groups, separator)
		spellings = append(spellings, inGroups, strings.ToLower(inGroups))
	}
	secrets := make([]secret, 0, 2*len(spellings))
	for _, spelling := range spellings {
		digest := sha256.Sum256([]byte(spelling))
		secrets = append(secrets, newSecret(kind, []byte(spelling)), newSecret(digestKind, digest[:]))
	}
	return secrets
}

// recoveryCodeSecrets are a recovery code that the hub has given out. It stores the hash
// of the one that is whole and in capitals.
func recoveryCodeSecrets(test *testing.T, recoveryCode string) []secret {
	test.Helper()
	secrets := groupedSecrets(test, recoveryCodeSecret, recoveryCodeDigestSecret, recoveryCode, "-")
	secrets[1].kind = recoveryCodeHashSecret
	return secrets
}

// authenticatorKeySecrets are the key of an authenticator and a row of its QR code, which
// is made from the key.
func authenticatorKeySecrets(test *testing.T, key string, qrCode []string) []secret {
	test.Helper()
	secrets := groupedSecrets(test, authenticatorKeySecret, authenticatorKeyHashSecret, key, " ", "-")
	return append(secrets, newSecret(authenticatorKeySecret, []byte(qrCode[len(qrCode)/2])))
}

// authenticatorCodeSecrets are a code of six digits and its hash.
func authenticatorCodeSecrets(code string) []secret {
	hash := sha256.Sum256([]byte(code))
	return []secret{newSecret(authenticatorCodeSecret, []byte(code)), newSecret(authenticatorCodeHashSecret, hash[:])}
}

// searchedForms are the forms that a secret could take in the hub's output. Base64
// without padding is found in base64 with it. A longer text that has a secret in it
// isn't found once it's encoded as a whole.
var searchedForms = map[string]func([]byte) string{
	"raw":            func(value []byte) string { return string(value) },
	"hex":            hex.EncodeToString,
	"upper-case hex": func(value []byte) string { return strings.ToUpper(hex.EncodeToString(value)) },
	"base64":         base64.RawStdEncoding.EncodeToString,
	"base64url":      base64.RawURLEncoding.EncodeToString,
	"URL query":      func(value []byte) string { return url.QueryEscape(string(value)) },
	"URL path":       func(value []byte) string { return url.PathEscape(string(value)) },
	"JSON":           func(value []byte) string { return jsonText(string(value), true) },
	// As slog and a browser write it.
	"JSON with HTML characters": func(value []byte) string { return jsonText(string(value), false) },
	// A JSON document that is a text in another, such as a logged body.
	"JSON in JSON":                      func(value []byte) string { return jsonText(jsonText(string(value), true), false) },
	"JSON with HTML characters in JSON": func(value []byte) string { return jsonText(jsonText(string(value), false), false) },
	// How fmt prints a slice of bytes.
	"list of bytes": func(value []byte) string { return fmt.Sprintf("%d", value) },
}

// jsonText returns text as it is within the quotes of a JSON text.
func jsonText(text string, escapesHTML bool) string {
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(escapesHTML)
	if encodeError := encoder.Encode(text); encodeError != nil {
		panic(fmt.Sprintf("encoding a text: %v", encodeError)) // a text always encodes
	}
	return strings.TrimSuffix(strings.TrimPrefix(encoded.String(), `"`), "\"\n")
}

// placeKind is what sort of output or storage a place is.
type placeKind string

const (
	logPlace             placeKind = "log line"
	errorOutputPlace     placeKind = "standard error"
	commandOutputPlace   placeKind = "command's output"
	answerHeaderPlace    placeKind = "answer's headers"
	answerBodyPlace      placeKind = "answer's body"
	liveMessagePlace     placeKind = "live message"
	mainDatabasePlace    placeKind = "elohim.db"
	snapshotPlace        placeKind = "snapshot of elohim.db"
	auditDatabasePlace   placeKind = "audit.db"
	metricsDatabasePlace placeKind = "metrics.db"
	backupPlace          placeKind = "backup"
	otherFilePlace       placeKind = "another file"
	uiFilePlace          placeKind = "file of the UI"
	// The places that a secret belongs in, since they give it to its user.
	announcementPlace      placeKind = "announcement of the setup token"
	cookiePlace            placeKind = "cookie of an answer that starts a session"
	signInCookiePlace      placeKind = "cookie of an answer that starts an unfinished sign-in"
	setupAnswerPlace       placeKind = "answer that shows an authenticator to set up"
	recoveryCodesPlace     placeKind = "answer that shows new recovery codes"
	temporaryPasswordPlace placeKind = "output of the reset of a password"
)

// allowedSecrets has the kinds of secret that belong in a place. Any other kind of
// place may have none.
var allowedSecrets = map[placeKind]map[secretKind]struct{}{
	announcementPlace:      {setupTokenSecret: {}},
	cookiePlace:            {sessionTokenSecret: {}},
	signInCookiePlace:      {signInTokenSecret: {}},
	setupAnswerPlace:       {authenticatorKeySecret: {}},
	recoveryCodesPlace:     {recoveryCodeSecret: {}},
	temporaryPasswordPlace: {temporaryPasswordSecret: {}},
	mainDatabasePlace:      storedHashes,
	snapshotPlace:          storedHashes,
	backupPlace:            storedHashes,
}

// storedHashes are the kinds of secret that elohim.db has, and with it a backup.
var storedHashes = map[secretKind]struct{}{
	passwordHashSecret: {}, sessionTokenHashSecret: {}, recoveryCodeHashSecret: {}, signInTokenHashSecret: {},
}

// place is something that the hub gave out or stored.
type place struct {
	kind placeKind
	// name says which one it is, for a failure.
	name    string
	content []byte
	// hasRandomDigits says that any six digits turn up in it by chance: in the raw file of
	// a database, in a backup, and in the UI's own files. A code of six digits isn't
	// searched for there, only its longer forms and its hash.
	hasRandomDigits bool
}

// numberPattern finds the numbers in a text, each with its decimals, so that no part of a
// longer number is one. Two things that often have six digits by chance match as a whole
// too, and so aren't taken for a code: how long a request took, in nanoseconds, and a
// token, a hash or an ID in hex. The shortest of these is the master key's, of 16 characters.
var numberPattern = regexp.MustCompile(`"duration":[0-9]+|[0-9A-Fa-f]{16,}|[0-9]+(?:\.[0-9]+)*`)

// sixDigitNumbers returns the numbers in a place that could be a code of six digits, each
// with what is around it.
func (place place) sixDigitNumbers() map[string]string {
	const codeLength, shownLength = 6, 24
	numbers := map[string]string{}
	if place.hasRandomDigits {
		return numbers
	}
	for _, span := range numberPattern.FindAllIndex(place.content, -1) {
		start, end := span[0], span[1]
		if end-start == codeLength {
			before, after := place.content[max(0, start-shownLength):start], place.content[end:min(end+shownLength, len(place.content))]
			numbers[string(place.content[start:end])] = fmt.Sprintf(" (between %q and %q)", before, after)
		}
	}
	return numbers
}

// finding is a secret in a place that may not have it. It never shows the secret.
type finding struct {
	secret secretKind
	form   string
	place  placeKind
	name   string
	// around has what is around a code of six digits, which tells a leak from a number that
	// is the same by chance. It's empty for the other secrets.
	around string
}

// findSecrets returns every secret in a place where it doesn't belong.
func findSecrets(places []place, secrets []secret) []finding {
	var findings []finding
	for _, searched := range places {
		allowedKinds, numbers := allowedSecrets[searched.kind], sync.OnceValue(searched.sixDigitNumbers)
		for _, wanted := range secrets {
			if _, isAllowed := allowedKinds[wanted.kind]; isAllowed {
				continue
			}
			for formName, form := range wanted.forms {
				isFound, around := bytes.Contains(searched.content, form), ""
				if wanted.kind == authenticatorCodeSecret && len(form) == len(wanted.value) {
					around, isFound = numbers()[string(form)]
				}
				if isFound {
					findings = append(findings, finding{secret: wanted.kind, form: formName, place: searched.kind, name: searched.name, around: around})
				}
			}
		}
	}
	return findings
}

// placesWith returns the places that have the value itself of a secret, whether it
// belongs there or not.
func placesWith(places []place, wanted secret) []place {
	var found []place
	for _, searched := range places {
		if bytes.Contains(searched.content, wanted.value) {
			found = append(found, searched)
		}
	}
	return found
}

// databaseValues returns every value in a database whose hub has stopped, one on
// each line: in the file, a long one is in pieces.
func databaseValues(test *testing.T, path string) []byte {
	test.Helper()
	pool, openError := database.Open(context.Background(), path)
	if openError != nil {
		test.Fatal(openError)
	}
	defer func() {
		if closeError := pool.Close(); closeError != nil {
			test.Error(closeError)
		}
	}()
	var content bytes.Buffer
	for _, tableName := range queryValues(test, pool, "SELECT name FROM sqlite_master WHERE type = 'table'") {
		// A table's name can't be a parameter. These are the hub's own.
		for _, value := range queryValues(test, pool, fmt.Sprintf("SELECT * FROM %q", tableName)) {
			content.Write(value)
			content.WriteByte('\n')
		}
	}
	return content.Bytes()
}

// queryValues returns every value of every row that query gives, as text or bytes.
func queryValues(test *testing.T, pool *sql.DB, query string) [][]byte {
	test.Helper()
	rows, queryError := pool.QueryContext(context.Background(), query)
	if queryError != nil {
		test.Fatal(queryError)
	}
	defer func() {
		if closeError := rows.Close(); closeError != nil {
			test.Error(closeError)
		}
	}()
	columnNames, columnsError := rows.Columns()
	if columnsError != nil {
		test.Fatal(columnsError)
	}
	var values [][]byte
	for rows.Next() {
		row, destinations := make([][]byte, len(columnNames)), make([]any, len(columnNames))
		for columnIndex := range row {
			destinations[columnIndex] = &row[columnIndex]
		}
		if scanError := rows.Scan(destinations...); scanError != nil {
			test.Fatal(scanError)
		}
		values = append(values, row...)
	}
	if rowsError := rows.Err(); rowsError != nil {
		test.Fatal(rowsError)
	}
	return values
}
