package vault

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// randomKeyLine returns a valid master key file line for a fresh random key,
// so no key is ever written into the code.
func randomKeyLine(test *testing.T) string {
	test.Helper()
	key := make([]byte, masterKeySize)
	if _, randomError := rand.Read(key); randomError != nil {
		test.Fatal(randomError)
	}
	return fmt.Sprintf("elohim-master-key-v1:%s\n", base64.StdEncoding.EncodeToString(key))
}

// writeKeyFile writes content to path with exactly mode (Chmod, because the
// umask filters WriteFile's mode).
func writeKeyFile(test *testing.T, path, content string, mode fs.FileMode) {
	test.Helper()
	if writeError := os.WriteFile(path, []byte(content), 0o600); writeError != nil {
		test.Fatal(writeError)
	}
	//nolint:gosec // G302: some tests need a loose mode on purpose.
	if modeError := os.Chmod(path, mode); modeError != nil {
		test.Fatal(modeError)
	}
}

// createKeyFile generates a master key and writes it to path.
func createKeyFile(test *testing.T, path string) masterKey {
	test.Helper()
	key, generateError := generateMasterKey()
	if generateError != nil {
		test.Fatal(generateError)
	}
	if writeError := writeMasterKeyFile(path, key); writeError != nil {
		test.Fatal(writeError)
	}
	return key
}

// AC-2: a generated key file is one line in the v1 format, holds 32 bytes,
// has mode 0400, reads back as the same key, and leaves no temporary file.
func TestWriteMasterKeyFileWritesTheDecidedFormatOwnerReadOnly(test *testing.T) {
	directory := test.TempDir()
	path := filepath.Join(directory, "master.key")

	created := createKeyFile(test, path)

	content, readError := os.ReadFile(filepath.Clean(path))
	if readError != nil {
		test.Fatal(readError)
	}
	linePattern := regexp.MustCompile(`^elohim-master-key-v1:([A-Za-z0-9+/]{43}=)\n$`)
	match := linePattern.FindSubmatch(content)
	if match == nil {
		test.Fatalf("key file isn't one elohim-master-key-v1:<base64> line (%d bytes)", len(content))
	}
	decoded, decodeError := base64.StdEncoding.DecodeString(string(match[1]))
	if decodeError != nil || len(decoded) != 32 || !bytes.Equal(decoded, created.material) {
		test.Errorf("key file holds %d bytes (%v), want the 32 generated", len(decoded), decodeError)
	}
	fileDetails, inspectError := os.Stat(path)
	if inspectError != nil {
		test.Fatal(inspectError)
	}
	if permissions := fileDetails.Mode().Perm(); permissions != 0o400 {
		test.Errorf("key file mode %04o, want 0400", permissions)
	}
	entries, listError := os.ReadDir(directory)
	if listError != nil {
		test.Fatal(listError)
	}
	if len(entries) != 1 {
		test.Errorf("directory holds %d entries, want only master.key (no temporary file left)", len(entries))
	}

	reread, rereadError := readMasterKeyFile(path)
	if rereadError != nil || reread.id != created.id {
		test.Errorf("reading the generated file back: ID %q (%v), want %q", reread.id, rereadError, created.id)
	}
}

// AC-2: two generated keys differ (crypto/rand, not a fixed value).
func TestGenerateMasterKeyGivesADifferentKeyEachTime(test *testing.T) {
	first, firstError := generateMasterKey()
	second, secondError := generateMasterKey()
	if firstError != nil || secondError != nil {
		test.Fatal(errors.Join(firstError, secondError))
	}
	if bytes.Equal(first.material, second.material) {
		test.Error("two generated master keys are equal")
	}
}

// AC-4: owner-only modes are accepted; any group or other permission is
// refused with ErrMasterKeyPermissions.
func TestReadMasterKeyFileChecksPermissions(test *testing.T) {
	cases := []struct {
		mode      fs.FileMode
		wantError error
	}{
		{0o400, nil},
		{0o600, nil},
		{0o440, ErrMasterKeyPermissions},
		{0o404, ErrMasterKeyPermissions},
		{0o410, ErrMasterKeyPermissions},
		{0o644, ErrMasterKeyPermissions},
	}
	for _, testCase := range cases {
		test.Run(fmt.Sprintf("%04o", testCase.mode), func(test *testing.T) {
			path := filepath.Join(test.TempDir(), "master.key")
			writeKeyFile(test, path, randomKeyLine(test), testCase.mode)

			_, readError := readMasterKeyFile(path)

			if !errors.Is(readError, testCase.wantError) || (testCase.wantError == nil) != (readError == nil) {
				test.Errorf("error %v, want %v", readError, testCase.wantError)
			}
			if readError != nil && !strings.Contains(readError.Error(), "chmod 0400") {
				test.Errorf("error %q doesn't say how to fix it", readError)
			}
		})
	}
}

