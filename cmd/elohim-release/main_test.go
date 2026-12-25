package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"elohim/internal/shared/release"
	"elohim/internal/shared/version"
)

const (
	agentImageDigest = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	hubImageDigest   = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
)

// binaryContents are stand-ins for the three built agent binaries.
var binaryContents = map[string]string{
	"elohim-agent-linux-amd64":       "the linux/amd64 agent",
	"elohim-agent-linux-arm64":       "the linux/arm64 agent",
	"elohim-agent-windows-amd64.exe": "the windows/amd64 agent",
}

// writeBinaries fills a new folder with the three stand-in binaries.
func writeBinaries(test *testing.T) string {
	test.Helper()
	folder := test.TempDir()
	for fileName, contents := range binaryContents {
		if writeError := os.WriteFile(filepath.Join(folder, fileName), []byte(contents), 0o600); writeError != nil {
			test.Fatalf("writing %s: %v", fileName, writeError)
		}
	}
	return folder
}

// manifestArguments is a complete, valid command line writing to outputPath.
func manifestArguments(binariesFolder string, outputPath string) []string {
	return []string{
		"manifest",
		"--version", "0.3.0",
		"--binaries", binariesFolder,
		"--agent-image-digest", agentImageDigest,
		"--hub-image-digest", hubImageDigest,
		"--output", outputPath,
	}
}

// AC-2: the command hashes the binaries itself, takes the image digests as
// arguments, and writes a manifest the verifier's parser accepts.
func TestManifestCommandWritesManifest(test *testing.T) {
	outputPath := filepath.Join(test.TempDir(), "manifest.json")
	if runError := run(manifestArguments(writeBinaries(test), outputPath), io.Discard, io.Discard); runError != nil {
		test.Fatalf("run() = %v", runError)
	}
	written, readError := os.ReadFile(filepath.Clean(outputPath))
	if readError != nil {
		test.Fatalf("reading the written manifest: %v", readError)
	}
	manifest, parseError := release.ParseManifest(written)
	if parseError != nil {
		test.Fatalf("the written manifest doesn't parse: %v", parseError)
	}

	hashOf := func(fileName string) string {
		hash := sha256.Sum256([]byte(binaryContents[fileName]))
		return hex.EncodeToString(hash[:])
	}
	want := release.Manifest{
		FormatVersion: 1,
		Version:       "0.3.0",
		Artifacts: []release.Artifact{
			{Component: "agent", Kind: "binary", OS: "linux", Architecture: "amd64", FileName: "elohim-agent-linux-amd64", SHA256: hashOf("elohim-agent-linux-amd64"), AgentProtocolMajor: version.AgentProtocolMajor},
			{Component: "agent", Kind: "binary", OS: "linux", Architecture: "arm64", FileName: "elohim-agent-linux-arm64", SHA256: hashOf("elohim-agent-linux-arm64"), AgentProtocolMajor: version.AgentProtocolMajor},
			{Component: "agent", Kind: "binary", OS: "windows", Architecture: "amd64", FileName: "elohim-agent-windows-amd64.exe", SHA256: hashOf("elohim-agent-windows-amd64.exe"), AgentProtocolMajor: version.AgentProtocolMajor},
			{Component: "agent", Kind: "image", Digest: agentImageDigest, AgentProtocolMajor: version.AgentProtocolMajor},
			{Component: "hub", Kind: "image", Digest: hubImageDigest},
		},
	}
	if !slices.Equal(manifest.Artifacts, want.Artifacts) || manifest.Version != want.Version || manifest.FormatVersion != want.FormatVersion {
		test.Errorf("manifest = %+v, want %+v", manifest, want)
	}
	if !bytes.HasSuffix(written, []byte("\n}\n")) || !bytes.HasPrefix(written, []byte("{\n  \"formatVersion\": 1,\n")) {
		test.Errorf("the manifest isn't two-space indented with one trailing newline:\n%s", written)
	}
}

// AC-2: the same inputs give byte-identical output, whichever folder the
// binaries are in.
func TestManifestCommandIsDeterministic(test *testing.T) {
	outputFolder := test.TempDir()
	firstPath := filepath.Join(outputFolder, "first.json")
	secondPath := filepath.Join(outputFolder, "second.json")
	if runError := run(manifestArguments(writeBinaries(test), firstPath), io.Discard, io.Discard); runError != nil {
		test.Fatalf("first run() = %v", runError)
	}
	if runError := run(manifestArguments(writeBinaries(test), secondPath), io.Discard, io.Discard); runError != nil {
		test.Fatalf("second run() = %v", runError)
	}
	first, firstError := os.ReadFile(filepath.Clean(firstPath))
	second, secondError := os.ReadFile(filepath.Clean(secondPath))
	if firstError != nil || secondError != nil {
		test.Fatalf("reading the manifests: %v, %v", firstError, secondError)
	}
	if !bytes.Equal(first, second) {
		test.Errorf("two runs differ:\n%s\n%s", first, second)
	}
}

