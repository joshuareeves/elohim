package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"elohim/internal/hub/database"
)

// Tests for spec m1/vault-pki; AC numbers refer to it.

// keyMaterial is every secret byte string the hub holds, by description.
type keyMaterial map[string][]byte

// readKeyMaterial decrypts the vault of dataDirectory independently of the
// hub's code, following the stored format (AES-256-GCM, nonce prepended, the
// row's name as associated data), and returns the master key, every data
// key, every decrypted secret, each Ed25519 key's seed and private key, and
// the P-256 key's private scalar.
func readKeyMaterial(test *testing.T, dataDirectory string) keyMaterial {
	test.Helper()
	masterKey := readMasterKey(test, dataDirectory)
	material := keyMaterial{"master key": masterKey}

	pool, openError := database.Open(context.Background(), filepath.Join(dataDirectory, "elohim.db"))
	if openError != nil {
		test.Fatal(openError)
	}
	defer func() {
		if closeError := pool.Close(); closeError != nil {
			test.Error(closeError)
		}
	}()
	rows, queryError := pool.QueryContext(context.Background(), "SELECT name, wrapped_data_key, ciphertext FROM secrets")
	if queryError != nil {
		test.Fatal(queryError)
	}
	defer func() {
		if closeError := rows.Close(); closeError != nil {
			test.Error(closeError)
		}
	}()
	for rows.Next() {
		var name string
		var wrappedDataKey, ciphertext []byte
		if scanError := rows.Scan(&name, &wrappedDataKey, &ciphertext); scanError != nil {
			test.Fatal(scanError)
		}
		dataKey := decryptForTest(test, masterKey, wrappedDataKey, name)
		plaintext := decryptForTest(test, dataKey, ciphertext, name)
		material["data key of "+name] = dataKey
		material["plaintext of "+name] = plaintext
		parsedKey, parseError := x509.ParsePKCS8PrivateKey(plaintext)
		if parseError != nil {
			test.Fatalf("secret %s isn't a PKCS #8 private key: %v", name, parseError)
		}
		switch privateKey := parsedKey.(type) {
		case ed25519.PrivateKey:
			material["seed of "+name] = privateKey.Seed()
			material["private key of "+name] = privateKey
		case *ecdsa.PrivateKey:
			scalar, scalarError := privateKey.Bytes()
			if scalarError != nil {
				test.Fatal(scalarError)
			}
			material["private scalar of "+name] = scalar
		default:
			test.Fatalf("secret %s is a %T, want an Ed25519 or ECDSA key", name, parsedKey)
		}
	}
	if rowsError := rows.Err(); rowsError != nil {
		test.Fatal(rowsError)
	}
	if len(material) != 1+2*4+3 {
		test.Fatalf("found %d pieces of key material, want the master key, 4 for each of the two Ed25519 keys and 3 for the P-256 key", len(material))
	}
	return material
}

// readMasterKey returns the master key of a hub's data folder.
func readMasterKey(test *testing.T, dataDirectory string) []byte {
	test.Helper()
	content, readError := os.ReadFile(filepath.Clean(filepath.Join(dataDirectory, "master.key")))
	if readError != nil {
		test.Fatal(readError)
	}
	masterKey, decodeError := base64.StdEncoding.DecodeString(strings.TrimSpace(strings.TrimPrefix(string(content), "elohim-master-key-v1:")))
	if decodeError != nil {
		test.Fatal(decodeError)
	}
	return masterKey
}

func decryptForTest(test *testing.T, key, sealed []byte, name string) []byte {
	test.Helper()
	block, blockError := aes.NewCipher(key)
	if blockError != nil {
		test.Fatal(blockError)
	}
	authenticatedCipher, cipherModeError := cipher.NewGCMWithRandomNonce(block)
	if cipherModeError != nil {
		test.Fatal(cipherModeError)
	}
	plaintext, openError := authenticatedCipher.Open(nil, nil, sealed, []byte(name))
	if openError != nil {
		test.Fatalf("decrypting %s: %v", name, openError)
	}
	return plaintext
}

// encodings are the ways key material could end up in text output.
var encodings = map[string]func([]byte) string{
	"raw":            func(data []byte) string { return string(data) },
	"hex":            hex.EncodeToString,
	"upper-case hex": func(data []byte) string { return strings.ToUpper(hex.EncodeToString(data)) },
	"base64":         base64.StdEncoding.EncodeToString,
	"raw base64":     base64.RawStdEncoding.EncodeToString,
	"base64url":      base64.RawURLEncoding.EncodeToString,
	// How fmt prints an ECDSA key's private scalar.
	"decimal": func(data []byte) string { return new(big.Int).SetBytes(data).String() },
}

