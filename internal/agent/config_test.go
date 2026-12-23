package agent

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const validPin = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// environment returns a lookup over variables, like os.Getenv.
func environment(variables map[string]string) func(string) string {
	return func(name string) string { return variables[name] }
}

// AC-8: enroll takes the state folder, pin and token from flags or from
// ELOHIM_AGENT_* variables, and a flag overrides its variable.
func TestLoadEnrollConfigReadsFlagsAndVariables(test *testing.T) {
	token, tokenText := newToken(test)
	otherPin := "sha256:" + strings.Repeat("f", 64)
	_, otherTokenText := newToken(test)
	cases := []struct {
		name      string
		arguments []string
		variables map[string]string
	}{
		{name: "flags", arguments: []string{"--state-dir", "state", "--hub-pin", validPin, "--token", tokenText}},
		{name: "variables", variables: map[string]string{
			"ELOHIM_AGENT_STATE_DIR": "state", "ELOHIM_AGENT_HUB_PIN": validPin, "ELOHIM_AGENT_TOKEN": tokenText,
		}},
		{
			name:      "flags override variables",
			arguments: []string{"--state-dir", "state", "--hub-pin", validPin, "--token", tokenText},
			variables: map[string]string{
				"ELOHIM_AGENT_STATE_DIR": "elsewhere", "ELOHIM_AGENT_HUB_PIN": otherPin, "ELOHIM_AGENT_TOKEN": otherTokenText,
			},
		},
	}
	wantDirectory, absoluteError := filepath.Abs("state")
	if absoluteError != nil {
		test.Fatal(absoluteError)
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			config, configError := LoadEnrollConfig(testCase.arguments, environment(testCase.variables), &bytes.Buffer{})
			if configError != nil {
				test.Fatal(configError)
			}
			if config.StateDirectory != wantDirectory || config.HubPin != validPin || !bytes.Equal(config.Token, token) {
				test.Errorf("config = %v, want state folder %s, pin %s and the token", config, wantDirectory, validPin)
			}
		})
	}
}

// AC-8: enroll refuses a pin that isn't exactly "sha256:" and 64 lower-case
// hexadecimal characters, and names the setting.
func TestLoadEnrollConfigRefusesAnInvalidPin(test *testing.T) {
	_, tokenText := newToken(test)
	digits := strings.Repeat("a", 64)
	invalidPins := map[string]string{
		"no prefix":         digits,
		"another hash":      "sha512:" + digits,
		"upper-case prefix": "SHA256:" + digits,
		"upper-case digits": "sha256:" + strings.Repeat("A", 64),
		"too short":         "sha256:" + digits[:63],
		"too long":          "sha256:" + digits + "a",
		"not hexadecimal":   "sha256:" + digits[:63] + "g",
		"trailing newline":  "sha256:" + digits + "\n",
		"leading space":     " sha256:" + digits,
	}
	for name, pin := range invalidPins {
		test.Run(name, func(test *testing.T) {
			_, configError := LoadEnrollConfig([]string{"--state-dir", "state", "--hub-pin", pin, "--token", tokenText},
				environment(nil), &bytes.Buffer{})
			if configError == nil || !strings.Contains(configError.Error(), "--hub-pin") {
				test.Fatalf("error = %v, want one naming --hub-pin", configError)
			}
		})
	}
}

// AC-8: enroll refuses a token that isn't exactly 64 lower-case hexadecimal
// characters, names the setting, and never repeats any of the token, in the
// error or in what it prints.
func TestLoadEnrollConfigRefusesAnInvalidTokenWithoutEchoingIt(test *testing.T) {
	token, tokenText := newToken(test)
	invalidTokens := map[string]string{
		"upper case":       strings.ToUpper(tokenText),
		"too short":        tokenText[:63],
		"too long":         tokenText + "0",
		"not hexadecimal":  tokenText[:63] + "g",
		"trailing newline": tokenText + "\n",
		"leading space":    " " + tokenText,
	}
	for name, invalidToken := range invalidTokens {
		for _, source := range []string{"flag", "variable"} {
			test.Run(name+" from a "+source, func(test *testing.T) {
				arguments := []string{"--state-dir", "state", "--hub-pin", validPin}
				variables := map[string]string{}
				if source == "flag" {
					arguments = append(arguments, "--token", invalidToken)
				} else {
					variables["ELOHIM_AGENT_TOKEN"] = invalidToken
				}
				usageOutput := &bytes.Buffer{}
				_, configError := LoadEnrollConfig(arguments, environment(variables), usageOutput)
				if configError == nil || !strings.Contains(configError.Error(), "--token") {
					test.Fatalf("error = %v, want one naming --token", configError)
				}
				wantNoSecret(test, "the error", configError.Error(), token)
				wantNoSecret(test, "the usage output", usageOutput.String(), token)
			})
		}
	}
}