// AC-2: the command reads no key. Its only inputs are these five flags and
// the binaries; a flag for a key would show up here.
func TestManifestCommandTakesNoKey(test *testing.T) {
	flags, _ := manifestFlags(io.Discard)
	var names []string
	flags.VisitAll(func(declared *flag.Flag) { names = append(names, declared.Name) })
	want := []string{"agent-image-digest", "binaries", "hub-image-digest", "output", "version"}
	if !slices.Equal(names, want) {
		test.Errorf("flags = %v, want exactly %v", names, want)
	}
}

// checkRefusal fails the test unless a command ended with an error that has wantReason, and
// has written nothing.
func checkRefusal(test *testing.T, runError error, wantReason, outputPath string) {
	test.Helper()
	if runError == nil || !strings.Contains(runError.Error(), wantReason) {
		test.Errorf("run() = %v, want an error mentioning %q", runError, wantReason)
	}
	if _, inspectError := os.Stat(outputPath); !errors.Is(inspectError, fs.ErrNotExist) {
		test.Errorf("a file was written despite the error (%v)", inspectError)
	}
}

// AC-2: invalid inputs write no manifest.
func TestManifestCommandRejects(test *testing.T) {
	cases := []struct {
		name       string
		arrange    func(test *testing.T, binariesFolder string, arguments []string) []string
		wantReason string
	}{
		{"no subcommand", func(_ *testing.T, _ string, _ []string) []string { return nil }, "usage:"},
		{"unknown subcommand", func(_ *testing.T, _ string, _ []string) []string { return []string{"sign"} }, "usage:"},
		{"a flag for a key", func(_ *testing.T, _ string, arguments []string) []string {
			return append(arguments, "--secret-key", "minisign.key")
		}, "flag provided but not defined"},
		{"extra argument", func(_ *testing.T, _ string, arguments []string) []string { return append(arguments, "extra") }, "unexpected argument"},
		{"missing version", func(_ *testing.T, _ string, arguments []string) []string {
			return slices.Delete(arguments, 1, 3)
		}, "--version is required"},
		{"version with the tag's v", func(_ *testing.T, _ string, arguments []string) []string {
			arguments[2] = "v0.3.0"
			return arguments
		}, "version:"},
		{"malformed image digest", func(_ *testing.T, _ string, arguments []string) []string {
			arguments[6] = "latest"
			return arguments
		}, "digest is malformed"},
		{"missing binary", func(test *testing.T, binariesFolder string, arguments []string) []string {
			if removeError := os.Remove(filepath.Join(binariesFolder, "elohim-agent-linux-arm64")); removeError != nil {
				test.Fatalf("removing a binary: %v", removeError)
			}
			return arguments
		}, "finding the release binary"},
		{"stray file", func(test *testing.T, binariesFolder string, arguments []string) []string {
			if writeError := os.WriteFile(filepath.Join(binariesFolder, "elohim-hub-linux-amd64"), []byte("stray"), 0o600); writeError != nil {
				test.Fatalf("writing a stray file: %v", writeError)
			}
			return arguments
		}, "isn't a release binary"},
		{"binary is a link", func(test *testing.T, binariesFolder string, arguments []string) []string {
			linkPath := filepath.Join(binariesFolder, "elohim-agent-linux-arm64")
			if removeError := os.Remove(linkPath); removeError != nil {
				test.Fatalf("removing a binary: %v", removeError)
			}
			if linkError := os.Symlink("elohim-agent-linux-amd64", linkPath); linkError != nil {
				test.Fatalf("linking a binary: %v", linkError)
			}
			return arguments
		}, "is not a regular file"},
		{"binaries folder missing", func(_ *testing.T, _ string, arguments []string) []string {
			arguments[4] = filepath.Join(arguments[4], "missing")
			return arguments
		}, "listing the binaries folder"},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			binariesFolder := writeBinaries(test)
			outputPath := filepath.Join(test.TempDir(), "manifest.json")
			arguments := testCase.arrange(test, binariesFolder, manifestArguments(binariesFolder, outputPath))
			runError := run(arguments, io.Discard, io.Discard)
			checkRefusal(test, runError, testCase.wantReason, outputPath)
		})
	}
}
