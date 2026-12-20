package agent

import (
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"path/filepath"
	"regexp"
	"strconv"

	"elohim/internal/shared/agentprotocol"
)

// defaultListenAddress is every interface on the agent port of spec
// m1/agent-enrollment.
const defaultListenAddress = ":7475"

// defaultHostRoot is where an agent that isn't in a container sees its
// machine's file system.
const defaultHostRoot = "/"

// Packaging is how the agent was installed, which decides what an update
// replaces.
type Packaging int

const (
	// PackagingNative is an agent that the service manager runs from its own
	// program file.
	PackagingNative Packaging = iota
	// PackagingContainer is an agent in a container, from the release's image.
	PackagingContainer
)

// containerPackaging is the one value of ELOHIM_AGENT_PACKAGING. The agent's
// image sets it; without it the agent is a native one.
const containerPackaging = "container"

// tokenBytes is the length of an enrollment token.
const tokenBytes = 32

// hubPinPattern is exactly what the hub hands out: agentprotocol.HubPin's
// form, lower case only, so one key has one pin text.
var hubPinPattern = regexp.MustCompile(fmt.Sprintf("^%s[0-9a-f]{64}$", agentprotocol.HubPinPrefix))

// tokenPattern is the token as the hub shows it: 64 lower-case hexadecimal
// characters. hex.DecodeString alone would also take upper case.
var tokenPattern = regexp.MustCompile("^[0-9a-f]{64}$")

// Token is a one-time enrollment token: its 32 raw bytes. It is a secret, so
// it prints as a placeholder through fmt, slog and JSON; only code that sends it
// to the pinned hub or stores it in the state file reads its bytes.
type Token []byte

// Format prints a placeholder for every verb, so the token can't reach a log
// line or an error message through fmt.
func (Token) Format(state fmt.State, _ rune) {
	// fmt.Formatter has no way to report a write error.
	_, _ = io.WriteString(state, "[enrollment token]")
}

// LogValue logs a placeholder instead of the token.
func (Token) LogValue() slog.Value {
	return slog.StringValue("[enrollment token]")
}

// MarshalJSON encodes a placeholder, so a token inside a value that is
// logged or encoded as JSON isn't written out as base64. The state file
// stores the bytes themselves.
func (Token) MarshalJSON() ([]byte, error) {
	return []byte(`"[enrollment token]"`), nil
}

// ParseToken decodes a token from the text the hub showed: exactly 64
// lower-case hexadecimal characters. The error never contains any part of
// text.
func ParseToken(text string) (Token, error) {
	if !tokenPattern.MatchString(text) {
		return nil, errors.New("must be 64 lower-case hexadecimal characters, as the hub showed it")
	}
	token, decodeError := hex.DecodeString(text)
	if decodeError != nil {
		// Unreachable after the pattern check; the decode error is dropped
		// because it quotes the character it stopped at.
		return nil, errors.New("must be 64 lower-case hexadecimal characters, as the hub showed it")
	}
	return token, nil
}

// checkHubPin accepts exactly "sha256:" and 64 lower-case hexadecimal
// characters.
func checkHubPin(hubPin string) error {
	if !hubPinPattern.MatchString(hubPin) {
		return fmt.Errorf("must be %s followed by 64 lower-case hexadecimal characters, as the hub showed it", agentprotocol.HubPinPrefix)
	}
	return nil
}

// EnrollConfig holds the enroll command's settings, which the run command
// can have too (RunConfig.Enrollment). LoadEnrollConfig and LoadRunConfig
// produce and validate it; a value built by hand, as tests do, must
// already meet the invariants on its fields, because Enroll checks only what
// the state file requires.
type EnrollConfig struct {
	// StateDirectory is the agent's state folder. Always absolute.
	StateDirectory string
	// HubPin is the pin of the only key the agent will ever accept as the
	// hub's, in agentprotocol.HubPin's form.
	HubPin string
	// Token is the one-time token the hub issued for this machine: 32 bytes.
	Token Token
}

