// Package release reads and verifies the signed release manifest: the list of
// a release's artifacts with their hashes, signed in minisign format. The hub
// verifies a manifest before importing it and agents verify it again before
// installing an update, both through Verify, so one implementation decides
// what counts as a genuine release. It never signs: releases are signed with
// the minisign tool, and no Elohim code touches the signing key.
package release

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"

	"elohim/internal/shared/uniquenames"
	"elohim/internal/shared/version"
)

// MaximumManifestSize caps the manifest at 1 MiB, far above a real one (under
// 2 KiB), so a hostile distribution point can't make a verifier hash or parse
// an unbounded document.
const MaximumManifestSize = 1 << 20

// FormatVersion is the manifest format major this build writes and the only
// one it reads. Within a major, later builds only add fields and entries.
const FormatVersion = 1

// The components and kinds this build knows. A manifest may hold others,
// which consumers skip.
const (
	ComponentAgent = "agent"
	ComponentHub   = "hub"
	KindBinary     = "binary"
	KindImage      = "image"
)

var (
	// ErrManifestTooLarge reports a manifest over MaximumManifestSize.
	ErrManifestTooLarge = errors.New("the release manifest is larger than 1 MiB")
	// ErrManifestInvalid reports a manifest that strict parsing rejects. The
	// wrapped message says which rule it broke.
	ErrManifestInvalid = errors.New("the release manifest is invalid")
)

// Manifest is a parsed release manifest. A value returned by ParseManifest or
// Verify has passed every check in ParseManifest.
type Manifest struct {
	// FormatVersion is the format major, always FormatVersion after parsing.
	FormatVersion int `json:"formatVersion"`
	// Version is the release version as bare semantic versioning ("0.3.0").
	Version string `json:"version"`
	// Artifacts holds one entry per artifact, in the manifest's order,
	// including entries of a component, kind or platform this build doesn't
	// know.
	Artifacts []Artifact `json:"artifacts"`
}

// Artifact is one manifest entry. Fields that don't apply to its kind are
// empty, whatever the manifest held there: a binary has OS, Architecture,
// FileName and SHA256; an image has Digest; an entry of a kind this build
// doesn't know has only Component and Kind.
type Artifact struct {
	// Component is what the artifact is a build of: ComponentAgent,
	// ComponentHub, or a component a later release added.
	Component string `json:"component"`
	// Kind is KindBinary, KindImage, or a kind a later release added.
	Kind string `json:"kind"`
	// OS and Architecture are Go's GOOS and GOARCH values.
	OS           string `json:"os,omitempty"`
	Architecture string `json:"architecture,omitempty"`
	// FileName is the file's name under the release's folder at the
	// distribution point.
	FileName string `json:"fileName,omitempty"`
	// SHA256 is the file's SHA-256 as 64 lower-case hex characters.
	SHA256 string `json:"sha256,omitempty"`
	// Digest is the OCI image index digest, "sha256:" plus 64 lower-case hex
	// characters.
	Digest string `json:"digest,omitempty"`
	// AgentProtocolMajor is the agent protocol major the artifact speaks:
	// at least 1 on agent binaries and images; 0 on hub entries and on
	// entries of a kind this build doesn't know.
	AgentProtocolMajor int `json:"agentProtocolMajor,omitempty"`
}

var (
	// Components and kinds are short lower-case tokens, so one this build
	// doesn't know is still safe to log and compare.
	tokenPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	// GOOS and GOARCH values are lower-case letters and digits ("linux",
	// "arm64", "wasip1").
	platformPattern = regexp.MustCompile(`^[a-z0-9]{1,32}$`)
	// A file name becomes a URL path segment and a local file name: no
	// separators, no leading dot, at most 128 characters.
	fileNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)
	sha256Pattern   = regexp.MustCompile(`^[0-9a-f]{64}$`)
	digestPattern   = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// artifactKey identifies an entry for the duplicate and required-entry
// checks. An image has no OS or architecture, so its key is its component
// and kind alone.
type artifactKey struct {
	component    string
	kind         string
	os           string
	architecture string
}

// requiredArtifacts are the entries every format 1 manifest has. Dropping one
// needs a new format major, because builds in the field reject a manifest
// without it.
var requiredArtifacts = []artifactKey{
	{component: ComponentAgent, kind: KindBinary, os: "linux", architecture: "amd64"},
	{component: ComponentAgent, kind: KindBinary, os: "linux", architecture: "arm64"},
	{component: ComponentAgent, kind: KindBinary, os: "windows", architecture: "amd64"},
	{component: ComponentAgent, kind: KindImage},
	{component: ComponentHub, kind: KindImage},
}

