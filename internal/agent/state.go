package agent

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
)

// stateFileName is the one file in the state folder.
const stateFileName = "agent-state.json"

// stateFileVersion is the only state file format this agent reads and
// writes.
const stateFileVersion = 1

// maximumStateFileBytes caps how much of the state file is read. A real one
// is about a kilobyte.
const maximumStateFileBytes = 64 * 1024

// ErrNoState is returned by LoadState when the state folder holds no state
// file: the agent was never enrolled there.
var ErrNoState = errors.New("no enrollment found")

// ErrInvalidState is returned by LoadState and SaveState for a state that
// is neither a pending enrollment nor an enrolled agent. The wrapping error
// names the problem.
var ErrInvalidState = errors.New("invalid agent state")

// State is everything the agent keeps between starts. It is one of two
// things:
//
//   - a pending enrollment: HubPin, PrivateKey and Token, with no
//     Certificate, as the enroll command stores it;
//   - an enrolled agent: HubPin, PrivateKey and the Certificate the hub
//     signed for that key, with no Token.
//
// It holds the agent's private key and, while pending, its token, so it
// prints as a summary through fmt, slog and JSON.
type State struct {
	// HubPin is the pin of the hub's identity key, in agentprotocol.HubPin's
	// form.
	HubPin string
	// PrivateKey is the agent's key.
	PrivateKey ed25519.PrivateKey
	// Token is the enrollment token; nil once enrolled.
	Token Token
	// Certificate is the agent's current certificate; nil while pending.
	Certificate *x509.Certificate
	// UsedTokenHash is the SHA-256 of the token this agent enrolled with,
	// so that enrolling with it again changes nothing; nil while pending.
	// Never the token.
	UsedTokenHash []byte
}

// Enrolled reports whether the state holds a certificate, rather than a
// pending enrollment.
func (state State) Enrolled() bool {
	return state.Certificate != nil
}

// Format prints only whether the agent is enrolled, for every verb, so the
// key and the token can't reach a log line or an error message through fmt.
func (state State) Format(formatState fmt.State, _ rune) {
	// fmt.Formatter has no way to report a write error.
	_, _ = io.WriteString(formatState, state.summary())
}

// LogValue logs only whether the agent is enrolled.
func (state State) LogValue() slog.Value {
	return slog.StringValue(state.summary())
}

// MarshalJSON encodes only whether the agent is enrolled, so a state inside
// a value that is logged or encoded as JSON doesn't carry its secrets.
// SaveState writes the state file from its own type.
func (state State) MarshalJSON() ([]byte, error) {
	return json.Marshal(state.summary())
}

func (state State) summary() string {
	if state.Enrolled() {
		return "[agent state: enrolled]"
	}
	return "[agent state: enrollment pending]"
}

// check returns an error wrapping ErrInvalidState, naming the problem,
// unless state is a pending enrollment or an enrolled agent.
func (state State) check() error {
	if pinError := checkHubPin(state.HubPin); pinError != nil {
		return fmt.Errorf("%w: the hub pin %w", ErrInvalidState, pinError)
	}
	if len(state.PrivateKey) != ed25519.PrivateKeySize {
		return fmt.Errorf("%w: no Ed25519 private key", ErrInvalidState)
	}
	hasToken := len(state.Token) > 0
	switch {
	case hasToken && state.Enrolled():
		return fmt.Errorf("%w: both an enrollment token and a certificate", ErrInvalidState)
	case !hasToken && !state.Enrolled():
		return fmt.Errorf("%w: neither an enrollment token nor a certificate", ErrInvalidState)
	case hasToken:
		if len(state.Token) != tokenBytes {
			return fmt.Errorf("%w: the enrollment token isn't %d bytes", ErrInvalidState, tokenBytes)
		}
		if len(state.UsedTokenHash) > 0 {
			return fmt.Errorf("%w: a used token's hash beside a pending enrollment", ErrInvalidState)
		}
	default:
		certificateKey, isEd25519 := state.Certificate.PublicKey.(ed25519.PublicKey)
		if !isEd25519 || !certificateKey.Equal(state.PrivateKey.Public()) {
			return fmt.Errorf("%w: the certificate isn't for the agent's key", ErrInvalidState)
		}
		if len(state.UsedTokenHash) > 0 && len(state.UsedTokenHash) != sha256.Size {
			return fmt.Errorf("%w: the used token's hash isn't a SHA-256", ErrInvalidState)
		}
	}
	return nil
}

// stateFile is the state file's JSON. Byte fields are base64.
type stateFile struct {
	Version int    `json:"version"`
	HubPin  string `json:"hubPin"`
	// PrivateKey is PKCS #8 in DER.
	PrivateKey []byte `json:"privateKey"`
	Token      []byte `json:"token,omitempty"`
	// Certificate is X.509 in DER.
	Certificate   []byte `json:"certificate,omitempty"`
	UsedTokenHash []byte `json:"usedTokenHash,omitempty"`
}

