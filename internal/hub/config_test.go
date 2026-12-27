package hub

import (
	"errors"
	"flag"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func environment(variables map[string]string) func(string) string {
	return func(name string) string { return variables[name] }
}

// AC-1: each setting comes from its ELOHIM_* variable. The one for backups is of spec
// m2/backup.
func TestLoadConfigReadsEnvironmentVariables(test *testing.T) {
	dataDirectory := test.TempDir()
	config, loadError := LoadConfig(nil, environment(map[string]string{
		"ELOHIM_DATA_DIR":   dataDirectory,
		"ELOHIM_LISTEN":     "127.0.0.1:9000",
		"ELOHIM_LOG_LEVEL":  "debug",
		"ELOHIM_BACKUP_DIR": "/srv/backups",
	}), io.Discard)
	if loadError != nil {
		test.Fatal(loadError)
	}
	want := Config{
		DataDirectory: dataDirectory, MasterKeyFile: filepath.Join(dataDirectory, "master.key"), ListenAddress: "127.0.0.1:9000", LogLevel: slog.LevelDebug,
		BackupDirectory: "/srv/backups", MountTable: "/proc/self/mountinfo", BlockDevices: "/sys/dev/block",
	}
	if config != want {
		test.Errorf("config %+v, want %+v", config, want)
	}
}

// AC-1: a flag overrides its environment variable.
func TestLoadConfigFlagsOverrideEnvironmentVariables(test *testing.T) {
	flagDataDirectory := test.TempDir()
	config, loadError := LoadConfig(
		[]string{"--data-dir", flagDataDirectory, "--listen", "127.0.0.1:9001", "--log-level", "error", "--backup-dir", "/srv/other"},
		environment(map[string]string{
			"ELOHIM_DATA_DIR":   test.TempDir(),
			"ELOHIM_LISTEN":     "127.0.0.1:9000",
			"ELOHIM_LOG_LEVEL":  "debug",
			"ELOHIM_BACKUP_DIR": "/srv/backups",
		}), io.Discard)
	if loadError != nil {
		test.Fatal(loadError)
	}
	want := Config{
		DataDirectory: flagDataDirectory, MasterKeyFile: filepath.Join(flagDataDirectory, "master.key"), ListenAddress: "127.0.0.1:9001", LogLevel: slog.LevelError,
		BackupDirectory: "/srv/other", MountTable: "/proc/self/mountinfo", BlockDevices: "/sys/dev/block",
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

// Spec m2/backup AC-1: there is no folder for backups unless one is set, and a relative path
// is made absolute.
func TestLoadConfigBackupDirectory(test *testing.T) {
	workingDirectory, workingDirectoryError := os.Getwd()
	if workingDirectoryError != nil {
		test.Fatal(workingDirectoryError)
	}
	for _, testCase := range []struct{ value, want string }{{"", ""}, {"/srv/backups/", "/srv/backups"}, {"backups", filepath.Join(workingDirectory, "backups")}} {
		config, loadError := LoadConfig([]string{"--data-dir", "/srv/elohim"}, environment(map[string]string{"ELOHIM_BACKUP_DIR": testCase.value}), io.Discard)
		if loadError != nil {
			test.Fatal(loadError)
		}
		if config.BackupDirectory != testCase.want {
			test.Errorf("ELOHIM_BACKUP_DIR=%q gives %q, want %q", testCase.value, config.BackupDirectory, testCase.want)
		}
	}
}

func TestLoadConfigReportsHelpRequests(test *testing.T) {
	var usage strings.Builder
	_, loadError := LoadConfig([]string{"-help"}, environment(nil), &usage)
	if !errors.Is(loadError, flag.ErrHelp) {
		test.Errorf("error %v, want flag.ErrHelp", loadError)
	}
	// The help is where the hub's settings are documented.
	for _, want := range []string{"-data-dir", "ELOHIM_DATA_DIR", "-listen", "ELOHIM_LISTEN", "-log-level", "ELOHIM_LOG_LEVEL", "-master-key-file", "ELOHIM_MASTER_KEY_FILE", "-backup-dir", "ELOHIM_BACKUP_DIR"} {
		if !strings.Contains(usage.String(), want) {
			test.Errorf("help doesn't mention %q:\n%s", want, usage.String())
		}
	}
	// m2/hub-image AC-1: the setting for the demo is gone.
	if strings.Contains(strings.ToLower(usage.String()), "demo") {
		test.Errorf("help mentions the demo:\n%s", usage.String())
	}
}

// m2/hub-image, "The hub knows that it's in its container": by ELOHIM_PACKAGING, which
// the image sets. Any other value is an error, and it has neither a flag nor a place in
// the help.
func TestLoadConfigPackaging(test *testing.T) {
	for _, testCase := range []struct {
		value           string
		wantInContainer bool
		wantError       bool
	}{{"", false, false}, {"container", true, false}, {"Container", false, true}, {"native", false, true}, {"1", false, true}} {
		config, loadError := LoadConfig([]string{"--data-dir", "/srv/elohim"}, environment(map[string]string{"ELOHIM_PACKAGING": testCase.value}), io.Discard)
		if config.InContainer != testCase.wantInContainer || (loadError != nil) != testCase.wantError {
			test.Errorf("with ELOHIM_PACKAGING=%q: in the container %t (%v), want %t and an error: %t",
				testCase.value, config.InContainer, loadError, testCase.wantInContainer, testCase.wantError)
		}
		if loadError != nil && !strings.Contains(loadError.Error(), "ELOHIM_PACKAGING") {
			test.Errorf("error %q doesn't name the setting", loadError)
		}
	}

	var usage strings.Builder
	if _, flagError := LoadConfig([]string{"--data-dir", "/srv/elohim", "--packaging", "container"}, environment(nil), &usage); flagError == nil {
		test.Error("there is a flag --packaging")
	}
	if strings.Contains(strings.ToLower(usage.String()), "elohim_packaging") {
		test.Errorf("the help has the packaging, which isn't for users to choose:\n%s", &usage)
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
			map[string]string{"ELOHIM_DATA_DIR": "/srv/elohim", "ELOHIM_LISTEN": "nowhere", "ELOHIM_LOG_LEVEL": "loud"},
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

// AC-9 of m2/accounts-and-sessions: "login allow" takes one IP address, in the form
// in which the hub records its callers' addresses, with the flag before or after it,
// and refuses anything else.
func TestLoadLoginAllowConfig(test *testing.T) {
	variables := map[string]string{
		"ELOHIM_DATA_DIR": "/srv/elohim", "ELOHIM_MASTER_KEY_FILE": "/run/secrets/key", "ELOHIM_LISTEN": "nowhere", "ELOHIM_LOG_LEVEL": "loud",
	}
	for _, testCase := range []struct {
		name      string
		arguments []string
		want      LoginAllowConfig
	}{
		{"IPv4", []string{"192.0.2.7"}, LoginAllowConfig{"/srv/elohim", "192.0.2.7"}},
		{"IPv6 written out", []string{"2001:DB8:0:0:0:0:0:7"}, LoginAllowConfig{"/srv/elohim", "2001:db8::7"}},
		{"IPv4 in IPv6 form", []string{"::ffff:192.0.2.7"}, LoginAllowConfig{"/srv/elohim", "192.0.2.7"}},
		{"a zone", []string{"fe80::7%eth0"}, LoginAllowConfig{"/srv/elohim", "fe80::7"}},
		{"the flag before the address", []string{"--data-dir", "/srv/flag/", "192.0.2.7"}, LoginAllowConfig{"/srv/flag", "192.0.2.7"}},
		{"the flag after the address", []string{"192.0.2.7", "--data-dir=/srv/flag"}, LoginAllowConfig{"/srv/flag", "192.0.2.7"}},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			config, loadError := LoadLoginAllowConfig(testCase.arguments, environment(variables), io.Discard)
			if loadError != nil || config != testCase.want {
				test.Errorf("config %+v (%v), want %+v", config, loadError, testCase.want)
			}
		})
	}

	for _, address := range []string{
		"", " ", "hub.example", "localhost", "192.0.2", "192.0.2.256", "192.0.2.7:443", "[2001:db8::7]", "192.0.2.0/24", "2001:db8::/64", "192.0.2.7 ", "192.0.2.7\n",
	} {
		if _, loadError := LoadLoginAllowConfig([]string{address}, environment(variables), io.Discard); loadError == nil ||
			!strings.Contains(loadError.Error(), "isn't an IP address") {
			test.Errorf("the address %q gives %v, want that it isn't an IP address", address, loadError)
		}
	}
	for _, testCase := range []struct {
		arguments []string
		variables map[string]string
		wantText  string
	}{
		{nil, variables, "no address given"},
		{[]string{"192.0.2.7", "192.0.2.8"}, variables, "unexpected argument: give one address"},
		{[]string{"192.0.2.7", "--data-dir", "/srv/flag", "192.0.2.8"}, variables, "unexpected argument: give one address"},
		{[]string{"192.0.2.7", "--master-key-file", "/run/key"}, variables, "flag provided but not defined"},
		{[]string{"192.0.2.7"}, nil, "ELOHIM_DATA_DIR (--data-dir) is required"},
	} {
		_, loadError := LoadLoginAllowConfig(testCase.arguments, environment(testCase.variables), io.Discard)
		if loadError == nil || !strings.Contains(loadError.Error(), testCase.wantText) {
			test.Errorf("%q gives %v, want %q", testCase.arguments, loadError, testCase.wantText)
		}
	}

	for _, arguments := range [][]string{{"-help"}, {"192.0.2.7", "-help"}} {
		var usage strings.Builder
		_, helpError := LoadLoginAllowConfig(arguments, environment(nil), &usage)
		if !errors.Is(helpError, flag.ErrHelp) || !strings.Contains(usage.String(), "login allow <address>") || !strings.Contains(usage.String(), "-data-dir") {
			test.Errorf("%q gives %v and\n%s\nwant ErrHelp, the address and the setting", arguments, helpError, &usage)
		}
	}
}

// AC-12 of m2/second-factor: the username is taken as it was given, from before or after
// the flag, which counts for more than the variable. Without one there is no error yet.
func TestLoadLoginResetConfig(test *testing.T) {
	variables := map[string]string{"ELOHIM_DATA_DIR": "/srv/elohim"}
	for _, testCase := range []struct {
		name      string
		arguments []string
		want      LoginResetConfig
	}{
		{"a username", []string{"Maple"}, LoginResetConfig{"/srv/elohim", "Maple"}},
		{"none", nil, LoginResetConfig{"/srv/elohim", ""}},
		{"the flag before the username", []string{"--data-dir", "/srv/flag/", "maple"}, LoginResetConfig{"/srv/flag", "maple"}},
		{"the flag after the username", []string{"maple", "--data-dir=/srv/flag"}, LoginResetConfig{"/srv/flag", "maple"}},
		{"a username like a flag", []string{"--", "-maple", "--data-dir=/srv/flag"}, LoginResetConfig{"/srv/flag", "-maple"}},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			config, loadError := LoadLoginResetConfig("login reset-password", testCase.arguments, environment(variables), io.Discard)
			if loadError != nil || config != testCase.want {
				test.Errorf("LoadLoginResetConfig gives %+v, %v, want %+v", config, loadError, testCase.want)
			}
		})
	}
	if _, loadError := LoadLoginResetConfig("login reset-password", []string{"maple"}, environment(nil), io.Discard); loadError == nil || !strings.Contains(loadError.Error(), "ELOHIM_DATA_DIR") {
		test.Errorf("without a data folder the error is %v, want one that names ELOHIM_DATA_DIR", loadError)
	}
}
