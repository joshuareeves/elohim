// Command elohim-release makes and checks what belongs to a release besides its
// programs and images: the manifest, which lists the artifacts and their hashes
// that hubs and agents verify before installing anything, the compose file and
// the text of the release's page. tools/build-release.sh runs most of its
// commands. The manifest is signed with the minisign tool in a separate job:
// this program reads no secret key and signs nothing. See
// docs/process/release.md.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"elohim/internal/shared/release"
	"elohim/internal/shared/version"
)

// agentPlatforms are the platforms a release has an agent binary for, in the
// order their entries are written (ARCHITECTURE.md §2.2).
var agentPlatforms = []platform{
	{os: "linux", architecture: "amd64"},
	{os: "linux", architecture: "arm64"},
	{os: "windows", architecture: "amd64"},
}

// platform is a Go build target: its GOOS and GOARCH values.
type platform struct {
	os           string
	architecture string
}

// agentFileName is the name the agent binary for the platform has in the
// binaries folder and at the distribution point.
func (platform platform) agentFileName() string {
	fileName := fmt.Sprintf("elohim-agent-%s-%s", platform.os, platform.architecture)
	if platform.os == "windows" {
		return fileName + ".exe"
	}
	return fileName
}

func main() {
	if runError := run(os.Args[1:], os.Stdout, os.Stderr); runError != nil {
		fmt.Fprintln(os.Stderr, "elohim-release:", runError)
		os.Exit(1)
	}
}

// options are the inputs of `elohim-release manifest`. They are all there
// is: the command reads nothing else but the three binaries.
type options struct {
	releaseVersion   string
	binariesFolder   string
	agentImageDigest string
	hubImageDigest   string
	outputPath       string
}

// manifestFlags declares the command's flags, writing parsed values into
// the returned options.
func manifestFlags(usageOutput io.Writer) (*flag.FlagSet, *options) {
	var parsed options
	flags := newFlags("manifest", usageOutput)
	flags.StringVar(&parsed.releaseVersion, "version", "", "release version without the tag's v, e.g. 0.3.0")
	flags.StringVar(&parsed.binariesFolder, "binaries", "", "folder holding exactly the three agent binaries")
	flags.StringVar(&parsed.agentImageDigest, "agent-image-digest", "", "OCI image index digest of the multi-arch agent image (sha256:...)")
	flags.StringVar(&parsed.hubImageDigest, "hub-image-digest", "", "OCI image index digest of the multi-arch hub image (sha256:...)")
	flags.StringVar(&parsed.outputPath, "output", "", "file to write the manifest to")
	return flags, &parsed
}

// run executes the command line after the program name. A command writes its
// file only if every input is valid.
func run(arguments []string, standardOutput, usageOutput io.Writer) error {
	if len(arguments) > 0 {
		commandArguments := arguments[1:]
		switch arguments[0] {
		case "check":
			return runCheck(commandArguments, usageOutput)
		case "addresses":
			return runAddresses(commandArguments, standardOutput, usageOutput)
		case "manifest":
			return runManifest(commandArguments, usageOutput)
		case "compose":
			return runCompose(commandArguments, usageOutput)
		case "page":
			return runPage(commandArguments, usageOutput)
		case "verify":
			return runVerify(commandArguments, usageOutput)
		}
	}
	return errors.New("usage: elohim-release check|addresses|manifest|compose|page|verify; a command with --help lists its options")
}

// newFlags returns the flags of a command, still without any.
func newFlags(command string, usageOutput io.Writer) *flag.FlagSet {
	flags := flag.NewFlagSet(fmt.Sprintf("elohim-release %s", command), flag.ContinueOnError)
	flags.SetOutput(usageOutput)
	return flags
}