// stateFileHeader reads only the version, so a file from a newer agent is
// reported as that rather than as unknown fields.
type stateFileHeader struct {
	Version int `json:"version"`
}

// LoadState reads the agent's state from stateDirectory. Call it once, at
// start: afterwards the running agent's state lives in memory, and only
// SaveState touches the folder.
//
// It returns an error wrapping ErrNoState when the folder or its state file
// doesn't exist, and one wrapping ErrInvalidState, naming the problem, when
// the file isn't a pending enrollment or an enrolled agent in this agent's
// format. Errors never contain the file's contents.
func LoadState(stateDirectory string) (State, error) {
	return loadState(stateDirectory, runtime.GOOS)
}

// loadState is LoadState on operatingSystem, one of Go's GOOS values.
func loadState(stateDirectory, operatingSystem string) (State, error) {
	path := filepath.Join(stateDirectory, stateFileName)
	content, readError := readStateFile(path)
	if errors.Is(readError, os.ErrNotExist) {
		if operatingSystem == "windows" {
			if missingError := checkStateFolderExists(stateDirectory); missingError != nil {
				return State{}, fmt.Errorf("%w: %w", ErrNoState, missingError)
			}
		}
		return State{}, fmt.Errorf("%w in %s: run elohim-agent enroll first, or set both ELOHIM_AGENT_HUB_PIN and ELOHIM_AGENT_TOKEN", ErrNoState, stateDirectory)
	}
	if readError != nil {
		return State{}, readError
	}
	state, parseError := parseStateFile(content)
	if parseError != nil {
		return State{}, fmt.Errorf("%s: %w", path, parseError)
	}
	return state, nil
}

// checkStateFolderExists is for Windows, where only the installer may create
// the state folder: Go ignores a folder's mode there, so one that the agent
// created would let every user read its key. With the folder gone, what helps
// is installing the agent again, not enrolling it.
func checkStateFolderExists(stateDirectory string) error {
	if _, inspectError := os.Stat(stateDirectory); errors.Is(inspectError, os.ErrNotExist) {
		return fmt.Errorf("the state folder %s is missing: install the agent again, with a new bundle from Elohim", stateDirectory)
	}
	// Any other problem shows when the folder is used.
	return nil
}

func readStateFile(path string) (_ []byte, readError error) {
	file, openError := os.Open(filepath.Clean(path))
	if openError != nil {
		return nil, fmt.Errorf("opening the state file: %w", openError)
	}
	defer func() {
		if closeError := file.Close(); closeError != nil {
			readError = errors.Join(readError, fmt.Errorf("closing the state file %s: %w", path, closeError))
		}
	}()
	content, readFileError := io.ReadAll(io.LimitReader(file, maximumStateFileBytes+1))
	if readFileError != nil {
		return nil, fmt.Errorf("reading the state file %s: %w", path, readFileError)
	}
	if len(content) > maximumStateFileBytes {
		return nil, fmt.Errorf("%w: %s is larger than %d bytes, far more than an agent's state", ErrInvalidState, path, maximumStateFileBytes)
	}
	return content, nil
}

// parseStateFile decodes and checks a state file's content. The JSON and
// key decoders' own errors are dropped: they quote what they stopped at,
// and the file holds secrets.
func parseStateFile(content []byte) (State, error) {
	var header stateFileHeader
	if json.Unmarshal(content, &header) != nil {
		return State{}, fmt.Errorf("%w: not a JSON object with a version number", ErrInvalidState)
	}
	if header.Version != stateFileVersion {
		return State{}, fmt.Errorf("%w: format version %d, and this agent reads only version %d", ErrInvalidState, header.Version, stateFileVersion)
	}
	var stored stateFile
	decoder := json.NewDecoder(bytes.NewReader(content))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&stored) != nil {
		return State{}, fmt.Errorf("%w: not in the version %d format (an unknown or mistyped field)", ErrInvalidState, stateFileVersion)
	}

	parsedKey, keyError := x509.ParsePKCS8PrivateKey(stored.PrivateKey)
	if keyError != nil {
		return State{}, fmt.Errorf("%w: the private key isn't PKCS #8", ErrInvalidState)
	}
	privateKey, isEd25519 := parsedKey.(ed25519.PrivateKey)
	if !isEd25519 {
		return State{}, fmt.Errorf("%w: the private key isn't Ed25519", ErrInvalidState)
	}
	state := State{HubPin: stored.HubPin, PrivateKey: privateKey, Token: stored.Token, UsedTokenHash: stored.UsedTokenHash}
	if len(stored.Certificate) > 0 {
		certificate, certificateError := x509.ParseCertificate(stored.Certificate)
		if certificateError != nil {
			return State{}, fmt.Errorf("%w: the certificate: %w", ErrInvalidState, certificateError)
		}
		state.Certificate = certificate
	}
	if checkError := state.check(); checkError != nil {
		return State{}, checkError
	}
	return state, nil
}