// ParseManifest strictly parses a release manifest. It doesn't check a
// signature: call Verify for a manifest from outside the process, and
// ParseManifest only for bytes that are already trusted or being written.
//
// It returns ErrManifestTooLarge for a document over MaximumManifestSize, and
// an error wrapping ErrManifestInvalid for invalid JSON, a name repeated in
// an object, an unknown format major, a malformed version or artifact field,
// a duplicated binary or image, or a missing required entry. Fields it
// doesn't know are ignored, as is a field of the other kind (a digest on a
// binary). Entries with an unknown component, kind or platform are kept, so
// an older build reads a newer release's manifest.
func ParseManifest(document []byte) (Manifest, error) {
	if len(document) > MaximumManifestSize {
		return Manifest{}, ErrManifestTooLarge
	}
	if duplicateError := uniquenames.Check(document); duplicateError != nil {
		return Manifest{}, invalidManifest("%v", duplicateError)
	}
	// Decoded by name into raw values rather than into a struct, because a
	// struct decode matches names without regard to case and so would read
	// "Version" as "version".
	var fields map[string]json.RawMessage
	if decodeError := json.Unmarshal(document, &fields); decodeError != nil {
		return Manifest{}, invalidManifest("decoding JSON: %v", decodeError)
	}
	if fields == nil {
		return Manifest{}, invalidManifest("it must be a JSON object")
	}

	// The format major is checked before anything else: another major may
	// lay out every other field differently.
	formatVersion, formatError := integerField(fields, "formatVersion")
	if formatError != nil {
		return Manifest{}, invalidManifest("%v", formatError)
	}
	if formatVersion != FormatVersion {
		return Manifest{}, invalidManifest("format version %d is not supported; this build reads format %d", formatVersion, FormatVersion)
	}

	releaseVersion, versionError := stringField(fields, "version")
	if versionError != nil {
		return Manifest{}, invalidManifest("%v", versionError)
	}
	if validateError := version.ValidateRelease(releaseVersion); validateError != nil {
		return Manifest{}, invalidManifest("version: %v", validateError)
	}

	rawArtifacts, hasArtifacts := fields["artifacts"]
	if !hasArtifacts {
		return Manifest{}, invalidManifest("artifacts is missing")
	}
	var entries []map[string]json.RawMessage
	if decodeError := json.Unmarshal(rawArtifacts, &entries); decodeError != nil {
		return Manifest{}, invalidManifest("artifacts must be an array of objects")
	}

	artifacts := make([]Artifact, 0, len(entries))
	seen := make(map[artifactKey]struct{}, len(entries))
	for entryIndex, entry := range entries {
		artifact, artifactError := parseArtifact(entry)
		if artifactError != nil {
			return Manifest{}, invalidManifest("artifact %d: %v", entryIndex, artifactError)
		}
		artifacts = append(artifacts, artifact)
		// An entry of a kind this build doesn't know is never a duplicate:
		// what tells two of them apart isn't known here.
		if artifact.Kind != KindBinary && artifact.Kind != KindImage {
			continue
		}
		key := artifactKey{component: artifact.Component, kind: artifact.Kind, os: artifact.OS, architecture: artifact.Architecture}
		if _, duplicated := seen[key]; duplicated {
			return Manifest{}, invalidManifest("artifact %d duplicates an earlier entry (%s)", entryIndex, key)
		}
		seen[key] = struct{}{}
	}
	for _, required := range requiredArtifacts {
		if _, present := seen[required]; !present {
			return Manifest{}, invalidManifest("the required entry is missing: %s", required)
		}
	}
	return Manifest{FormatVersion: formatVersion, Version: releaseVersion, Artifacts: artifacts}, nil
}

// Encode writes the manifest in its one canonical form: fields in a fixed
// order, two-space indentation and one trailing newline, so the same manifest
// always gives the same bytes to sign. It returns the ParseManifest error if
// the manifest wouldn't parse, so a release tool can't write a manifest that
// hubs and agents reject.
func (manifest Manifest) Encode() ([]byte, error) {
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetIndent("", "  ")
	if encodeError := encoder.Encode(manifest); encodeError != nil {
		return nil, fmt.Errorf("encoding the release manifest: %w", encodeError)
	}
	if _, parseError := ParseManifest(encoded.Bytes()); parseError != nil {
		return nil, parseError
	}
	return encoded.Bytes(), nil
}