// AC-8: a mistyped command line never puts the token in an error or in the
// usage text: not as a stray argument, not glued to a flag name, and not
// through -help while the variable holds it.
func TestLoadEnrollConfigNeverEchoesTheTokenFromTheCommandLine(test *testing.T) {
	token, tokenText := newToken(test)
	tokenInVariable := map[string]string{"ELOHIM_AGENT_TOKEN": tokenText}
	cases := map[string]struct {
		arguments []string
		variables map[string]string
	}{
		"stray argument":     {arguments: []string{"--state-dir", "state", "--hub-pin", validPin, tokenText}, variables: tokenInVariable},
		"glued to its flag":  {arguments: []string{"--state-dir", "state", "--hub-pin", validPin, "--token" + tokenText}, variables: tokenInVariable},
		"as an unknown flag": {arguments: []string{"--" + tokenText}, variables: tokenInVariable},
		"help":               {arguments: []string{"-help"}, variables: tokenInVariable},
		"swapped with the pin in the flags": {
			arguments: []string{"--state-dir", "state", "--hub-pin", tokenText, "--token", validPin},
		},
		"swapped with the pin in the variables": {
			arguments: []string{"--state-dir", "state"},
			variables: map[string]string{"ELOHIM_AGENT_HUB_PIN": tokenText, "ELOHIM_AGENT_TOKEN": validPin},
		},
	}
	for name, testCase := range cases {
		test.Run(name, func(test *testing.T) {
			usageOutput := &bytes.Buffer{}
			_, configError := LoadEnrollConfig(testCase.arguments, environment(testCase.variables), usageOutput)
			if configError == nil {
				test.Fatal("no error")
			}
			wantNoSecret(test, "the error", configError.Error(), token)
			wantNoSecret(test, "the usage output", usageOutput.String(), token)
			if name == "help" && (!errors.Is(configError, flag.ErrHelp) || !strings.Contains(usageOutput.String(), "ELOHIM_AGENT_TOKEN")) {
				test.Errorf("-help: error %v, usage %q; want flag.ErrHelp and the settings listed", configError, usageOutput)
			}
		})
	}
}

// AC-8, AC-9: the state folder has no default, so both commands refuse to
// start without it, and so does enroll without a pin or a token.
func TestRequiredSettings(test *testing.T) {
	_, tokenText := newToken(test)
	_, enrollError := LoadEnrollConfig([]string{"--hub-pin", validPin, "--token", tokenText}, environment(nil), &bytes.Buffer{})
	if enrollError == nil || !strings.Contains(enrollError.Error(), "ELOHIM_AGENT_STATE_DIR (--state-dir) is required") {
		test.Errorf("enroll without a state folder: %v", enrollError)
	}
	_, enrollError = LoadEnrollConfig([]string{"--state-dir", "state", "--token", tokenText}, environment(nil), &bytes.Buffer{})
	if enrollError == nil || !strings.Contains(enrollError.Error(), "ELOHIM_AGENT_HUB_PIN (--hub-pin) is required") {
		test.Errorf("enroll without a pin: %v", enrollError)
	}
	_, enrollError = LoadEnrollConfig([]string{"--state-dir", "state", "--hub-pin", validPin}, environment(nil), &bytes.Buffer{})
	if enrollError == nil || !strings.Contains(enrollError.Error(), "ELOHIM_AGENT_TOKEN (--token) is required") {
		test.Errorf("enroll without a token: %v", enrollError)
	}
	_, runError := LoadRunConfig(nil, environment(nil), &bytes.Buffer{})
	if runError == nil || !strings.Contains(runError.Error(), "ELOHIM_AGENT_STATE_DIR (--state-dir) is required") {
		test.Errorf("run without a state folder: %v", runError)
	}
}