// SaveState stores state as the agent's whole state in stateDirectory,
// replacing whatever was there: an earlier key, token and certificate are
// gone once it returns. The folder is created, owner-only, if it's missing,
// except on Windows, where a missing folder is an error
// (checkStateFolderExists).
//
// The replacement is atomic: the state is written to a temporary file in
// the same folder, synced and renamed over the state file, so a crash
// leaves either the old state or the new, never a mix (a renewal's new key
// and certificate arrive together or not at all). The file is readable by
// its owner only.
//
// It returns an error wrapping ErrInvalidState, and stores nothing, when
// state is neither a pending enrollment nor an enrolled agent.
func SaveState(stateDirectory string, state State) error {
	return saveState(stateDirectory, state, runtime.GOOS)
}

// saveState is SaveState on operatingSystem, one of Go's GOOS values.
func saveState(stateDirectory string, state State, operatingSystem string) error {
	if checkError := state.check(); checkError != nil {
		return checkError
	}
	encodedKey, keyError := x509.MarshalPKCS8PrivateKey(state.PrivateKey)
	if keyError != nil {
		return fmt.Errorf("encoding the agent's key: %w", keyError)
	}
	stored := stateFile{
		Version: stateFileVersion, HubPin: state.HubPin, PrivateKey: encodedKey, Token: []byte(state.Token), UsedTokenHash: state.UsedTokenHash,
	}
	if state.Enrolled() {
		stored.Certificate = state.Certificate.Raw
	}
	//nolint:gosec // G117: the state file is where the agent's key is stored; it goes nowhere but that owner-only file.
	content, encodeError := json.Marshal(stored)
	if encodeError != nil {
		return fmt.Errorf("encoding the agent's state: %w", encodeError)
	}

	if operatingSystem == "windows" {
		if missingError := checkStateFolderExists(stateDirectory); missingError != nil {
			return missingError
		}
	} else if createError := os.MkdirAll(stateDirectory, 0o700); createError != nil {
		// An existing folder keeps its mode: its permissions are the
		// installer's business (spec m1/install-bundles).
		return fmt.Errorf("creating the state folder: %w", createError)
	}
	// os.CreateTemp creates the file with mode 0600.
	temporaryFile, createError := os.CreateTemp(stateDirectory, fmt.Sprintf(".%s-*", stateFileName))
	if createError != nil {
		return fmt.Errorf("creating the state file in %s: %w", stateDirectory, createError)
	}
	temporaryPath := temporaryFile.Name()
	if writeError := writeAndClose(temporaryFile, content); writeError != nil {
		removeError := os.Remove(temporaryPath)
		return errors.Join(fmt.Errorf("writing the state file %s: %w", temporaryPath, writeError), removeError)
	}
	path := filepath.Join(stateDirectory, stateFileName)
	if renameError := os.Rename(temporaryPath, path); renameError != nil {
		removeError := os.Remove(temporaryPath)
		return errors.Join(fmt.Errorf("moving the state file into place at %s: %w", path, renameError), removeError)
	}
	return syncDirectory(stateDirectory)
}

// writeAndClose writes content to file and syncs it. It stops at the first
// failure, but always closes.
func writeAndClose(file *os.File, content []byte) error {
	if _, writeError := file.Write(content); writeError != nil {
		return errors.Join(writeError, file.Close())
	}
	if syncError := file.Sync(); syncError != nil {
		return errors.Join(syncError, file.Close())
	}
	return file.Close()
}

// syncDirectory makes a rename in directory durable.
func syncDirectory(directory string) error {
	if runtime.GOOS == "windows" {
		// Windows can't sync a folder handle, and NTFS journals the rename.
		return nil
	}
	handle, openError := os.Open(filepath.Clean(directory))
	if openError != nil {
		return fmt.Errorf("opening %s to sync it: %w", directory, openError)
	}
	syncError := handle.Sync()
	if closeError := handle.Close(); syncError != nil || closeError != nil {
		return fmt.Errorf("syncing %s: %w", directory, errors.Join(syncError, closeError))
	}
	return nil
}

// hasHubPin reports whether hubPin is the pin state holds.
func (state State) hasHubPin(hubPin string) bool {
	return subtle.ConstantTimeCompare([]byte(state.HubPin), []byte(hubPin)) == 1
}

