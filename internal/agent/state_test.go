package agent

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// readStoredState decodes the state file in stateDirectory as loose JSON,
// independently of the package's own reader.
func readStoredState(test *testing.T, stateDirectory string) map[string]any {
	test.Helper()
	content, readError := os.ReadFile(filepath.Clean(filepath.Join(stateDirectory, stateFileName)))
	if readError != nil {
		test.Fatal(readError)
	}
	var stored map[string]any
	if decodeError := json.Unmarshal(content, &stored); decodeError != nil {
		test.Fatal(decodeError)
	}
	return stored
}

// writeStoredState replaces the state file in stateDirectory with stored.
func writeStoredState(test *testing.T, stateDirectory string, stored map[string]any) {
	test.Helper()
	content, encodeError := json.Marshal(stored)
	if encodeError != nil {
		test.Fatal(encodeError)
	}
	if writeError := os.WriteFile(filepath.Join(stateDirectory, stateFileName), content, 0o600); writeError != nil {
		test.Fatal(writeError)
	}
}

// wantMode fails the test unless path has the mode want, or on Windows, which
// has no modes, unless it can be written.
func wantMode(test *testing.T, path string, want os.FileMode) {
	test.Helper()
	details, inspectError := os.Stat(path)
	if inspectError != nil {
		test.Fatal(inspectError)
	}
	want = fileModeOnThisSystem(want)
	if details.IsDir() && runtime.GOOS == "windows" {
		want = 0o777
	}
	if mode := details.Mode().Perm(); mode != want {
		test.Errorf("%s has mode %04o, want %04o", path, mode, want)
	}
}

// AC-8: enroll generates a new Ed25519 key and stores key, pin and token in
// the state folder, in one versioned file of mode 0600 with the key as
// PKCS #8, creating the folder with mode 0700.
func TestEnrollStoresANewKeyWithThePinAndToken(test *testing.T) {
	stateDirectory := unenrolledStateDirectory(test)
	token, _ := newToken(test)

	if enrollError := Enroll(EnrollConfig{StateDirectory: stateDirectory, HubPin: validPin, Token: token}, discardLogger()); enrollError != nil {
		test.Fatal(enrollError)
	}

	wantMode(test, stateDirectory, 0o700)
	wantMode(test, filepath.Join(stateDirectory, stateFileName), 0o600)
	entries, listError := os.ReadDir(stateDirectory)
	if listError != nil {
		test.Fatal(listError)
	}
	if len(entries) != 1 || entries[0].Name() != stateFileName {
		test.Errorf("the state folder holds %v, want only %s", entries, stateFileName)
	}

	var stored stateFile
	content, readError := os.ReadFile(filepath.Clean(filepath.Join(stateDirectory, stateFileName)))
	if readError != nil {
		test.Fatal(readError)
	}
	if decodeError := json.Unmarshal(content, &stored); decodeError != nil {
		test.Fatal(decodeError)
	}
	if stored.Version != 1 || stored.HubPin != validPin || !bytes.Equal(stored.Token, token) || stored.Certificate != nil {
		test.Errorf("stored version %d, pin %s, certificate %d bytes; want version 1, the pin, the token and no certificate",
			stored.Version, stored.HubPin, len(stored.Certificate))
	}
	storedKey, keyError := x509.ParsePKCS8PrivateKey(stored.PrivateKey)
	if keyError != nil {
		test.Fatalf("the stored key isn't PKCS #8: %v", keyError)
	}
	if _, isEd25519 := storedKey.(ed25519.PrivateKey); !isEd25519 {
		test.Errorf("the stored key is a %T, want Ed25519", storedKey)
	}

	state, loadError := LoadState(stateDirectory)
	if loadError != nil {
		test.Fatal(loadError)
	}
	if state.Enrolled() || state.HubPin != validPin || !bytes.Equal(state.Token, token) || !state.PrivateKey.Equal(storedKey) {
		test.Errorf("loaded state = %v, want the pending enrollment that was stored", state)
	}
}