// RunConfig holds the run command's settings. LoadRunConfig produces and
// validates it; a value built by hand, as tests do, must already meet the
// invariants on its fields, because Run passes them on unchecked.
type RunConfig struct {
	// StateDirectory is the agent's state folder. Always absolute.
	StateDirectory string
	// ListenAddress is the host:port the agent listens on for the hub, with
	// a numeric port.
	ListenAddress string
	// HostRoot is the folder the machine's file system is seen under: "/",
	// or where a container mounts its host's root. Always absolute. On Linux
	// the metrics and the machine's details are read through it; Windows
	// doesn't use it.
	HostRoot string
	// Packaging is how this agent was installed.
	Packaging Packaging
	// DockerSocketPath is where an agent in a container reaches the Docker
	// daemon that runs it, to be updated. LoadRunConfig always sets the one
	// place where the agent's compose file mounts it.
	DockerSocketPath string
	// Enrollment is what to enroll with when the state folder calls for it;
	// nil when the pin and token variables aren't set. Its StateDirectory is
	// this configuration's.
	Enrollment *EnrollConfig
}

// LoadEnrollConfig reads the enroll command's settings from command-line
// flags (arguments, without the program and command names) and environment
// variables (through lookupEnvironment, e.g. os.Getenv). A flag overrides
// its variable; an empty variable counts as unset. Usage text for -help goes
// to usageOutput; a flag error prints nothing.
//
// It returns flag.ErrHelp when help was requested, and otherwise an error
// naming the setting at fault. No error and no usage text contains the
// token or any other argument: pass it as ELOHIM_AGENT_TOKEN to keep it off the process list too.
func LoadEnrollConfig(arguments []string, lookupEnvironment func(string) string, usageOutput io.Writer) (EnrollConfig, error) {
	flags := flag.NewFlagSet("elohim-agent enroll", flag.ContinueOnError)
	// The variables aren't the flags' defaults: -help prints defaults, and
	// one of them is the token.
	stateDirectory := flags.String("state-dir", "",
		"folder for the agent's key and certificate, created if missing (env ELOHIM_AGENT_STATE_DIR, required)")
	hubPinFlag := flags.String("hub-pin", "",
		"the hub's pin, sha256:<64 hexadecimal characters>, shown when the machine was registered (env ELOHIM_AGENT_HUB_PIN, required)")
	tokenFlag := flags.String("token", "",
		"the one-time enrollment token shown when the machine was registered (env ELOHIM_AGENT_TOKEN, required)")
	// The flag package quotes what it couldn't parse, in its error and in
	// what it prints, and a mistyped command line (--token<value>) could put
	// the token there. So its output is dropped and its error replaced.
	flags.SetOutput(io.Discard)
	parseError := flags.Parse(arguments)
	if errors.Is(parseError, flag.ErrHelp) {
		flags.SetOutput(usageOutput)
		flags.Usage()
		return EnrollConfig{}, flag.ErrHelp
	}
	if parseError != nil {
		return EnrollConfig{}, errors.New("unknown or incomplete flag: see elohim-agent enroll -help")
	}
	if flags.NArg() > 0 {
		// Not quoted, for the same reason.
		return EnrollConfig{}, errors.New("unexpected argument: settings are flags or ELOHIM_AGENT_* variables")
	}

	absoluteStateDirectory, directoryError := stateDirectorySetting(valueOr(*stateDirectory, lookupEnvironment("ELOHIM_AGENT_STATE_DIR")))
	if directoryError != nil {
		return EnrollConfig{}, directoryError
	}
	hubPin := valueOr(*hubPinFlag, lookupEnvironment("ELOHIM_AGENT_HUB_PIN"))
	if hubPin == "" {
		return EnrollConfig{}, errors.New("ELOHIM_AGENT_HUB_PIN (--hub-pin) is required")
	}
	if pinError := checkHubPin(hubPin); pinError != nil {
		// The value isn't quoted: with the pin and the token swapped, it is
		// the token.
		return EnrollConfig{}, fmt.Errorf("ELOHIM_AGENT_HUB_PIN (--hub-pin): %w", pinError)
	}
	tokenText := valueOr(*tokenFlag, lookupEnvironment("ELOHIM_AGENT_TOKEN"))
	if tokenText == "" {
		return EnrollConfig{}, errors.New("ELOHIM_AGENT_TOKEN (--token) is required")
	}
	token, tokenError := ParseToken(tokenText)
	if tokenError != nil {
		return EnrollConfig{}, fmt.Errorf("ELOHIM_AGENT_TOKEN (--token): %w", tokenError)
	}
	return EnrollConfig{StateDirectory: absoluteStateDirectory, HubPin: hubPin, Token: token}, nil
}