// String describes the entry in error messages, e.g. "agent binary
// linux/amd64" or "hub image".
func (key artifactKey) String() string {
	if key.os == "" && key.architecture == "" {
		return fmt.Sprintf("%s %s", key.component, key.kind)
	}
	return fmt.Sprintf("%s %s %s/%s", key.component, key.kind, key.os, key.architecture)
}

// parseArtifact checks one entry. Its component and kind are always checked.
// A binary or an image then has the fields of its kind checked and read; a
// field of the other kind is ignored like any unknown field. An entry of a
// kind this build doesn't know has nothing else interpreted, because a later
// release decides what its fields mean.
func parseArtifact(entry map[string]json.RawMessage) (Artifact, error) {
	if entry == nil {
		return Artifact{}, errors.New("it must be a JSON object")
	}
	var artifact Artifact
	var kindChecks []fieldCheck
	headerChecks := []fieldCheck{
		{name: "component", target: &artifact.Component, pattern: tokenPattern},
		{name: "kind", target: &artifact.Kind, pattern: tokenPattern},
	}
	if checkError := applyFieldChecks(entry, headerChecks); checkError != nil {
		return Artifact{}, checkError
	}
	switch artifact.Kind {
	case KindBinary:
		kindChecks = []fieldCheck{
			{name: "os", target: &artifact.OS, pattern: platformPattern},
			{name: "architecture", target: &artifact.Architecture, pattern: platformPattern},
			{name: "fileName", target: &artifact.FileName, pattern: fileNamePattern},
			{name: "sha256", target: &artifact.SHA256, pattern: sha256Pattern},
		}
	case KindImage:
		kindChecks = []fieldCheck{{name: "digest", target: &artifact.Digest, pattern: digestPattern}}
	default:
		return artifact, nil
	}
	if checkError := applyFieldChecks(entry, kindChecks); checkError != nil {
		return Artifact{}, checkError
	}

	if _, present := entry["agentProtocolMajor"]; present {
		protocolMajor, protocolError := integerField(entry, "agentProtocolMajor")
		if protocolError != nil {
			return Artifact{}, protocolError
		}
		if protocolMajor < 1 {
			return Artifact{}, errors.New("agentProtocolMajor must be at least 1")
		}
		artifact.AgentProtocolMajor = protocolMajor
	}
	switch artifact.Component {
	case ComponentAgent:
		if artifact.AgentProtocolMajor == 0 {
			return Artifact{}, errors.New("an agent entry needs agentProtocolMajor")
		}
	case ComponentHub:
		if artifact.AgentProtocolMajor != 0 {
			return Artifact{}, errors.New("a hub entry has no agentProtocolMajor")
		}
	}
	return artifact, nil
}

// fieldCheck is one required string field of an entry: where its value goes
// and the syntax it must have.
type fieldCheck struct {
	name    string
	target  *string
	pattern *regexp.Regexp
}

// applyFieldChecks reads each checked field from entry into its target. A
// missing field, a value that isn't a string and one that doesn't match its
// pattern are errors.
func applyFieldChecks(entry map[string]json.RawMessage, checks []fieldCheck) error {
	for _, check := range checks {
		value, valueError := stringField(entry, check.name)
		if valueError != nil {
			return valueError
		}
		if !check.pattern.MatchString(value) {
			return fmt.Errorf("%s is malformed", check.name)
		}
		*check.target = value
	}
	return nil
}

// stringField returns the JSON string under name. A missing member, a null
// and any other type are errors.
func stringField(fields map[string]json.RawMessage, name string) (string, error) {
	raw, present := fields[name]
	if !present {
		return "", fmt.Errorf("%s is missing", name)
	}
	var value *string
	if decodeError := json.Unmarshal(raw, &value); decodeError != nil || value == nil {
		return "", fmt.Errorf("%s must be a string", name)
	}
	return *value, nil
}

// integerField returns the JSON integer under name. A missing member, a
// null, a fraction and any other type are errors.
func integerField(fields map[string]json.RawMessage, name string) (int, error) {
	raw, present := fields[name]
	if !present {
		return 0, fmt.Errorf("%s is missing", name)
	}
	var value *int
	if decodeError := json.Unmarshal(raw, &value); decodeError != nil || value == nil {
		return 0, fmt.Errorf("%s must be an integer", name)
	}
	return *value, nil
}

// invalidManifest builds a parsing error that wraps ErrManifestInvalid, so
// callers can tell a rejected manifest from a rejected signature.
func invalidManifest(format string, arguments ...any) error {
	return fmt.Errorf("%w: %s", ErrManifestInvalid, fmt.Sprintf(format, arguments...))
}