// AC-15 of m1/install-bundles: on Windows a missing state folder isn't
// created, whether the state is a new enrollment or a renewed certificate.
// Both that and loading the state say to install the agent again. A folder
// that is there is used as elsewhere.
func TestStateFolderIsNotCreatedOnWindows(test *testing.T) {
	stateDirectory := filepath.Join(test.TempDir(), "state")
	token, _ := newToken(test)
	const wantAdvice = "is missing: install the agent again"

	_, linuxLoadError := loadState(stateDirectory, "linux")
	if !errors.Is(linuxLoadError, ErrNoState) || strings.Contains(linuxLoadError.Error(), wantAdvice) {
		test.Errorf("on Linux, loading the state gives %v, want ErrNoState with the advice to enroll", linuxLoadError)
	}
	_, thisSystemLoadError := loadState(stateDirectory, runtime.GOOS)
	if _, loadError := LoadState(stateDirectory); fmt.Sprint(loadError) != fmt.Sprint(thisSystemLoadError) {
		test.Errorf("LoadState gives %v, want this system's %v", loadError, thisSystemLoadError)
	}
	if _, loadError := loadState(stateDirectory, "windows"); !errors.Is(loadError, ErrNoState) || !strings.Contains(loadError.Error(), wantAdvice) {
		test.Errorf("loading the state gives %v, want ErrNoState with %q", loadError, wantAdvice)
	}
	for _, state := range []State{pendingState(test, validPin), enrolledWith(test, token)} {
		if saveError := saveState(stateDirectory, state, "windows"); saveError == nil || !strings.Contains(saveError.Error(), wantAdvice) {
			test.Errorf("saving %v gives %v, want an error with %q", state, saveError, wantAdvice)
		}
		if _, inspectError := os.Stat(stateDirectory); !errors.Is(inspectError, os.ErrNotExist) {
			test.Errorf("after saving %v, looking for the folder gives %v, want that it isn't there", state, inspectError)
		}
	}

	if createError := os.Mkdir(stateDirectory, 0o700); createError != nil {
		test.Fatal(createError)
	}
	if _, loadError := loadState(stateDirectory, "windows"); !errors.Is(loadError, ErrNoState) || strings.Contains(loadError.Error(), wantAdvice) {
		test.Errorf("from an empty folder, loading the state gives %v, want ErrNoState with the advice to enroll", loadError)
	}
	if saveError := saveState(stateDirectory, pendingState(test, validPin), "windows"); saveError != nil {
		test.Fatal(saveError)
	}
	if _, loadError := loadState(stateDirectory, "windows"); loadError != nil {
		test.Error(loadError)
	}
}

// AC-8: enroll replaces any earlier key and certificate, with a different
// key each time, and leaves an existing folder's mode alone.
func TestEnrollReplacesAnEarlierKeyAndCertificate(test *testing.T) {
	stateDirectory := filepath.Join(test.TempDir(), "state")
	if createError := os.Mkdir(stateDirectory, 0o750); createError != nil {
		test.Fatal(createError)
	}
	earlier := enrolledState(test, validPin)
	if saveError := SaveState(stateDirectory, earlier); saveError != nil {
		test.Fatal(saveError)
	}
	token, _ := newToken(test)
	newPin := "sha256:" + fmt.Sprintf("%064x", 1)

	if enrollError := Enroll(EnrollConfig{StateDirectory: stateDirectory, HubPin: newPin, Token: token}, discardLogger()); enrollError != nil {
		test.Fatal(enrollError)
	}

	state, loadError := LoadState(stateDirectory)
	if loadError != nil {
		test.Fatal(loadError)
	}
	if state.Enrolled() || state.Certificate != nil {
		test.Error("the earlier certificate survived enroll")
	}
	if state.PrivateKey.Equal(earlier.PrivateKey) {
		test.Error("the earlier key survived enroll")
	}
	if state.HubPin != newPin || !bytes.Equal(state.Token, token) {
		test.Errorf("loaded state = %v, want the new pin and token", state)
	}
	if _, hasCertificate := readStoredState(test, stateDirectory)["certificate"]; hasCertificate {
		test.Error("the state file still holds a certificate")
	}
	wantMode(test, stateDirectory, 0o750)
	wantMode(test, filepath.Join(stateDirectory, stateFileName), 0o600)
	entries, listError := os.ReadDir(stateDirectory)
	if listError != nil {
		test.Fatal(listError)
	}
	if len(entries) != 1 {
		test.Errorf("the state folder holds %v, want only the state file", entries)
	}

	secondToken, _ := newToken(test)
	if enrollError := Enroll(EnrollConfig{StateDirectory: stateDirectory, HubPin: newPin, Token: secondToken}, discardLogger()); enrollError != nil {
		test.Fatal(enrollError)
	}
	second, secondLoadError := LoadState(stateDirectory)
	if secondLoadError != nil {
		test.Fatal(secondLoadError)
	}
	if second.PrivateKey.Equal(state.PrivateKey) {
		test.Error("two enrollments stored the same key")
	}
}

