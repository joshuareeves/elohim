// Package hub wires the hub process together: bootstrap configuration, the
// main database, and the HTTPS server, from startup to graceful shutdown.
package hub

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"path/filepath"
	"strconv"
	"strings"
)

// defaultListenAddress is loopback-only: the M1 hub has no sign-in, so it must not
// be reachable from the network by accident.
const defaultListenAddress = "127.0.0.1:8443"

// logLevels are the accepted log level names. slog's own parser also takes
// forms like "INFO+2", which aren't part of the documented setting.
var logLevels = map[string]slog.Level{
	"debug": slog.LevelDebug,
	"info":  slog.LevelInfo,
	"warn":  slog.LevelWarn,
	"error": slog.LevelError,
}

// Config is the hub's bootstrap configuration: only what it needs before it
// can open its database. Everything else is a setting stored in the database.
type Config struct {
	// DataDirectory holds elohim.db and its snapshots. Always absolute.
	DataDirectory string
	// MasterKeyFile is the vault's master key file: generated there on first
	// start, or mounted by the operator. Always absolute.
	MasterKeyFile string
	// ListenAddress is the host:port the HTTPS server binds.
	ListenAddress string
	// LogLevel is the minimum level logged.
	LogLevel slog.Level
	// Demo runs the demo screen's fake live source (internal/hub/demo).
	// Development-only, off by default; removed before M2.
	Demo bool
}

// LoadConfig reads the bootstrap configuration from environment variables
// (through lookupEnvironment, e.g. os.Getenv) and command-line flags
// (arguments, without the program name).
// A flag overrides its environment variable; an empty variable counts as
// unset. Usage text for -help and flag errors goes to usageOutput.
//
// It returns flag.ErrHelp when help was requested, and otherwise an error
// naming the setting at fault. A new bootstrap value is added here, as an
// ELOHIM_* variable with a matching flag.
func LoadConfig(arguments []string, lookupEnvironment func(string) string, usageOutput io.Writer) (Config, error) {
	flags := flag.NewFlagSet("elohim-hub", flag.ContinueOnError)
	flags.SetOutput(usageOutput)
	// Environment values are the flags' defaults, which is what makes a
	// flag override its variable.
	dataDirectory := flags.String("data-dir", lookupEnvironment("ELOHIM_DATA_DIR"),
		"directory for the hub's databases, created if missing (env ELOHIM_DATA_DIR, required)")
	listenAddress := flags.String("listen", valueOr(lookupEnvironment("ELOHIM_LISTEN"), defaultListenAddress),
		"host:port to serve HTTPS on (env ELOHIM_LISTEN)")
	logLevel := flags.String("log-level", valueOr(lookupEnvironment("ELOHIM_LOG_LEVEL"), "info"),
		"debug, info, warn or error (env ELOHIM_LOG_LEVEL)")
	masterKeyFile := flags.String("master-key-file", lookupEnvironment("ELOHIM_MASTER_KEY_FILE"),
		"the vault's master key file, generated on first start if missing (env ELOHIM_MASTER_KEY_FILE, default <data dir>/master.key)")
	demoDefault, demoParseError := strconv.ParseBool(valueOr(lookupEnvironment("ELOHIM_DEMO"), "false"))
	demo := flags.Bool("demo", demoDefault,
		"serve the demo screen (/fixtures/demo) and GET /api/v1/demo, fed by a fake live source; development only, off by default (env ELOHIM_DEMO, true or false, 1 or 0)")
	if parseError := flags.Parse(arguments); parseError != nil {
		return Config{}, parseError
	}
	if demoParseError != nil {
		return Config{}, fmt.Errorf("ELOHIM_DEMO %q: must be true or false (or 1 or 0)", lookupEnvironment("ELOHIM_DEMO"))
	}
	if flags.NArg() > 0 {
		return Config{}, fmt.Errorf("unexpected argument %q: settings are flags or ELOHIM_* variables", flags.Arg(0))
	}

	if *dataDirectory == "" {
		return Config{}, errors.New("ELOHIM_DATA_DIR (--data-dir) is required")
	}
	absoluteDataDirectory, absoluteError := filepath.Abs(*dataDirectory)
	if absoluteError != nil {
		return Config{}, fmt.Errorf("ELOHIM_DATA_DIR (--data-dir) %q: %w", *dataDirectory, absoluteError)
	}
	if *masterKeyFile == "" {
		*masterKeyFile = filepath.Join(absoluteDataDirectory, "master.key")
	}
	absoluteMasterKeyFile, masterKeyFileError := filepath.Abs(*masterKeyFile)
	if masterKeyFileError != nil {
		return Config{}, fmt.Errorf("ELOHIM_MASTER_KEY_FILE (--master-key-file) %q: %w", *masterKeyFile, masterKeyFileError)
	}
	if listenError := checkListenAddress(*listenAddress); listenError != nil {
		return Config{}, fmt.Errorf("ELOHIM_LISTEN (--listen) %q: %w", *listenAddress, listenError)
	}
	level, knownLevel := logLevels[strings.ToLower(*logLevel)]
	if !knownLevel {
		return Config{}, fmt.Errorf("ELOHIM_LOG_LEVEL (--log-level) %q: must be debug, info, warn or error", *logLevel)
	}

	return Config{
		DataDirectory: absoluteDataDirectory, MasterKeyFile: absoluteMasterKeyFile, ListenAddress: *listenAddress, LogLevel: level,
		Demo: *demo,
	}, nil
}

func valueOr(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

// checkListenAddress accepts host:port with a numeric port. An empty host
// means every interface. Whether the host resolves is left to the listener.
func checkListenAddress(address string) error {
	_, port, splitError := net.SplitHostPort(address)
	if splitError != nil {
		return fmt.Errorf("not a host:port address: %w", splitError)
	}
	if _, portError := strconv.ParseUint(port, 10, 16); portError != nil {
		return fmt.Errorf("port %q is not a number from 0 to 65535", port)
	}
	return nil
}
