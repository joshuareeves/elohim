package main

import (
	"bytes"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"elohim/internal/shared/release/releasetest"
)

// buildProgram builds this program with a trusted-keys.json of the test's, and returns its
// path. The keys are compiled in, so only a build can have others than the repository's.
func buildProgram(test *testing.T, trustedKeyFile []byte) string {
	test.Helper()
	keyFilePath, pathError := filepath.Abs("../../internal/shared/release/trusted-keys.json")
	if pathError != nil {
		test.Fatal(pathError)
	}
	overlay, encodeError := json.Marshal(map[string]map[string]string{
		"Replace": {keyFilePath: writeFile(test, "trusted-keys.json", string(trustedKeyFile))},
	})
	if encodeError != nil {
		test.Fatal(encodeError)
	}
	// Windows starts only a program whose name ends so; Linux doesn't mind.
	programPath := filepath.Join(test.TempDir(), "elohim-release.exe")
	//nolint:gosec // G204: the arguments are the test's own.
	build := exec.CommandContext(test.Context(), "go", "build", "-overlay", writeFile(test, "overlay.json", string(overlay)), "-o", programPath, ".")
	if output, buildError := build.CombinedOutput(); buildError != nil {
		test.Fatalf("building the program: %v\n%s", buildError, output)
	}
	return programPath
}

// checkProgram fails the test unless the program ends with an error that has wantReason, or
// says nothing and succeeds if that is "".
func checkProgram(test *testing.T, programPath, wantReason string, arguments ...string) {
	test.Helper()
	//nolint:gosec // G204: the program and the arguments are the test's own.
	output, runError := exec.CommandContext(test.Context(), programPath, arguments...).CombinedOutput()
	if wantReason == "" && (runError != nil || len(output) > 0) {
		test.Errorf("%q ended with %v, want no error and no output:\n%s", arguments, runError, output)
	}
	if wantReason != "" && (runError == nil || !strings.Contains(string(output), wantReason)) {
		test.Errorf("%q ended with %v, want an error with %q:\n%s", arguments, runError, wantReason, output)
	}
}

// Spec m2/release-workflow, AC-1: before anything is built, the tag has to be a version, the
// change list has to have text for it, and the source code has to trust a key. The message
// says what is wrong.
func TestCheckCommand(test *testing.T) {
	changeListPath := writeFile(test, "CHANGELOG.md", "## 0.3.0\n\nText\n\n## 0.2.0\n\n")
	programPath := buildProgram(test, releasetest.NewSigner(test).TrustedKeyFile())
	for tag, wantReason := range map[string]string{
		"v0.3.0":         "",
		"0.3.0":          "doesn't begin with v",
		"v0.3":           "isn't v and a version",
		"v0.3.0+build":   "isn't v and a version",
		"v0.3.0 --other": "isn't v and a version",
		"vv0.3.0":        "isn't v and a version",
		"v0.3.0-beta.1":  "has no section for the version 0.3.0-beta.1",
		"v0.2.0":         "doesn't say what is new in 0.2.0",
	} {
		checkProgram(test, programPath, wantReason, "check", "--tag", tag, "--change-list", changeListPath)
	}
	checkProgram(test, programPath, "reading the change list", "check", "--tag", "v0.3.0", "--change-list", changeListPath+".missing")
	checkProgram(test, buildProgram(test, []byte(`{"keys": []}`)), "trusted-keys.json lists no key",
		"check", "--tag", "v0.3.0", "--change-list", changeListPath)
}

// Spec m2/release-workflow, AC-5: a signature is accepted only if it's one of the manifest as
// it is, by a key in trusted-keys.json, and the manifest is that of the version.
func TestVerifyCommand(test *testing.T) {
	signer := releasetest.NewSigner(test)
	programPath := buildProgram(test, signer.TrustedKeyFile())
	manifest := releasetest.Manifest(test, "0.3.0")
	signature := signer.Sign(manifest)
	for _, testCase := range []struct {
		name, releaseVersion string
		manifest, signature  []byte
		wantReason           string
	}{
		{"as it was signed", "0.3.0", manifest, signature, ""},
		{"another version", "0.3.1", manifest, signature, "is that of the version 0.3.0, not \"0.3.1\""},
		{"a version that begins the same", "0.3.0-beta.1", manifest, signature, "is that of the version 0.3.0"},
		{"changed after signing", "0.3.0", bytes.Replace(manifest, []byte("aaaa"), []byte("bbbb"), 1), signature, "doesn't match the manifest"},
		{"another key", "0.3.0", manifest, releasetest.NewSigner(test).Sign(manifest), "by a key this build doesn't trust"},
		{"no signature", "0.3.0", manifest, nil, "the release signature is malformed"},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			checkProgram(test, programPath, testCase.wantReason, "verify", "--version", testCase.releaseVersion,
				"--manifest", writeFile(test, "manifest.json", string(testCase.manifest)),
				"--signature", writeFile(test, "manifest.json.minisig", string(testCase.signature)))
		})
	}
}