// AC-8 (state): an enrolled agent's state, with its certificate and the
// hash of the token it used, comes back as it was saved.
func TestEnrolledStateRoundTrips(test *testing.T) {
	stateDirectory := test.TempDir()
	token, _ := newToken(test)
	tokenHash := sha256.Sum256(token)
	saved := enrolledState(test, validPin)
	saved.UsedTokenHash = tokenHash[:]

	if saveError := SaveState(stateDirectory, saved); saveError != nil {
		test.Fatal(saveError)
	}
	loaded, loadError := LoadState(stateDirectory)
	if loadError != nil {
		test.Fatal(loadError)
	}

	if !loaded.Enrolled() || !loaded.Certificate.Equal(saved.Certificate) || !loaded.PrivateKey.Equal(saved.PrivateKey) ||
		loaded.HubPin != validPin || loaded.Token != nil || !bytes.Equal(loaded.UsedTokenHash, tokenHash[:]) {
		test.Errorf("loaded state = %v, want the enrolled state that was saved", loaded)
	}
	if _, hasToken := readStoredState(test, stateDirectory)["token"]; hasToken {
		test.Error("an enrolled agent's state file holds a token")
	}
}

// AC-9: a state folder that doesn't exist, or holds no state file, is
// reported as no enrollment.
func TestLoadStateWithoutAStateFile(test *testing.T) {
	for _, stateDirectory := range []string{test.TempDir(), filepath.Join(test.TempDir(), "missing")} {
		if _, loadError := LoadState(stateDirectory); !errors.Is(loadError, ErrNoState) {
			test.Errorf("%s: error = %v, want ErrNoState", stateDirectory, loadError)
		}
	}
}

// AC-9: a state file that is neither a pending enrollment (pin, key and
// token) nor an enrolled agent (pin, key and certificate) is refused with
// an error that names the problem and never repeats the token.
func TestLoadStateRefusesAnythingButPendingOrEnrolled(test *testing.T) {
	enrolled := enrolledState(test, validPin)
	otherAgent := enrolledState(test, validPin)
	cases := []struct {
		name string
		// change edits a valid pending enrollment's stored form.
		change      func(stored map[string]any)
		wantProblem string
	}{
		{name: "key only", change: func(stored map[string]any) { delete(stored, "token") }, wantProblem: "neither an enrollment token nor a certificate"},
		{
			name:        "token and certificate",
			change:      func(stored map[string]any) { stored["certificate"] = enrolled.Certificate.Raw },
			wantProblem: "both an enrollment token and a certificate",
		},
		{name: "no key", change: func(stored map[string]any) { delete(stored, "privateKey") }, wantProblem: "private key"},
		{name: "key isn't PKCS #8", change: func(stored map[string]any) { stored["privateKey"] = []byte("key") }, wantProblem: "private key isn't PKCS #8"},
		{name: "no pin", change: func(stored map[string]any) { delete(stored, "hubPin") }, wantProblem: "hub pin"},
		{name: "invalid pin", change: func(stored map[string]any) { stored["hubPin"] = "sha256:ABC" }, wantProblem: "hub pin"},
		{name: "short token", change: func(stored map[string]any) { stored["token"] = []byte("short") }, wantProblem: "token isn't 32 bytes"},
		{
			name:        "used token's hash while pending",
			change:      func(stored map[string]any) { stored["usedTokenHash"] = make([]byte, 32) },
			wantProblem: "used token's hash",
		},
		{
			name: "certificate for another key",
			change: func(stored map[string]any) {
				delete(stored, "token")
				stored["certificate"] = otherAgent.Certificate.Raw
			},
			wantProblem: "certificate isn't for the agent's key",
		},
		{
			name: "certificate that doesn't parse",
			change: func(stored map[string]any) {
				delete(stored, "token")
				stored["certificate"] = []byte("certificate")
			},
			wantProblem: "certificate",
		},
		{name: "newer version", change: func(stored map[string]any) { stored["version"] = 2 }, wantProblem: "format version 2"},
		{name: "no version", change: func(stored map[string]any) { delete(stored, "version") }, wantProblem: "format version 0"},
		{name: "unknown field", change: func(stored map[string]any) { stored["extra"] = true }, wantProblem: "unknown or mistyped field"},
		{name: "mistyped field", change: func(stored map[string]any) { stored["token"] = 7 }, wantProblem: "unknown or mistyped field"},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			stateDirectory := test.TempDir()
			pending := pendingState(test, validPin)
			if saveError := SaveState(stateDirectory, pending); saveError != nil {
				test.Fatal(saveError)
			}
			stored := readStoredState(test, stateDirectory)
			testCase.change(stored)
			writeStoredState(test, stateDirectory, stored)

			_, loadError := LoadState(stateDirectory)

			if !errors.Is(loadError, ErrInvalidState) {
				test.Fatalf("error = %v, want ErrInvalidState", loadError)
			}
			if !bytes.Contains([]byte(loadError.Error()), []byte(testCase.wantProblem)) {
				test.Errorf("error = %v, want it to name the problem: %s", loadError, testCase.wantProblem)
			}
			wantNoSecret(test, "the error", loadError.Error(), pending.Token)
		})
	}
}