// AC-4, AC-13: a malformed or oversized (over 1 KiB) file is refused with
// ErrMasterKeyFormat and an unknown version with ErrMasterKeyVersion; a
// trailing \n or \r\n is accepted; no error repeats the file's content.
func TestReadMasterKeyFileChecksFormatAndVersion(test *testing.T) {
	validLine := randomKeyLine(test)
	encodedKey := strings.TrimSuffix(strings.TrimPrefix(validLine, "elohim-master-key-v1:"), "\n")
	shortKey := base64.StdEncoding.EncodeToString(make([]byte, 16))
	cases := []struct {
		name      string
		content   string
		wantError error
	}{
		{"valid with newline", validLine, nil},
		{"valid without newline", strings.TrimSuffix(validLine, "\n"), nil},
		{"valid with CRLF", strings.TrimSuffix(validLine, "\n") + "\r\n", nil},
		{"empty", "", ErrMasterKeyFormat},
		{"bare base64", encodedKey + "\n", ErrMasterKeyFormat},
		{"wrong prefix", "elohim-key-v1:" + encodedKey, ErrMasterKeyFormat},
		{"no separator", "elohim-master-key-v1" + encodedKey, ErrMasterKeyFormat},
		{"16 bytes", "elohim-master-key-v1:" + shortKey, ErrMasterKeyFormat},
		{"not base64", "elohim-master-key-v1:" + strings.Repeat("!", 44), ErrMasterKeyFormat},
		{"unpadded base64", "elohim-master-key-v1:" + strings.TrimSuffix(encodedKey, "="), ErrMasterKeyFormat},
		{"two lines", validLine + validLine, ErrMasterKeyFormat},
		{"trailing space", strings.TrimSuffix(validLine, "\n") + " ", ErrMasterKeyFormat},
		{"oversized", validLine + strings.Repeat("A", 2*maxMasterKeyFileSize), ErrMasterKeyFormat},
		{"garbage version", fmt.Sprintf("elohim-master-key-%s:%s", encodedKey, encodedKey), ErrMasterKeyFormat},
		{"version 2", "elohim-master-key-v2:" + encodedKey, ErrMasterKeyVersion},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			path := filepath.Join(test.TempDir(), "master.key")
			writeKeyFile(test, path, testCase.content, 0o400)

			_, readError := readMasterKeyFile(path)

			if !errors.Is(readError, testCase.wantError) || (testCase.wantError == nil) != (readError == nil) {
				test.Fatalf("error %v, want %v", readError, testCase.wantError)
			}
			if readError != nil && strings.Contains(readError.Error(), encodedKey[:16]) {
				test.Errorf("error %q repeats the key file's content", readError)
			}
		})
	}
}

// AC-4: a non-regular file, a file over 1 KiB and a malformed line are each
// refused with ErrMasterKeyFormat, but each with its own message.
func TestReadMasterKeyFileGivesEachRefusalItsOwnMessage(test *testing.T) {
	cases := []struct {
		name   string
		create func(test *testing.T, path string)
	}{
		{"malformed line", func(test *testing.T, path string) {
			writeKeyFile(test, path, "not a key\n", 0o400)
		}},
		{"directory", func(test *testing.T, path string) {
			if createDirectoryError := os.Mkdir(path, 0o700); createDirectoryError != nil {
				test.Fatal(createDirectoryError)
			}
		}},
		{"over 1 KiB", func(test *testing.T, path string) {
			writeKeyFile(test, path, randomKeyLine(test)+strings.Repeat("A", maxMasterKeyFileSize), 0o400)
		}},
	}
	messages := map[string]string{}
	for _, testCase := range cases {
		path := filepath.Join(test.TempDir(), "master.key")
		testCase.create(test, path)

		_, readError := readMasterKeyFile(path)

		if !errors.Is(readError, ErrMasterKeyFormat) {
			test.Fatalf("%s: error %v, want ErrMasterKeyFormat", testCase.name, readError)
		}
		// Paths differ between cases; the rest of the message must not.
		messages[testCase.name] = strings.ReplaceAll(readError.Error(), path, "<path>")
	}
	for _, name := range []string{"directory", "over 1 KiB"} {
		if messages[name] == messages["malformed line"] {
			test.Errorf("the %s error %q is the same as the malformed line's", name, messages[name])
		}
	}
	if messages["directory"] == messages["over 1 KiB"] {
		test.Errorf("the directory and oversized errors are the same: %q", messages["directory"])
	}
	if !strings.Contains(messages["directory"], "not a regular file") || !strings.Contains(messages["over 1 KiB"], "larger than 1024 bytes") {
		test.Errorf("messages %q, want each to say what's wrong", messages)
	}
}

