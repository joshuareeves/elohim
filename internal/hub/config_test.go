package hub

import (
	"errors"
	"flag"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
)

func environment(variables map[string]string) func(string) string {
	return func(name string) string { return variables[name] }
}

// AC-1: each setting comes from its ELOHIM_* variable.
func TestLoadConfigReadsEnvironmentVariables(test *testing.T) {
	dataDirectory := test.TempDir()
	config, loadError := LoadConfig(nil, environment(map[string]string{
		"ELOHIM_DATA_DIR":  dataDirectory,
		"ELOHIM_LISTEN":    "127.0.0.1:9000",
		"ELOHIM_LOG_LEVEL": "debug",
	}), io.Discard)
	if loadError != nil {
		test.Fatal(loadError)
	}
	want := Config{DataDirectory: dataDirectory, ListenAddress: "127.0.0.1:9000", LogLevel: slog.LevelDebug}
	if config != want {
		test.Errorf("config %+v, want %+v", config, want)
	}
}

// AC-1: a flag overrides its environment variable.
func TestLoadConfigFlagsOverrideEnvironmentVariables(test *testing.T) {
	flagDataDirectory := test.TempDir()
	config, loadError := LoadConfig(
		[]string{"--data-dir", flagDataDirectory, "--listen", "127.0.0.1:9001", "--log-level", "error"},
		environment(map[string]string{
			"ELOHIM_DATA_DIR":  test.TempDir(),
			"ELOHIM_LISTEN":    "127.0.0.1:9000",
			"ELOHIM_LOG_LEVEL": "debug",
		}), io.Discard)
	if loadError != nil {
		test.Fatal(loadError)
	}
	want := Config{DataDirectory: flagDataDirectory, ListenAddress: "127.0.0.1:9001", LogLevel: slog.LevelError}
	if config != want {
		test.Errorf("config %+v, want %+v", config, want)
	}
}

// AC-1, AC-3: without the optional settings, the hub listens on
// 127.0.0.1:8080 and logs at info.
func TestLoadConfigDefaults(test *testing.T) {
	config, loadError := LoadConfig([]string{"--data-dir", "relative/data"}, environment(nil), io.Discard)
	if loadError != nil {
		test.Fatal(loadError)
	}
	if config.ListenAddress != "127.0.0.1:8080" || config.LogLevel != slog.LevelInfo {
		test.Errorf("listen %q, level %v, want 127.0.0.1:8080 and info", config.ListenAddress, config.LogLevel)
	}
	if !filepath.IsAbs(config.DataDirectory) || !strings.HasSuffix(config.DataDirectory, filepath.Join("relative", "data")) {
		test.Errorf("data directory %q, want relative/data made absolute", config.DataDirectory)
	}
}

// AC-2: bad settings are refused with an error naming the setting.
func TestLoadConfigRejectsBadSettingsNamingThem(test *testing.T) {
	cases := []struct {
		name        string
		arguments   []string
		variables   map[string]string
		wantSetting string
	}{
		{"missing data directory", nil, nil, "ELOHIM_DATA_DIR"},
		{"empty data directory flag", []string{"--data-dir="}, map[string]string{"ELOHIM_DATA_DIR": "/srv/elohim"}, "ELOHIM_DATA_DIR"},
		{"unknown log level", nil, map[string]string{"ELOHIM_DATA_DIR": "/srv/elohim", "ELOHIM_LOG_LEVEL": "verbose"}, "ELOHIM_LOG_LEVEL"},
		{"slog-only log level", []string{"--data-dir", "/srv/elohim", "--log-level", "INFO+2"}, nil, "ELOHIM_LOG_LEVEL"},
		{"listen without port", nil, map[string]string{"ELOHIM_DATA_DIR": "/srv/elohim", "ELOHIM_LISTEN": "127.0.0.1"}, "ELOHIM_LISTEN"},
		{"listen with empty port", nil, map[string]string{"ELOHIM_DATA_DIR": "/srv/elohim", "ELOHIM_LISTEN": "127.0.0.1:"}, "ELOHIM_LISTEN"},
		{"listen with named port", []string{"--data-dir", "/srv/elohim", "--listen", "127.0.0.1:http"}, nil, "ELOHIM_LISTEN"},
		{"listen port out of range", []string{"--data-dir", "/srv/elohim", "--listen", "127.0.0.1:70000"}, nil, "ELOHIM_LISTEN"},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			_, loadError := LoadConfig(testCase.arguments, environment(testCase.variables), io.Discard)
			if loadError == nil || !strings.Contains(loadError.Error(), testCase.wantSetting) {
				test.Errorf("error %v, want one naming %s", loadError, testCase.wantSetting)
			}
		})
	}
}

// AC-3: non-loopback listen addresses are accepted (Run warns about them).
func TestLoadConfigAcceptsNetworkListenAddresses(test *testing.T) {
	for _, listenAddress := range []string{"0.0.0.0:8080", ":8080", "[::]:8080", "192.168.1.20:8080"} {
		test.Run(listenAddress, func(test *testing.T) {
			config, loadError := LoadConfig([]string{"--data-dir", "/srv/elohim", "--listen", listenAddress}, environment(nil), io.Discard)
			if loadError != nil {
				test.Fatal(loadError)
			}
			if config.ListenAddress != listenAddress {
				test.Errorf("listen address %q, want %q", config.ListenAddress, listenAddress)
			}
		})
	}
}

func TestLoadConfigReportsHelpRequests(test *testing.T) {
	_, loadError := LoadConfig([]string{"-help"}, environment(nil), io.Discard)
	if !errors.Is(loadError, flag.ErrHelp) {
		test.Errorf("error %v, want flag.ErrHelp", loadError)
	}
}