// AC-9: run listens on every interface, port 7475, unless
// ELOHIM_AGENT_LISTEN or --listen says otherwise, and the flag wins.
func TestLoadRunConfigListenAddress(test *testing.T) {
	cases := []struct {
		name      string
		arguments []string
		variables map[string]string
		want      string
	}{
		{name: "default", arguments: []string{"--state-dir", "state"}, want: ":7475"},
		{name: "variable", variables: map[string]string{"ELOHIM_AGENT_STATE_DIR": "state", "ELOHIM_AGENT_LISTEN": "192.0.2.1:7000"}, want: "192.0.2.1:7000"},
		{name: "flag", arguments: []string{"--state-dir", "state", "--listen", "[::1]:7001"}, want: "[::1]:7001"},
		{
			name: "flag overrides variable", arguments: []string{"--state-dir", "state", "--listen", ":7002"},
			variables: map[string]string{"ELOHIM_AGENT_LISTEN": ":7003"}, want: ":7002",
		},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			config, configError := LoadRunConfig(testCase.arguments, environment(testCase.variables), &bytes.Buffer{})
			if configError != nil {
				test.Fatal(configError)
			}
			if config.ListenAddress != testCase.want || !filepath.IsAbs(config.StateDirectory) {
				test.Errorf("config = %+v, want listen address %s and an absolute state folder", config, testCase.want)
			}
		})
	}
}

// absolutePath returns path as this system writes it when it's absolute: on
// Windows, /host is a folder on the current drive.
func absolutePath(test *testing.T, path string) string {
	test.Helper()
	absolute, absoluteError := filepath.Abs(path)
	if absoluteError != nil {
		test.Fatal(absoluteError)
	}
	return absolute
}

// m1/metrics-collection AC-6: the host root is / unless
// ELOHIM_AGENT_HOST_ROOT or --host-root says otherwise, the flag wins, and a
// relative folder is made absolute.
func TestLoadRunConfigHostRoot(test *testing.T) {
	cases := map[string]struct {
		arguments []string
		variable  string
		want      string
	}{
		"default":                 {want: absolutePath(test, "/")},
		"variable":                {variable: "/host", want: absolutePath(test, "/host")},
		"flag":                    {arguments: []string{"--host-root", "/mnt/host"}, want: absolutePath(test, "/mnt/host")},
		"flag overrides variable": {arguments: []string{"--host-root", "/mnt/host"}, variable: "/host", want: absolutePath(test, "/mnt/host")},
		"relative":                {variable: "host", want: absolutePath(test, "host")},
	}
	for name, testCase := range cases {
		test.Run(name, func(test *testing.T) {
			variables := map[string]string{"ELOHIM_AGENT_STATE_DIR": "state", "ELOHIM_AGENT_HOST_ROOT": testCase.variable}
			config, configError := LoadRunConfig(testCase.arguments, environment(variables), &bytes.Buffer{})
			if configError != nil {
				test.Fatal(configError)
			}
			if config.HostRoot != testCase.want {
				test.Errorf("the host root is %s, want %s", config.HostRoot, testCase.want)
			}
		})
	}
}

// AC-4 of m1/agent-update: run is a native agent unless
// ELOHIM_AGENT_PACKAGING is what the agent's image sets. Any other value is an
// error that doesn't repeat it.
func TestLoadRunConfigPackaging(test *testing.T) {
	for value, want := range map[string]Packaging{"": PackagingNative, "container": PackagingContainer} {
		config, configError := LoadRunConfig([]string{"--state-dir", "state"},
			environment(map[string]string{"ELOHIM_AGENT_PACKAGING": value}), &bytes.Buffer{})
		if configError != nil || config.Packaging != want || config.DockerSocketPath != "/var/run/docker.sock" {
			test.Errorf("ELOHIM_AGENT_PACKAGING=%q gives packaging %d, Docker's socket %s, error %v; want %d and the compose file's socket",
				value, config.Packaging, config.DockerSocketPath, configError, want)
		}
	}
	for _, refused := range []string{"native", "Container", "container ", "snap"} {
		_, configError := LoadRunConfig([]string{"--state-dir", "state"},
			environment(map[string]string{"ELOHIM_AGENT_PACKAGING": refused}), &bytes.Buffer{})
		want := `ELOHIM_AGENT_PACKAGING must be "container", as the agent's image sets it, or not be set`
		if configError == nil || configError.Error() != want {
			test.Errorf("ELOHIM_AGENT_PACKAGING=%q gives error %v, want %s", refused, configError, want)
		}
	}
}