// LoadRunConfig reads the run command's settings from command-line flags
// (arguments, without the program and command names) and environment
// variables (through lookupEnvironment, e.g. os.Getenv). A flag overrides
// its variable; an empty variable counts as unset. Usage text for -help goes
// to usageOutput; a flag error prints nothing. The pin and token to enroll
// with come only from ELOHIM_AGENT_HUB_PIN and ELOHIM_AGENT_TOKEN, which must
// be set together or not at all. The packaging comes only from
// ELOHIM_AGENT_PACKAGING, which the agent's image sets: it isn't for a user to
// choose, so there is no flag and the usage text doesn't have it.
//
// It returns flag.ErrHelp when help was requested, and otherwise an error
// naming the setting at fault. No error and no usage text contains an
// argument or a setting's value.
func LoadRunConfig(arguments []string, lookupEnvironment func(string) string, usageOutput io.Writer) (RunConfig, error) {
	flags := flag.NewFlagSet("elohim-agent run", flag.ContinueOnError)
	stateDirectory := flags.String("state-dir", "",
		"folder holding the agent's key and certificate, written by enroll, or by run itself when ELOHIM_AGENT_HUB_PIN and ELOHIM_AGENT_TOKEN are set (env ELOHIM_AGENT_STATE_DIR, required)")
	listenFlag := flags.String("listen", "",
		fmt.Sprintf("host:port to listen on for the hub (env ELOHIM_AGENT_LISTEN, default %s)", defaultListenAddress))
	hostRootFlag := flags.String("host-root", "",
		fmt.Sprintf("folder the host's file system is seen under, for the metrics and the machine's details on Linux: in a container, where the host's / is mounted (env ELOHIM_AGENT_HOST_ROOT, default %s)",
			defaultHostRoot))
	// As in LoadEnrollConfig: the flag package quotes what it couldn't
	// parse, and a command line meant for enroll could put the token there.
	flags.SetOutput(io.Discard)
	parseError := flags.Parse(arguments)
	if errors.Is(parseError, flag.ErrHelp) {
		flags.SetOutput(usageOutput)
		flags.Usage()
		return RunConfig{}, flag.ErrHelp
	}
	if parseError != nil {
		return RunConfig{}, errors.New("unknown or incomplete flag: see elohim-agent run -help")
	}
	if flags.NArg() > 0 {
		// Not quoted, for the same reason.
		return RunConfig{}, errors.New("unexpected argument: settings are flags or ELOHIM_AGENT_* variables")
	}

	absoluteStateDirectory, directoryError := stateDirectorySetting(valueOr(*stateDirectory, lookupEnvironment("ELOHIM_AGENT_STATE_DIR")))
	if directoryError != nil {
		return RunConfig{}, directoryError
	}
	listenAddress := valueOr(*listenFlag, valueOr(lookupEnvironment("ELOHIM_AGENT_LISTEN"), defaultListenAddress))
	if listenError := checkListenAddress(listenAddress); listenError != nil {
		return RunConfig{}, fmt.Errorf("ELOHIM_AGENT_LISTEN (--listen): %w", listenError)
	}
	hostRoot := valueOr(*hostRootFlag, valueOr(lookupEnvironment("ELOHIM_AGENT_HOST_ROOT"), defaultHostRoot))
	absoluteHostRoot, hostRootError := filepath.Abs(hostRoot)
	if hostRootError != nil {
		// Not quoted, as in stateDirectorySetting.
		return RunConfig{}, fmt.Errorf("ELOHIM_AGENT_HOST_ROOT (--host-root): %w", hostRootError)
	}
	packaging, packagingError := packagingFromVariable(lookupEnvironment)
	if packagingError != nil {
		return RunConfig{}, packagingError
	}
	enrollment, enrollmentError := enrollmentFromVariables(absoluteStateDirectory, lookupEnvironment)
	if enrollmentError != nil {
		return RunConfig{}, enrollmentError
	}
	return RunConfig{
		StateDirectory: absoluteStateDirectory, ListenAddress: listenAddress, HostRoot: absoluteHostRoot, Packaging: packaging,
		DockerSocketPath: DockerSocketPath, Enrollment: enrollment,
	}, nil
}

