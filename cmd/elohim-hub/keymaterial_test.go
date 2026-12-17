package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"fmt"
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
// key, every decrypted secret, and each Ed25519 key's seed and private key.
func readKeyMaterial(test *testing.T, dataDirectory string) keyMaterial {
	test.Helper()
	content, readError := os.ReadFile(filepath.Clean(filepath.Join(dataDirectory, "master.key")))
	if readError != nil {
		test.Fatal(readError)
	}
	masterKey, decodeError := base64.StdEncoding.DecodeString(strings.TrimSpace(strings.TrimPrefix(string(content), "elohim-master-key-v1:")))
	if decodeError != nil {
		test.Fatal(decodeError)
	}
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
		privateKey, isEd25519 := parsedKey.(ed25519.PrivateKey)
		if !isEd25519 {
			test.Fatalf("secret %s is a %T, want an Ed25519 key", name, parsedKey)
		}
		material["seed of "+name] = privateKey.Seed()
		material["private key of "+name] = privateKey
	}
	if rowsError := rows.Err(); rowsError != nil {
		test.Fatal(rowsError)
	}
	if len(material) != 1+2*4 {
		test.Fatalf("found %d pieces of key material, want the master key and 4 for each of the two private keys", len(material))
	}
	return material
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

// AC-13: across a first start, a restart and a failed start, no output line
// or error contains the master key, a data key or a private key; the CA
// fingerprint and hub pin are logged, and the same both times. AC-8, AC-9,
// AC-17: no key material is stored in plaintext in any database file
// (elohim.db, audit.db and their WAL files): private keys are only in the
// vault, encrypted, and audit entries hold no key material.
func TestNoKeyMaterialInAnyOutput(test *testing.T) {
	dataDirectory := filepath.Join(test.TempDir(), "data")
	var output bytes.Buffer
	pins := map[string]struct{}{}
	fingerprints := map[string]struct{}{}
	for _, run := range []string{"first start", "restart"} {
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
	}
	if len(pins) != 1 || len(fingerprints) != 1 {
		test.Errorf("logged pins %v and fingerprints %v, want one of each, the same on both starts", pins, fingerprints)
	}
	material := readKeyMaterial(test, dataDirectory)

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