// AC-9: a state file that isn't JSON, or is far too large, is refused
// without its content in the error.
func TestLoadStateRefusesAFileThatIsNotAStateFile(test *testing.T) {
	token, tokenText := newToken(test)
	contents := map[string][]byte{
		"not JSON":       []byte(tokenText),
		"truncated JSON": []byte(`{"version":1,"hubPin":"` + tokenText),
		"too large":      bytes.Repeat([]byte(" "), maximumStateFileBytes+1),
	}
	for name, content := range contents {
		test.Run(name, func(test *testing.T) {
			stateDirectory := test.TempDir()
			if writeError := os.WriteFile(filepath.Join(stateDirectory, stateFileName), content, 0o600); writeError != nil {
				test.Fatal(writeError)
			}
			_, loadError := LoadState(stateDirectory)
			if !errors.Is(loadError, ErrInvalidState) {
				test.Fatalf("error = %v, want ErrInvalidState", loadError)
			}
			wantNoSecret(test, "the error", loadError.Error(), token)
		})
	}
}

// AC-8 (atomic store): a state that is neither pending nor enrolled is
// never written, and the state already stored stays as it was.
func TestSaveStateRefusesAnInvalidStateAndKeepsTheStoredOne(test *testing.T) {
	stateDirectory := test.TempDir()
	stored := pendingState(test, validPin)
	if saveError := SaveState(stateDirectory, stored); saveError != nil {
		test.Fatal(saveError)
	}

	keyOnly := State{HubPin: validPin, PrivateKey: newKey(test)}
	if saveError := SaveState(stateDirectory, keyOnly); !errors.Is(saveError, ErrInvalidState) {
		test.Fatalf("error = %v, want ErrInvalidState", saveError)
	}

	loaded, loadError := LoadState(stateDirectory)
	if loadError != nil {
		test.Fatal(loadError)
	}
	if !loaded.PrivateKey.Equal(stored.PrivateKey) {
		test.Error("the stored state changed")
	}
}

// The token and the key never reach a log line or an error through fmt or
// slog, whatever the verb: a state and a token print as placeholders.
func TestStateAndTokenPrintWithoutSecrets(test *testing.T) {
	state := pendingState(test, validPin)
	config := EnrollConfig{StateDirectory: "state", HubPin: validPin, Token: state.Token}
	logOutput := &bytes.Buffer{}
	logger := slog.New(slog.NewJSONHandler(logOutput, nil))
	logger.Info("state", "state", state, "token", state.Token, "config", config, "nested", struct{ State State }{state})

	printed := fmt.Sprintf("%v %+v %#v %s %x %q %v %+v %#v %s %x %v %+v %#v",
		state, state, state, state, state, state, state.Token, state.Token, state.Token, state.Token, state.Token, config, config, config) +
		fmt.Sprint(&state, []State{state}) + logOutput.String()

	wantNoSecret(test, "the printed text", printed, state.Token)
	keyBytes := []byte(state.PrivateKey)
	encodedKey, encodeError := x509.MarshalPKCS8PrivateKey(state.PrivateKey)
	if encodeError != nil {
		test.Fatal(encodeError)
	}
	for _, form := range []string{
		fmt.Sprintf("%x", keyBytes[:8]), fmt.Sprintf("%v", keyBytes[:8]), fmt.Sprintf("%v", []byte(state.Token)[:8]),
		base64.StdEncoding.EncodeToString(keyBytes)[:16], base64.StdEncoding.EncodeToString(encodedKey)[20:40],
	} {
		if bytes.Contains([]byte(printed), []byte(form[:len(form)-1])) {
			test.Errorf("the printed text contains secret bytes (%s): %s", form, printed)
		}
	}
}