// checkNoKeyMaterial fails the test for every piece of material found in
// output in any encoding.
func checkNoKeyMaterial(test *testing.T, where string, output []byte, material keyMaterial) {
	test.Helper()
	for description, secret := range material {
		for encodingName, encode := range encodings {
			if bytes.Contains(output, []byte(encode(secret))) {
				test.Errorf("%s contains the %s (%s)", where, description, encodingName)
			}
		}
	}
}

// damageTLSCertificate makes the stored TLS certificate unreadable, so that
// the next start replaces it.
func damageTLSCertificate(test *testing.T, dataDirectory string) {
	test.Helper()
	pool, openError := database.Open(context.Background(), filepath.Join(dataDirectory, "elohim.db"))
	if openError != nil {
		test.Fatal(openError)
	}
	_, updateError := pool.ExecContext(context.Background(), "UPDATE tls_certificates SET certificate = x'3000'")
	if closeError := pool.Close(); updateError != nil || closeError != nil {
		test.Fatal(errors.Join(updateError, closeError))
	}
}

// restoreWithTypedKeys restores the backup of the hub in dataDirectory on a new machine, with the
// hub's master key given in every way, also in the wrong place, and returns all that this printed.
func restoreWithTypedKeys(test *testing.T, dataDirectory, backupPath string) string {
	test.Helper()
	keyLine, backupName := masterKeyLine(test, dataDirectory), filepath.Base(backupPath)
	newDirectory := newEmptyDirectory(test)
	var output strings.Builder
	for _, testCase := range []struct {
		input        string
		arguments    []string
		wantExitCode int
	}{
		{"", nil, 0},
		{"", []string{keyLine}, 1},
		{"", []string{"--" + keyLine}, 1},
		{"", []string{"replaced-data", keyLine}, 1},
		{keyLine + " trailing", []string{backupName}, 1},
		{keyLine[:len(keyLine)-1], []string{backupName}, 1},
		{strings.TrimPrefix(keyLine, "elohim-master-key-v1:"), []string{backupName}, 1},
		{keyLine, []string{backupName}, 0},
		{"", []string{backupName}, 0},
		{"", []string{"replaced-data"}, 0},
		{"", []string{"--delete-replaced"}, 0},
	} {
		exitCode, printed, message := runRestoreCommand(test, newDirectory, filepath.Dir(backupPath), testCase.input, testCase.arguments...)
		if exitCode != testCase.wantExitCode {
			test.Errorf("restoring: exit code %d, want %d:\n%s", exitCode, testCase.wantExitCode, message)
		}
		output.WriteString(printed)
		output.WriteString(message)
	}
	return output.String()
}