// m2/backup, AC-9: a key is taken as a user types it: the line of a key file with any space around
// it. Anything else is refused like a key file, and no error repeats it.
func TestParseMasterKey(test *testing.T) {
	line := strings.TrimSpace(randomKeyLine(test))
	path := filepath.Join(test.TempDir(), "master.key")
	writeKeyFile(test, path, line, 0o400)
	wantKey, readError := readMasterKeyFile(path)
	if readError != nil {
		test.Fatal(readError)
	}
	for _, text := range []string{line, line + "\n", " \t" + line + " \r\n", "\n\n\u00a0" + line + "\u2003\n"} {
		if keyVault, parseError := ParseMasterKey([]byte(text)); parseError != nil || keyVault.MasterKeyID() != wantKey.id {
			test.Errorf("a line with %d characters of space gives %v, want the key", len(text)-len(line), parseError)
		}
	}
	encodedKey := strings.TrimPrefix(line, "elohim-master-key-v1:")
	for text, wantError := range map[string]error{
		"": ErrMasterKeyFormat, encodedKey: ErrMasterKeyFormat, line[:len(line)-1]: ErrMasterKeyFormat, line + " " + line: ErrMasterKeyFormat,
		"elohim-master-key-v1: " + encodedKey: ErrMasterKeyFormat, "elohim-master-key-v2:" + encodedKey: ErrMasterKeyVersion,
	} {
		if _, parseError := ParseMasterKey([]byte(text)); !errors.Is(parseError, wantError) || strings.Contains(fmt.Sprint(parseError), encodedKey[:16]) {
			test.Errorf("a wrong line of %d characters gives an error that isn't %v, or that repeats the key", len(text), wantError)
		}
	}
}

// m2/backup, ACs 9 and 11: a restore writes the key that a backup was made with, in the form of a
// master key file, and tells by a key's ID which one is in a file.
// The file is for its owner only from the start, and never replaces another one.
func TestWriteMasterKeyFileOfAVaultWritesTheSameKey(test *testing.T) {
	folder := test.TempDir()
	path, newPath := filepath.Join(folder, "master.key"), filepath.Join(folder, "new.key")
	key := createKeyFile(test, path)
	keyVault, openError := OpenExisting(context.Background(), nil, path)
	if openError != nil {
		test.Fatal(openError)
	}
	if writeError := keyVault.WriteMasterKeyFile(newPath); writeError != nil {
		test.Fatal(writeError)
	}

	writtenKey, readError := readMasterKeyFile(newPath)
	if readError != nil || !bytes.Equal(writtenKey.material, key.material) {
		test.Errorf("the file has another key, or none (%v)", readError)
	}
	if keyID, identifyError := MasterKeyFileID(newPath); identifyError != nil || keyID != keyVault.MasterKeyID() {
		test.Errorf("the file's key has the ID %s (%v), want %s", keyID, identifyError, keyVault.MasterKeyID())
	}
	fileDetails, inspectError := os.Stat(newPath)
	if inspectError != nil {
		test.Fatal(inspectError)
	}
	if permissions := fileDetails.Mode().Perm(); permissions != 0o400 {
		test.Errorf("the file has the mode %04o, want 0400", permissions)
	}

	otherPath, otherContent := filepath.Join(folder, "other.key"), randomKeyLine(test)
	writeKeyFile(test, otherPath, otherContent, 0o600)
	if writeError := keyVault.WriteMasterKeyFile(otherPath); !errors.Is(writeError, os.ErrExist) {
		test.Errorf("writing to a file that is there gives %v, want os.ErrExist", writeError)
	}
	if content, contentError := os.ReadFile(filepath.Clean(otherPath)); contentError != nil || string(content) != otherContent {
		test.Errorf("the file that was there has changed (%v)", contentError)
	}
}

// m2/backup, AC-9: a missing file is told apart from one that has no usable key.
func TestMasterKeyFileIDOfAnUnusableFile(test *testing.T) {
	path := filepath.Join(test.TempDir(), "master.key")
	if _, missingError := MasterKeyFileID(path); !errors.Is(missingError, ErrMasterKeyMissing) {
		test.Errorf("for a missing file the error is %v, want ErrMasterKeyMissing", missingError)
	}
	writeKeyFile(test, path, "damaged", 0o400)
	if keyID, damageError := MasterKeyFileID(path); damageError == nil || errors.Is(damageError, ErrMasterKeyMissing) || keyID != "" {
		test.Errorf("for a damaged file it returns %q and %v", keyID, damageError)
	}
}