// hasEnrollment reports whether enrolling with enrollment would only repeat
// what state already is: an agent that enrolled with this token, whatever
// the pin, or a pending enrollment with this pin and token. It's false for an
// enrolled agent with no recorded token hash, which can't tell.
func (state State) hasEnrollment(enrollment EnrollConfig) bool {
	if state.Enrolled() {
		tokenHash := sha256.Sum256(enrollment.Token)
		return subtle.ConstantTimeCompare(state.UsedTokenHash, tokenHash[:]) == 1
	}
	return subtle.ConstantTimeCompare(state.Token, enrollment.Token) == 1 && state.hasHubPin(enrollment.HubPin)
}

// logUnchanged logs that enrollment, which state already has, changes
// nothing, with a warning if its pin isn't the one the agent keeps.
func logUnchanged(logger *slog.Logger, state State, enrollment EnrollConfig) {
	logger.Info("nothing to enroll: the agent already has the enrollment of this token", "enrolled", state.Enrolled())
	if !state.hasHubPin(enrollment.HubPin) {
		logger.Warn("the hub pin given isn't the one the agent enrolled with, which it keeps; to change hubs, enroll with a new token")
	}
}

// storeEnrollment generates a new Ed25519 key and stores it with
// enrollment's pin and token as a pending enrollment, replacing whatever the
// state folder held. It returns the state it stored.
func storeEnrollment(enrollment EnrollConfig) (State, error) {
	_, privateKey, generateError := ed25519.GenerateKey(rand.Reader)
	if generateError != nil {
		return State{}, fmt.Errorf("generating the agent's key: %w", generateError)
	}
	pending := State{HubPin: enrollment.HubPin, PrivateKey: privateKey, Token: enrollment.Token}
	if saveError := SaveState(enrollment.StateDirectory, pending); saveError != nil {
		return State{}, fmt.Errorf("storing the enrollment: %w", saveError)
	}
	return pending, nil
}

// Enroll is the enroll command: it generates a new Ed25519 key and stores
// it with the hub pin and the token as a pending enrollment in the state
// folder, replacing any earlier key, token and certificate at once. That
// includes a state that can't be read or isn't valid: enrolling is the way to
// repair one. A running agent reads the folder only at start, so restart it
// afterwards.
//
// With the token the agent already enrolled with, or the pin and token
// already pending, it changes nothing and succeeds, so that installing twice
// with the same token doesn't end a working identity. The log says which of
// the two happened.
func Enroll(config EnrollConfig, logger *slog.Logger) error {
	state, loadError := LoadState(config.StateDirectory)
	if loadError == nil && state.hasEnrollment(config) {
		logUnchanged(logger, state, config)
		return nil
	}
	if loadError != nil && !errors.Is(loadError, ErrNoState) {
		logger.Warn("replacing an agent state that can't be used", "error", loadError)
	}
	if _, storeError := storeEnrollment(config); storeError != nil {
		return storeError
	}
	logger.Info("enrollment stored; start or restart the agent to use it", "stateDirectory", config.StateDirectory, "hubPin", config.HubPin)
	return nil
}

// stateForRun returns the state the run command starts with: the one in the
// state folder, after enrolling with config.Enrollment where that's called
// for. It enrolls when there is no state yet, when another pin or token is
// pending, and when the agent enrolled with another token.
//
// Unlike Enroll it never replaces a state that is invalid or can't be read,
// and returns LoadState's error for it: an older agent started by mistake
// reads a newer state as invalid, and would end a good identity. For an
// enrolled agent with no recorded token hash it can't know whether the token
// is new, so it keeps that state too, with a warning.
func stateForRun(config RunConfig, logger *slog.Logger) (State, error) {
	state, loadError := LoadState(config.StateDirectory)
	if config.Enrollment == nil {
		return state, loadError
	}
	enrollment := *config.Enrollment
	switch {
	case errors.Is(loadError, ErrNoState):
		logger.Info("no enrollment yet: enrolling with the hub pin and token of the variables")
	case loadError != nil:
		return State{}, loadError
	case state.hasEnrollment(enrollment):
		logUnchanged(logger, state, enrollment)
		return state, nil
	case !state.Enrolled():
		logger.Info("replacing the pending enrollment: the variables hold another hub pin or token")
	case len(state.UsedTokenHash) == 0:
		logger.Warn("keeping the agent's enrollment and ignoring the token of the variables: the state doesn't record which token was used; to enroll again, run elohim-agent enroll")
		return state, nil
	default:
		logger.Warn("enrolling again and giving up the agent's certificate: ELOHIM_AGENT_TOKEN isn't the token it enrolled with")
	}
	return storeEnrollment(enrollment)
}
