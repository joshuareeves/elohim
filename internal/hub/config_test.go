package hub

import (
	"errors"
	"flag"
	"io"
	"log/slog"
	"maps"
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
	want := Config{
		DataDirectory: dataDirectory, MasterKeyFile: filepath.Join(dataDirectory, "master.key"), ListenAddress: "127.0.0.1:9000", LogLevel: slog.LevelDebug,
	}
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
	want := Config{
		DataDirectory: flagDataDirectory, MasterKeyFile: filepath.Join(flagDataDirectory, "master.key"), ListenAddress: "127.0.0.1:9001", LogLevel: slog.LevelError,
	}
	if config != want {
		test.Errorf("config %+v, want %+v", config, want)
	}
}

// AC-1, AC-3: without the optional settings, the hub listens on
// 127.0.0.1:8443 and logs at info.
func TestLoadConfigDefaults(test *testing.T) {
	config, loadError := LoadConfig([]string{"--data-dir", "relative/data"}, environment(nil), io.Discard)
	if loadError != nil {
		test.Fatal(loadError)
	}
	if config.ListenAddress != "127.0.0.1:8443" || config.LogLevel != slog.LevelInfo {
		test.Errorf("listen %q, level %v, want 127.0.0.1:8443 and info", config.ListenAddress, config.LogLevel)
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
		{"demo neither true nor false", nil, map[string]string{"ELOHIM_DATA_DIR": "/srv/elohim", "ELOHIM_DEMO": "yes please"}, "ELOHIM_DEMO"},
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
	for _, listenAddress := range []string{"0.0.0.0:8443", ":8443", "[::]:8443", "192.168.1.20:8443"} {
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

// ui-shell AC-14: the demo's fake live source is off unless ELOHIM_DEMO or
// --demo asks for it.
func TestLoadConfigDemo(test *testing.T) {
	cases := []struct {
		name      string
		arguments []string
		variables map[string]string
		wantDemo  bool
	}{
		{"off by default", nil, nil, false},
		{"on from the environment", nil, map[string]string{"ELOHIM_DEMO": "1"}, true},
		{"on from the flag", []string{"--demo"}, nil, true},
		{"the flag overriding the environment", []string{"--demo=false"}, map[string]string{"ELOHIM_DEMO": "true"}, false},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			variables := map[string]string{"ELOHIM_DATA_DIR": "/srv/elohim"}
			maps.Copy(variables, testCase.variables)
			config, loadError := LoadConfig(testCase.arguments, environment(variables), io.Discard)
			if loadError != nil {
				test.Fatal(loadError)
			}
			if config.Demo != testCase.wantDemo {
				test.Errorf("demo %v, want %v", config.Demo, testCase.wantDemo)
			}
		})
	}
}

func TestLoadConfigReportsHelpRequests(test *testing.T) {
	var usage strings.Builder
	_, loadError := LoadConfig([]string{"-help"}, environment(nil), &usage)
	if !errors.Is(loadError, flag.ErrHelp) {
		test.Errorf("error %v, want flag.ErrHelp", loadError)
	}
	// ui-shell AC-14: the help is where the hub's settings are documented,
	// the demo's among them.
	for _, want := range []string{"-demo", "ELOHIM_DEMO", "/fixtures/demo", "development only, off by default"} {
		if !strings.Contains(usage.String(), want) {
			test.Errorf("help doesn't mention %q:\n%s", want, usage.String())
		}
	}
}

// vault-pki AC-1: the master key file comes from ELOHIM_MASTER_KEY_FILE or
// --master-key-file (the flag winning), made absolute, and defaults to
// <data dir>/master.key.
func TestLoadConfigMasterKeyFile(test *testing.T) {
	dataDirectory := test.TempDir()
	cases := []struct {
		name      string
		arguments []string
		variables map[string]string
		want      string
	}{
		{"default", nil, map[string]string{"ELOHIM_DATA_DIR": dataDirectory}, filepath.Join(dataDirectory, "master.key")},
		{"environment", nil, map[string]string{"ELOHIM_DATA_DIR": dataDirectory, "ELOHIM_MASTER_KEY_FILE": "/run/secrets/elohim-master-key"},
			"/run/secrets/elohim-master-key"},
		{"flag over environment", []string{"--master-key-file", "/etc/elohim/master.key"},
			map[string]string{"ELOHIM_DATA_DIR": dataDirectory, "ELOHIM_MASTER_KEY_FILE": "/run/secrets/elohim-master-key"}, "/etc/elohim/master.key"},
		{"relative", []string{"--master-key-file", "keys/master.key"}, map[string]string{"ELOHIM_DATA_DIR": dataDirectory}, ""},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			config, loadError := LoadConfig(testCase.arguments, environment(testCase.variables), io.Discard)
			if loadError != nil {
				test.Fatal(loadError)
			}
			if testCase.want == "" {
				if !filepath.IsAbs(config.MasterKeyFile) || !strings.HasSuffix(config.MasterKeyFile, filepath.Join("keys", "master.key")) {
					test.Errorf("master key file %q, want keys/master.key made absolute", config.MasterKeyFile)
				}
				return
			}
			if config.MasterKeyFile != testCase.want {
				test.Errorf("master key file %q, want %q", config.MasterKeyFile, testCase.want)
			}
		})
	}
}

// m2/hub-tls AC-9: "tls reset" finds the hub's data by the hub's own two
// settings, a flag before its variable, and doesn't look at the others.
func TestLoadTLSResetConfig(test *testing.T) {
	cases := []struct {
		name      string
		arguments []string
		variables map[string]string
		want      TLSResetConfig
	}{
		{"variables", nil, map[string]string{"ELOHIM_DATA_DIR": "/srv/elohim", "ELOHIM_MASTER_KEY_FILE": "/run/secrets/key"},
			TLSResetConfig{DataDirectory: "/srv/elohim", MasterKeyFile: "/run/secrets/key"}},
		{"flags over variables", []string{"--data-dir", "/srv/flag", "--master-key-file", "/run/flag"},
			map[string]string{"ELOHIM_DATA_DIR": "/srv/elohim", "ELOHIM_MASTER_KEY_FILE": "/run/secrets/key"},
			TLSResetConfig{DataDirectory: "/srv/flag", MasterKeyFile: "/run/flag"}},
		{"the key file's default", []string{"--data-dir", "/srv/elohim/"}, nil,
			TLSResetConfig{DataDirectory: "/srv/elohim", MasterKeyFile: "/srv/elohim/master.key"}},
		{"the hub's other variables, also bad ones", nil,
			map[string]string{"ELOHIM_DATA_DIR": "/srv/elohim", "ELOHIM_LISTEN": "nowhere", "ELOHIM_LOG_LEVEL": "loud", "ELOHIM_DEMO": "perhaps"},
			TLSResetConfig{DataDirectory: "/srv/elohim", MasterKeyFile: "/srv/elohim/master.key"}},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			config, loadError := LoadTLSResetConfig(testCase.arguments, environment(testCase.variables), io.Discard)
			if loadError != nil || config != testCase.want {
				test.Errorf("config %+v (%v), want %+v", config, loadError, testCase.want)
			}
		})
	}

	var usage strings.Builder
	_, helpError := LoadTLSResetConfig([]string{"-help"}, environment(nil), &usage)
	if !errors.Is(helpError, flag.ErrHelp) || !strings.Contains(usage.String(), "-data-dir") || !strings.Contains(usage.String(), "-master-key-file") {
		test.Errorf("-help gives %v and\n%s\nwant ErrHelp and the two settings", helpError, &usage)
	}
}