// AC-8: run never repeats a stray argument or an invalid listen address,
// either of which a command line meant for enroll could make the token.
func TestLoadRunConfigNeverEchoesAMisplacedToken(test *testing.T) {
	token, tokenText := newToken(test)
	cases := map[string]struct {
		arguments   []string
		variables   map[string]string
		wantProblem string
	}{
		"stray argument":                 {arguments: []string{"--state-dir", "state", tokenText}, wantProblem: "unexpected argument"},
		"as an unknown flag":             {arguments: []string{"--" + tokenText}, wantProblem: "unknown or incomplete flag"},
		"glued to a flag":                {arguments: []string{"--state-dir", "state", "--token" + tokenText}, wantProblem: "unknown or incomplete flag"},
		"listen address flag":            {arguments: []string{"--state-dir", "state", "--listen", tokenText}, wantProblem: "--listen"},
		"listen address variable":        {arguments: []string{"--state-dir", "state"}, variables: map[string]string{"ELOHIM_AGENT_LISTEN": tokenText}, wantProblem: "--listen"},
		"port of the listen address":     {arguments: []string{"--state-dir", "state", "--listen", "localhost:" + tokenText}, wantProblem: "--listen"},
		"host of a listen address":       {arguments: []string{"--state-dir", "state", "--listen", tokenText + ":port"}, wantProblem: "--listen"},
		"listen address with two colons": {arguments: []string{"--state-dir", "state", "--listen", tokenText + ":1:2"}, wantProblem: "--listen"},
	}
	for name, testCase := range cases {
		test.Run(name, func(test *testing.T) {
			usageOutput := &bytes.Buffer{}
			_, configError := LoadRunConfig(testCase.arguments, environment(testCase.variables), usageOutput)
			if configError == nil || !strings.Contains(configError.Error(), testCase.wantProblem) {
				test.Fatalf("error = %v, want one naming %s", configError, testCase.wantProblem)
			}
			wantNoSecret(test, "the error", configError.Error(), token)
			wantNoSecret(test, "the usage output", usageOutput.String(), token)
		})
	}
}

// AC-9: run refuses a listen address that isn't host:port, and a stray
// argument.
func TestLoadRunConfigRefusesInvalidSettings(test *testing.T) {
	for _, arguments := range [][]string{
		{"--state-dir", "state", "--listen", "7475"},
		{"--state-dir", "state", "--listen", "localhost:agent"},
		{"--state-dir", "state", "--listen", ":70000"},
		{"--state-dir", "state", "extra"},
	} {
		if _, configError := LoadRunConfig(arguments, environment(nil), &bytes.Buffer{}); configError == nil {
			test.Errorf("%v: no error", arguments)
		}
	}
}

// m1/install-bundles AC-5: run takes what to enroll with from
// ELOHIM_AGENT_HUB_PIN and ELOHIM_AGENT_TOKEN, for its own state folder, and
// has nothing to enroll with when neither is set. Empty counts as unset.
func TestLoadRunConfigReadsTheEnrollmentFromVariables(test *testing.T) {
	token, tokenText := newToken(test)
	config, configError := LoadRunConfig([]string{"--state-dir", "/state"},
		environment(map[string]string{"ELOHIM_AGENT_HUB_PIN": validPin, "ELOHIM_AGENT_TOKEN": tokenText}), &bytes.Buffer{})
	if configError != nil {
		test.Fatal(configError)
	}
	if config.Enrollment == nil || config.Enrollment.StateDirectory != absolutePath(test, "/state") || config.Enrollment.HubPin != validPin ||
		!bytes.Equal(config.Enrollment.Token, token) {
		test.Errorf("enrollment = %+v, want the variables' pin and token for /state", config.Enrollment)
	}

	config, configError = LoadRunConfig([]string{"--state-dir", "/state"},
		environment(map[string]string{"ELOHIM_AGENT_HUB_PIN": "", "ELOHIM_AGENT_TOKEN": ""}), &bytes.Buffer{})
	if configError != nil || config.Enrollment != nil {
		test.Errorf("without the variables: enrollment %+v, error %v; want neither", config.Enrollment, configError)
	}
}