// packagingFromVariable returns the packaging that ELOHIM_AGENT_PACKAGING
// names. Its error doesn't quote the value, as everywhere here.
func packagingFromVariable(lookupEnvironment func(string) string) (Packaging, error) {
	switch lookupEnvironment("ELOHIM_AGENT_PACKAGING") {
	case "":
		return PackagingNative, nil
	case containerPackaging:
		return PackagingContainer, nil
	default:
		return PackagingNative, fmt.Errorf("ELOHIM_AGENT_PACKAGING must be %q, as the agent's image sets it, or not be set", containerPackaging)
	}
}

// enrollmentFromVariables returns what ELOHIM_AGENT_HUB_PIN and
// ELOHIM_AGENT_TOKEN say to enroll stateDirectory with, or nil when neither
// is set. Its errors quote neither value: with the two swapped, the pin is
// the token.
func enrollmentFromVariables(stateDirectory string, lookupEnvironment func(string) string) (*EnrollConfig, error) {
	hubPin := lookupEnvironment("ELOHIM_AGENT_HUB_PIN")
	tokenText := lookupEnvironment("ELOHIM_AGENT_TOKEN")
	switch {
	case hubPin == "" && tokenText == "":
		return nil, nil
	case hubPin == "":
		return nil, errors.New("ELOHIM_AGENT_HUB_PIN is missing beside ELOHIM_AGENT_TOKEN: set both, or neither")
	case tokenText == "":
		return nil, errors.New("ELOHIM_AGENT_TOKEN is missing beside ELOHIM_AGENT_HUB_PIN: set both, or neither")
	}
	if pinError := checkHubPin(hubPin); pinError != nil {
		return nil, fmt.Errorf("ELOHIM_AGENT_HUB_PIN: %w", pinError)
	}
	token, tokenError := ParseToken(tokenText)
	if tokenError != nil {
		return nil, fmt.Errorf("ELOHIM_AGENT_TOKEN: %w", tokenError)
	}
	return &EnrollConfig{StateDirectory: stateDirectory, HubPin: hubPin, Token: token}, nil
}

// stateDirectorySetting checks the state folder setting, which has no
// default, and makes it absolute.
func stateDirectorySetting(stateDirectory string) (string, error) {
	if stateDirectory == "" {
		return "", errors.New("ELOHIM_AGENT_STATE_DIR (--state-dir) is required")
	}
	absoluteStateDirectory, absoluteError := filepath.Abs(stateDirectory)
	if absoluteError != nil {
		// The value isn't quoted: a mistyped command line could make it
		// the token.
		return "", fmt.Errorf("ELOHIM_AGENT_STATE_DIR (--state-dir): %w", absoluteError)
	}
	return absoluteStateDirectory, nil
}

func valueOr(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

// checkListenAddress accepts host:port with a numeric port. An empty host
// means every interface. Whether the host resolves is left to the listener.
// Its errors quote no part of address, and drop the parsers' own errors,
// which do: a command line meant for enroll could put the token there.
func checkListenAddress(address string) error {
	_, port, splitError := net.SplitHostPort(address)
	if splitError != nil {
		return errors.New("must be a host:port address, such as :7475")
	}
	if _, portError := strconv.ParseUint(port, 10, 16); portError != nil {
		return errors.New("the port must be a number from 0 to 65535")
	}
	return nil
}