// parseFlags reads a command's arguments into its flags, every one of which is
// required.
func parseFlags(flags *flag.FlagSet, arguments []string) error {
	if parseError := flags.Parse(arguments); parseError != nil {
		return fmt.Errorf("reading the arguments: %w", parseError)
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	var missingFlagError error
	flags.VisitAll(func(declared *flag.Flag) {
		if declared.Value.String() == "" && missingFlagError == nil {
			missingFlagError = fmt.Errorf("--%s is required", declared.Name)
		}
	})
	return missingFlagError
}

// writeText writes a finished file of the release to path, in place of one that
// is there.
func writeText(path, text string) error {
	// os.WriteFile reports a failed close, so a short write isn't missed.
	//nolint:gosec // G703: whoever runs this program chooses the path, with no more rights than their own.
	if writeError := os.WriteFile(path, []byte(text), 0o600); writeError != nil {
		return fmt.Errorf("writing the release's file: %w", writeError)
	}
	return nil
}

// runManifest writes the release's manifest. It takes the images' digests as
// given and hashes the agent's three programs itself. It writes nothing unless
// the verifier's own parser accepts the result.
func runManifest(arguments []string, usageOutput io.Writer) error {
	flags, parsed := manifestFlags(usageOutput)
	if parseError := parseFlags(flags, arguments); parseError != nil {
		return parseError
	}

	manifest, buildError := buildManifest(*parsed)
	if buildError != nil {
		return buildError
	}
	// Encode validates the whole manifest with the verifier's own parser, so
	// a malformed version or digest stops here.
	encoded, encodeError := manifest.Encode()
	if encodeError != nil {
		return encodeError
	}
	// os.WriteFile reports a failed close, so a short write isn't missed.
	if writeError := os.WriteFile(parsed.outputPath, encoded, 0o600); writeError != nil {
		return fmt.Errorf("writing the manifest: %w", writeError)
	}
	return nil
}

// buildManifest hashes the agent binaries in the binaries folder and lists
// them with the two images, in a fixed order, so the same inputs always give
// the same manifest. The folder must hold exactly the three binaries: a
// missing one or a stray file means the build isn't the one being released.
func buildManifest(inputs options) (release.Manifest, error) {
	expectedFileNames := make(map[string]struct{}, len(agentPlatforms))
	for _, target := range agentPlatforms {
		expectedFileNames[target.agentFileName()] = struct{}{}
	}
	entries, listError := os.ReadDir(inputs.binariesFolder)
	if listError != nil {
		return release.Manifest{}, fmt.Errorf("listing the binaries folder: %w", listError)
	}
	for _, entry := range entries {
		if _, expected := expectedFileNames[entry.Name()]; !expected {
			return release.Manifest{}, fmt.Errorf("the binaries folder holds %q, which isn't a release binary", entry.Name())
		}
	}

	artifacts := make([]release.Artifact, 0, len(agentPlatforms)+2)
	for _, target := range agentPlatforms {
		hash, hashError := hashFile(inputs.binariesFolder, target.agentFileName())
		if hashError != nil {
			return release.Manifest{}, hashError
		}
		artifacts = append(artifacts, release.Artifact{
			Component:          release.ComponentAgent,
			Kind:               release.KindBinary,
			OS:                 target.os,
			Architecture:       target.architecture,
			FileName:           target.agentFileName(),
			SHA256:             hash,
			AgentProtocolMajor: version.AgentProtocolMajor,
		})
	}
	artifacts = append(artifacts,
		release.Artifact{
			Component:          release.ComponentAgent,
			Kind:               release.KindImage,
			Digest:             inputs.agentImageDigest,
			AgentProtocolMajor: version.AgentProtocolMajor,
		},
		release.Artifact{Component: release.ComponentHub, Kind: release.KindImage, Digest: inputs.hubImageDigest},
	)
	return release.Manifest{FormatVersion: release.FormatVersion, Version: inputs.releaseVersion, Artifacts: artifacts}, nil
}

// hashFile returns the SHA-256, in lower-case hex, of the regular file
// fileName in folder. Anything but a regular file is refused: a release
// binary is never a link or a folder.
func hashFile(folder string, fileName string) (string, error) {
	path := filepath.Join(folder, fileName)
	information, inspectError := os.Lstat(path)
	if inspectError != nil {
		return "", fmt.Errorf("finding the release binary: %w", inspectError)
	}
	if !information.Mode().IsRegular() {
		return "", fmt.Errorf("the release binary %s is not a regular file", fileName)
	}
	file, openError := os.Open(filepath.Clean(path))
	if openError != nil {
		return "", fmt.Errorf("opening the release binary: %w", openError)
	}
	// The file was only read, so a failed close loses nothing.
	defer func() { _ = file.Close() }()

	hasher := sha256.New()
	if _, copyError := io.Copy(hasher, file); copyError != nil {
		return "", fmt.Errorf("hashing %s: %w", fileName, copyError)
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}
