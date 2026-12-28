package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

// m2/second-factor AC-15: an argument that a command doesn't expect, which may be a
// password pasted into the wrong place, is in neither output. The error says what is
// expected instead.
func TestNoCommandRepeatsAnUnexpectedArgument(test *testing.T) {
	const pasted = "MFZW-4YTB-OI3D-KNRX"
	for _, testCase := range []struct {
		name      string
		arguments []string
		wantText  string
	}{
		{"an unknown command", []string{pasted}, "unknown command: run the hub with flags only, or give one of the commands below"},
		{"a start of the hub", []string{"--log-level", "info", pasted}, "a command comes before its flags"},
		{"tls reset", []string{"tls", "reset", pasted}, "unexpected argument: settings are flags or ELOHIM_* variables"},
		{"a second address", []string{"login", "allow", "192.0.2.7", pasted}, "unexpected argument: give one address"},
		{"restore", []string{"restore", "elohim-backup-20261220T184000Z-v0.1.0.tar", pasted}, "unexpected flag or argument: give one name from the list of backups"},
		{"a flag of restore", []string{"restore", "--" + pasted}, "unexpected flag or argument: give one name from the list of backups"},
		{"no IP address", []string{"login", "allow", pasted}, "isn't an IP address, such as 192.0.2.7 or 2001:db8::7"},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			var standardOutput, standardError bytes.Buffer

			exitCode := run(context.Background(), testCase.arguments, func(string) string { return "" }, &standardOutput, &standardError)

			output := standardOutput.String() + standardError.String()
			if exitCode == 0 || !strings.Contains(output, testCase.wantText) {
				test.Errorf("exit code %d and output %q, want non-zero and %q", exitCode, output, testCase.wantText)
			}
			if strings.Contains(output, pasted) {
				test.Errorf("the output repeats the argument: %q", output)
			}
		})
	}
}