// m1/install-bundles AC-5 (the table's last row, and variables only): one of
// the two variables missing or malformed is an error that names the variable
// and quotes neither value, also when they're swapped. run has no flag for
// either.
func TestLoadRunConfigRefusesAnIncompleteOrMalformedEnrollment(test *testing.T) {
	token, tokenText := newToken(test)
	malformedPin := validPin + "0"
	cases := map[string]struct {
		hubPin, tokenText string
		arguments         []string
		wantProblem       string
	}{
		"no pin":          {tokenText: tokenText, wantProblem: "ELOHIM_AGENT_HUB_PIN is missing"},
		"no token":        {hubPin: validPin, wantProblem: "ELOHIM_AGENT_TOKEN is missing"},
		"malformed pin":   {hubPin: malformedPin, tokenText: tokenText, wantProblem: "ELOHIM_AGENT_HUB_PIN: must be"},
		"malformed token": {hubPin: validPin, tokenText: tokenText + "0", wantProblem: "ELOHIM_AGENT_TOKEN: must be"},
		"swapped":         {hubPin: tokenText, tokenText: validPin, wantProblem: "ELOHIM_AGENT_HUB_PIN: must be"},
		"token flag":      {arguments: []string{"--token", tokenText}, wantProblem: "unknown or incomplete flag"},
		"pin flag":        {arguments: []string{"--hub-pin", validPin}, wantProblem: "unknown or incomplete flag"},
	}
	for name, testCase := range cases {
		test.Run(name, func(test *testing.T) {
			variables := map[string]string{"ELOHIM_AGENT_HUB_PIN": testCase.hubPin, "ELOHIM_AGENT_TOKEN": testCase.tokenText}
			_, configError := LoadRunConfig(append([]string{"--state-dir", "state"}, testCase.arguments...), environment(variables), &bytes.Buffer{})
			if configError == nil || !strings.Contains(configError.Error(), testCase.wantProblem) {
				test.Fatalf("error = %v, want one saying %q", configError, testCase.wantProblem)
			}
			wantNoSecret(test, "the error", configError.Error(), token)
			if strings.Contains(configError.Error(), validPin) {
				test.Errorf("the error quotes the pin: %v", configError)
			}
		})
	}
}

// AC-9: run -help prints the settings and returns flag.ErrHelp.
func TestLoadRunConfigHelp(test *testing.T) {
	usageOutput := &bytes.Buffer{}
	_, configError := LoadRunConfig([]string{"-help"}, environment(nil), usageOutput)
	if !errors.Is(configError, flag.ErrHelp) || !strings.Contains(usageOutput.String(), "ELOHIM_AGENT_LISTEN") {
		test.Errorf("-help: error %v, usage %q; want flag.ErrHelp and the settings listed", configError, usageOutput)
	}
}

// AC-8: a state folder or host root that can't be made absolute is reported without its
// value, which a mistyped command line could make the token. A relative
// path can't be made absolute when the working directory no longer exists, or on
// Windows, which doesn't delete that one, when it has a NUL character in it.
func TestFolderErrorsNeverEchoTheValue(test *testing.T) {
	token, tokenText := newToken(test)
	invalidFolder := tokenText
	if runtime.GOOS == "windows" {
		invalidFolder = fmt.Sprintf("%s\x00", tokenText)
	} else {
		removedDirectory := filepath.Join(test.TempDir(), "removed")
		if createError := os.Mkdir(removedDirectory, 0o700); createError != nil {
			test.Fatal(createError)
		}
		test.Chdir(removedDirectory)
		if removeError := os.Remove(removedDirectory); removeError != nil {
			test.Fatal(removeError)
		}
	}

	_, enrollError := LoadEnrollConfig([]string{"--state-dir", invalidFolder, "--hub-pin", validPin, "--token", tokenText}, environment(nil), &bytes.Buffer{})
	_, runError := LoadRunConfig([]string{"--state-dir", invalidFolder}, environment(nil), &bytes.Buffer{})
	for command, configError := range map[string]error{"enroll": enrollError, "run": runError} {
		if configError == nil || !strings.Contains(configError.Error(), "ELOHIM_AGENT_STATE_DIR (--state-dir)") {
			test.Fatalf("%s: error = %v, want one naming --state-dir", command, configError)
		}
		wantNoSecret(test, command+"'s error", configError.Error(), token)
	}

	_, hostRootError := LoadRunConfig([]string{"--state-dir", "/state", "--host-root", invalidFolder}, environment(nil), &bytes.Buffer{})
	if hostRootError == nil || !strings.Contains(hostRootError.Error(), "ELOHIM_AGENT_HOST_ROOT (--host-root)") {
		test.Fatalf("error = %v, want one naming --host-root", hostRootError)
	}
	wantNoSecret(test, "the host root's error", hostRootError.Error(), token)
}