// AC-13: across a first start, a restart and a failed start, no output line
// or error contains the master key, a data key or a private key; the CA
// fingerprint and hub pin are logged, and the same both times. AC-8, AC-9,
// AC-17: no key material is stored in plaintext in any database file
// (elohim.db, audit.db and their WAL files): private keys are only in the
// vault, encrypted, and audit entries hold no key material. m2/hub-tls AC-2:
// all of that holds for the TLS certificate's key too, and for the old and the
// new one across a replacement and a reset, which also prints none of them, nor
// does one that fails. m2/backup AC-4: none of it is in a backup either.
// m2/backup AC-9: the command "restore" prints none of it, wherever the key was typed.
func TestNoKeyMaterialInAnyOutput(test *testing.T) {
	dataDirectory := filepath.Join(test.TempDir(), "data")
	var output bytes.Buffer
	pins := map[string]struct{}{}
	fingerprints := map[string]struct{}{}
	material := keyMaterial{}
	for _, run := range []string{"first start", "restart", "restart that replaces the TLS certificate"} {
		if run == "restart that replaces the TLS certificate" {
			damageTLSCertificate(test, dataDirectory)
		}
		address := freeLoopbackAddress(test)
		process := startHubProcess(test, "ELOHIM_DATA_DIR="+dataDirectory, "ELOHIM_LISTEN="+address)
		waitUntilServing(test, process, address)
		if signalError := process.command.Process.Signal(syscall.SIGTERM); signalError != nil {
			test.Fatal(signalError)
		}
		if exitCode := process.wait(test); exitCode != 0 {
			test.Fatalf("%s: exit code %d, want 0; stdout:\n%s", run, exitCode, process.standardOutput)
		}
		for _, entry := range logLines(test, process.standardOutput.String()) {
			if pin, isString := entry["pin"].(string); isString && entry["msg"] == "hub identity ready" {
				pins[pin] = struct{}{}
			}
			if fingerprint, isString := entry["fingerprint"].(string); isString && entry["msg"] == "agent CA ready" {
				fingerprints[fingerprint] = struct{}{}
			}
		}
		output.Write(process.standardOutput.Bytes())
		output.Write(process.standardError.Bytes())
		maps.Copy(material, readKeyMaterial(test, dataDirectory))
	}
	reset := startProcess(test, []string{"tls", "reset"}, "ELOHIM_DATA_DIR="+dataDirectory)
	if exitCode := reset.wait(test); exitCode != 0 {
		test.Fatalf("the reset: exit code %d, want 0; stderr:\n%s", exitCode, reset.standardError)
	}
	output.Write(reset.standardOutput.Bytes())
	output.Write(reset.standardError.Bytes())
	maps.Copy(material, readKeyMaterial(test, dataDirectory))
	if want := 1 + 2*4 + 3*3; len(material) != want {
		test.Errorf("%d pieces of key material over all starts and the reset, want %d: those of the replaced TLS keys too", len(material), want)
	}
	if len(pins) != 1 || len(fingerprints) != 1 {
		test.Errorf("logged pins %v and fingerprints %v, want one of each, the same on every start", pins, fingerprints)
	}

	backupPath, _ := makeBackup(test, dataDirectory)
	backupContent, backupReadError := os.ReadFile(filepath.Clean(backupPath))
	if backupReadError != nil {
		test.Fatal(backupReadError)
	}
	checkNoKeyMaterial(test, "a backup", backupContent, material)
	output.WriteString(restoreWithTypedKeys(test, dataDirectory, backupPath))

	// A failed start whose key file holds the real key in a malformed line:
	// the format error must not repeat it.
	keyFile := filepath.Join(dataDirectory, "master.key")
	if removeError := os.Remove(keyFile); removeError != nil {
		test.Fatal(removeError)
	}
	malformed := fmt.Sprintf("elohim-master-key-v1:%s trailing\n", base64.StdEncoding.EncodeToString(material["master key"]))
	if writeError := os.WriteFile(keyFile, []byte(malformed), 0o400); writeError != nil {
		test.Fatal(writeError)
	}
	failed := startHubProcess(test, "ELOHIM_DATA_DIR="+dataDirectory, "ELOHIM_LISTEN="+freeLoopbackAddress(test))
	if exitCode := failed.wait(test); exitCode == 0 {
		test.Error("the hub started with a malformed key file")
	}
	output.Write(failed.standardOutput.Bytes())
	output.Write(failed.standardError.Bytes())
	if !strings.Contains(failed.standardOutput.String(), "invalid format") {
		test.Errorf("the failed start didn't report the format error; stdout:\n%s", failed.standardOutput)
	}
	failedReset := startProcess(test, []string{"tls", "reset"}, "ELOHIM_DATA_DIR="+dataDirectory)
	if exitCode := failedReset.wait(test); exitCode == 0 || !strings.Contains(failedReset.standardError.String(), "invalid format") {
		test.Errorf("the reset with a malformed key file: exit code %d, want non-zero and the format error; stderr:\n%s", exitCode, failedReset.standardError)
	}
	output.Write(failedReset.standardOutput.Bytes())
	output.Write(failedReset.standardError.Bytes())

	checkNoKeyMaterial(test, "the hub's output", output.Bytes(), material)
	entries, listError := os.ReadDir(dataDirectory)
	if listError != nil {
		test.Fatal(listError)
	}
	scanned := map[string]struct{}{}
	for _, entry := range entries {
		if entry.IsDir() || entry.Name() == "master.key" {
			continue
		}
		fileContent, fileReadError := os.ReadFile(filepath.Clean(filepath.Join(dataDirectory, entry.Name())))
		if fileReadError != nil {
			test.Fatal(fileReadError)
		}
		checkNoKeyMaterial(test, entry.Name(), fileContent, material)
		scanned[entry.Name()] = struct{}{}
	}
	for _, name := range []string{"elohim.db", "audit.db"} {
		if _, found := scanned[name]; !found {
			test.Errorf("%s wasn't scanned; files: %v", name, scanned)
		}
	}
}
