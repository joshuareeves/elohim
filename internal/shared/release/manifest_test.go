package release

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// AC-1: the canonical encoding holds the format version, the bare release
// version and the five required entries with exactly the fields of their
// kind, and it parses back to the same manifest.
func TestManifestFormat(test *testing.T) {
	encoded := validManifestFile(test)
	want := `{
  "formatVersion": 1,
  "version": "0.3.0",
  "artifacts": [
    {
      "component": "agent",
      "kind": "binary",
      "os": "linux",
      "architecture": "amd64",
      "fileName": "elohim-agent-linux-amd64",
      "sha256": "` + repeatedDigit('a') + `",
      "agentProtocolMajor": 1
    },
    {
      "component": "agent",
      "kind": "binary",
      "os": "linux",
      "architecture": "arm64",
      "fileName": "elohim-agent-linux-arm64",
      "sha256": "` + repeatedDigit('b') + `",
      "agentProtocolMajor": 1
    },
    {
      "component": "agent",
      "kind": "binary",
      "os": "windows",
      "architecture": "amd64",
      "fileName": "elohim-agent-windows-amd64.exe",
      "sha256": "` + repeatedDigit('c') + `",
      "agentProtocolMajor": 1
    },
    {
      "component": "agent",
      "kind": "image",
      "digest": "sha256:` + repeatedDigit('d') + `",
      "agentProtocolMajor": 1
    },
    {
      "component": "hub",
      "kind": "image",
      "digest": "sha256:` + repeatedDigit('e') + `"
    }
  ]
}
`
	if string(encoded) != want {
		test.Errorf("Encode() =\n%s\nwant\n%s", encoded, want)
	}
	parsed, parseError := ParseManifest(encoded)
	if parseError != nil {
		test.Fatalf("ParseManifest(Encode()) = %v", parseError)
	}
	if !reflect.DeepEqual(parsed, validManifest()) {
		test.Errorf("ParseManifest(Encode()) = %+v, want %+v", parsed, validManifest())
	}
}

// AC-2: Encode refuses a manifest the parser would reject, so the release
// tool can't write one.
func TestEncodeRejectsInvalidManifest(test *testing.T) {
	manifest := validManifest()
	manifest.Artifacts = manifest.Artifacts[:4]
	if _, encodeError := manifest.Encode(); !errors.Is(encodeError, ErrManifestInvalid) {
		test.Errorf("Encode() without the hub image = %v, want ErrManifestInvalid", encodeError)
	}
}

// mutated returns the valid manifest's JSON after change has edited its
// decoded form, for building one invalid document per rule.
func mutated(test *testing.T, change func(document map[string]any, artifacts []any)) []byte {
	test.Helper()
	var document map[string]any
	if decodeError := json.Unmarshal(validManifestFile(test), &document); decodeError != nil {
		test.Fatalf("decoding the valid manifest: %v", decodeError)
	}
	change(document, document["artifacts"].([]any))
	encoded, encodeError := json.Marshal(document)
	if encodeError != nil {
		test.Fatalf("encoding the changed manifest: %v", encodeError)
	}
	return encoded
}

// setArtifactField returns a change that sets one field of one artifact.
func setArtifactField(artifactIndex int, name string, value any) func(map[string]any, []any) {
	return func(_ map[string]any, artifacts []any) {
		artifacts[artifactIndex].(map[string]any)[name] = value
	}
}

// removeArtifactField returns a change that deletes one field of one artifact.
func removeArtifactField(artifactIndex int, name string) func(map[string]any, []any) {
	return func(_ map[string]any, artifacts []any) {
		delete(artifacts[artifactIndex].(map[string]any), name)
	}
}

// Indexes into validManifest's artifacts.
const (
	linuxBinaryIndex = 0
	agentImageIndex  = 3
	hubImageIndex    = 4
)

// AC-3: every way a manifest can be malformed is rejected, each for its own
// reason.
func TestParseManifestRejects(test *testing.T) {
	longFileName := strings.Repeat("a", 129)
	cases := []struct {
		name       string
		change     func(document map[string]any, artifacts []any)
		wantReason string
	}{
		// An unknown format major.
		{"format major 2", func(document map[string]any, _ []any) { document["formatVersion"] = 2 }, "format version 2 is not supported"},
		{"format major 0", func(document map[string]any, _ []any) { document["formatVersion"] = 0 }, "format version 0 is not supported"},
		{"format major as text", func(document map[string]any, _ []any) { document["formatVersion"] = "1" }, "formatVersion must be an integer"},
		{"format major as fraction", func(document map[string]any, _ []any) { document["formatVersion"] = 1.5 }, "formatVersion must be an integer"},
		{"format major null", func(document map[string]any, _ []any) { document["formatVersion"] = nil }, "formatVersion must be an integer"},
		{"format major missing", func(document map[string]any, _ []any) { delete(document, "formatVersion") }, "formatVersion is missing"},

		// A malformed version.
		{"version with v", func(document map[string]any, _ []any) { document["version"] = "v0.3.0" }, "version:"},
		{"version with build metadata", func(document map[string]any, _ []any) { document["version"] = "0.3.0+build.5" }, "version:"},
		{"version with two parts", func(document map[string]any, _ []any) { document["version"] = "0.3" }, "version:"},
		{"version as number", func(document map[string]any, _ []any) { document["version"] = 3 }, "version must be a string"},
		{"version missing", func(document map[string]any, _ []any) { delete(document, "version") }, "version is missing"},

		// A malformed hash.
		{"hash in upper case", setArtifactField(linuxBinaryIndex, "sha256", strings.ToUpper(repeatedDigit('a'))), "sha256 is malformed"},
		{"hash too short", setArtifactField(linuxBinaryIndex, "sha256", repeatedDigit('a')[:63]), "sha256 is malformed"},
		{"hash too long", setArtifactField(linuxBinaryIndex, "sha256", repeatedDigit('a')+"a"), "sha256 is malformed"},
		{"hash not hex", setArtifactField(linuxBinaryIndex, "sha256", repeatedDigit('g')), "sha256 is malformed"},
		{"hash as number", setArtifactField(linuxBinaryIndex, "sha256", 5), "sha256 must be a string"},
		{"hash missing", removeArtifactField(linuxBinaryIndex, "sha256"), "sha256 is missing"},

		// A malformed digest.
		{"digest without algorithm", setArtifactField(hubImageIndex, "digest", repeatedDigit('e')), "digest is malformed"},
		{"digest with another algorithm", setArtifactField(hubImageIndex, "digest", "sha512:"+repeatedDigit('e')), "digest is malformed"},
		{"digest in upper case", setArtifactField(hubImageIndex, "digest", "sha256:"+strings.ToUpper(repeatedDigit('e'))), "digest is malformed"},
		{"digest too short", setArtifactField(hubImageIndex, "digest", "sha256:"+repeatedDigit('e')[:63]), "digest is malformed"},
		{"digest missing", removeArtifactField(agentImageIndex, "digest"), "digest is missing"},

		// A malformed file name.
		{"file name with a folder", setArtifactField(linuxBinaryIndex, "fileName", "folder/elohim-agent"), "fileName is malformed"},
		{"file name climbing out", setArtifactField(linuxBinaryIndex, "fileName", "../elohim-agent"), "fileName is malformed"},
		{"file name with a leading dot", setArtifactField(linuxBinaryIndex, "fileName", ".elohim-agent"), "fileName is malformed"},
		{"file name in upper case", setArtifactField(linuxBinaryIndex, "fileName", "Elohim-Agent"), "fileName is malformed"},
		{"file name with a space", setArtifactField(linuxBinaryIndex, "fileName", "elohim agent"), "fileName is malformed"},
		{"file name over 128 characters", setArtifactField(linuxBinaryIndex, "fileName", longFileName), "fileName is malformed"},
		{"file name empty", setArtifactField(linuxBinaryIndex, "fileName", ""), "fileName is malformed"},
		{"file name missing", removeArtifactField(linuxBinaryIndex, "fileName"), "fileName is missing"},

		// A malformed OS or architecture.
		{"OS in upper case", setArtifactField(linuxBinaryIndex, "os", "Linux"), "os is malformed"},
		{"OS with a slash", setArtifactField(linuxBinaryIndex, "os", "linux/amd64"), "os is malformed"},
		{"OS empty", setArtifactField(linuxBinaryIndex, "os", ""), "os is malformed"},
		{"OS missing", removeArtifactField(linuxBinaryIndex, "os"), "os is missing"},
		{"architecture with a dash", setArtifactField(linuxBinaryIndex, "architecture", "x86-64"), "architecture is malformed"},
		{"architecture as number", setArtifactField(linuxBinaryIndex, "architecture", 64), "architecture must be a string"},
		{"architecture missing", removeArtifactField(linuxBinaryIndex, "architecture"), "architecture is missing"},

		// A malformed component, kind or protocol major.
		{"component in upper case", setArtifactField(hubImageIndex, "component", "Hub"), "component is malformed"},
		{"component missing", removeArtifactField(hubImageIndex, "component"), "component is missing"},
		{"kind with a space", setArtifactField(hubImageIndex, "kind", "oci image"), "kind is malformed"},
		{"kind missing", removeArtifactField(hubImageIndex, "kind"), "kind is missing"},
		{"agent without protocol major", removeArtifactField(agentImageIndex, "agentProtocolMajor"), "an agent entry needs agentProtocolMajor"},
		{"hub with protocol major", setArtifactField(hubImageIndex, "agentProtocolMajor", 1), "a hub entry has no agentProtocolMajor"},
		{"protocol major zero", setArtifactField(agentImageIndex, "agentProtocolMajor", 0), "agentProtocolMajor must be at least 1"},
		{"protocol major as text", setArtifactField(agentImageIndex, "agentProtocolMajor", "1"), "agentProtocolMajor must be an integer"},

		// The artifact list itself.
		{"artifacts missing", func(document map[string]any, _ []any) { delete(document, "artifacts") }, "artifacts is missing"},
		{"artifacts as object", func(document map[string]any, _ []any) { document["artifacts"] = map[string]any{} }, "artifacts must be an array"},
		{"artifact null", func(_ map[string]any, artifacts []any) { artifacts[hubImageIndex] = nil }, "it must be a JSON object"},
		{"artifact as text", func(_ map[string]any, artifacts []any) { artifacts[hubImageIndex] = "hub" }, "artifacts must be an array"},

		// A duplicated entry: the same binary platform or the same image,
		// even with different contents.
		{"binary duplicated", func(document map[string]any, artifacts []any) {
			document["artifacts"] = append(artifacts, map[string]any{
				"component": "agent", "kind": "binary", "os": "linux", "architecture": "amd64",
				"fileName": "another-name", "sha256": repeatedDigit('f'), "agentProtocolMajor": 1,
			})
		}, "duplicates an earlier entry (agent binary linux/amd64)"},
		{"image duplicated", func(document map[string]any, artifacts []any) {
			document["artifacts"] = append(artifacts, map[string]any{
				"component": "hub", "kind": "image", "digest": "sha256:" + repeatedDigit('f'),
			})
		}, "duplicates an earlier entry (hub image)"},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			_, parseError := ParseManifest(mutated(test, testCase.change))
			if !errors.Is(parseError, ErrManifestInvalid) || !strings.Contains(parseError.Error(), testCase.wantReason) {
				test.Errorf("ParseManifest() = %v, want ErrManifestInvalid mentioning %q", parseError, testCase.wantReason)
			}
		})
	}
}

// AC-3: each of the five required entries is required.
func TestParseManifestRejectsMissingRequiredEntry(test *testing.T) {
	wantReasons := []string{
		"the required entry is missing: agent binary linux/amd64",
		"the required entry is missing: agent binary linux/arm64",
		"the required entry is missing: agent binary windows/amd64",
		"the required entry is missing: agent image",
		"the required entry is missing: hub image",
	}
	for removedIndex, wantReason := range wantReasons {
		document := mutated(test, func(document map[string]any, artifacts []any) {
			kept := make([]any, 0, len(artifacts)-1)
			kept = append(kept, artifacts[:removedIndex]...)
			document["artifacts"] = append(kept, artifacts[removedIndex+1:]...)
		})
		_, parseError := ParseManifest(document)
		if !errors.Is(parseError, ErrManifestInvalid) || !strings.Contains(parseError.Error(), wantReason) {
			test.Errorf("ParseManifest() without entry %d = %v, want %q", removedIndex, parseError, wantReason)
		}
	}
}

// AC-3: documents that aren't one JSON object with unique names are rejected.
func TestParseManifestRejectsMalformedJSON(test *testing.T) {
	valid := string(validManifestFile(test))
	cases := []struct {
		name       string
		document   string
		wantReason string
	}{
		{"empty", ``, "decoding JSON"},
		{"array", `[]`, "decoding JSON"},
		{"null", `null`, "it must be a JSON object"},
		{"truncated", valid[:len(valid)/2], "decoding JSON"},
		{"trailing value", valid + `{}`, "decoding JSON"},
		{"top-level name twice", strings.Replace(valid, `"version": "0.3.0"`, `"version": "0.3.0", "version": "0.3.0"`, 1), "appears twice"},
		{"artifact name twice", strings.Replace(valid, `"kind": "image"`, `"kind": "image", "kind": "image"`, 1), "appears twice"},
		{"escaped name twice", strings.Replace(valid, `"version": "0.3.0"`, `"version": "0.3.0", "\u0076ersion": "0.3.0"`, 1), "appears twice"},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			_, parseError := ParseManifest([]byte(testCase.document))
			if !errors.Is(parseError, ErrManifestInvalid) || !strings.Contains(parseError.Error(), testCase.wantReason) {
				test.Errorf("ParseManifest() = %v, want ErrManifestInvalid mentioning %q", parseError, testCase.wantReason)
			}
		})
	}
}

// AC-3: a manifest over 1 MiB is rejected, and one of exactly 1 MiB isn't.
func TestParseManifestSizeCap(test *testing.T) {
	valid := validManifestFile(test)
	// Trailing white space keeps the document valid JSON at any size.
	atCap := slices.Concat(valid, bytes.Repeat([]byte(" "), MaximumManifestSize-len(valid)))
	if _, parseError := ParseManifest(atCap); parseError != nil {
		test.Errorf("ParseManifest(1 MiB) = %v, want it accepted", parseError)
	}
	overCap := slices.Concat(atCap, []byte(" "))
	if _, parseError := ParseManifest(overCap); !errors.Is(parseError, ErrManifestTooLarge) {
		test.Errorf("ParseManifest(1 MiB + 1) = %v, want ErrManifestTooLarge", parseError)
	}
}

// AC-3: what a later release adds within format 1 doesn't stop this build
// reading the manifest. Unknown fields are ignored; entries of an unknown
// component, kind or platform are kept for consumers to skip.
func TestParseManifestForwardCompatibility(test *testing.T) {
	document := mutated(test, func(document map[string]any, artifacts []any) {
		document["releaseNotes"] = map[string]any{"url": "https://example.test/notes"}
		// A name differing only in case is another, unknown field.
		document["Version"] = "9.9.9"
		artifacts[linuxBinaryIndex].(map[string]any)["sizeBytes"] = 12345678
		document["artifacts"] = append(artifacts,
			map[string]any{"component": "cli", "kind": "binary", "os": "darwin", "architecture": "arm64", "fileName": "elohim-darwin-arm64", "sha256": repeatedDigit('1')},
			map[string]any{"component": "agent", "kind": "binary", "os": "freebsd", "architecture": "amd64", "fileName": "elohim-agent-freebsd-amd64", "sha256": repeatedDigit('2'), "agentProtocolMajor": 2},
			map[string]any{"component": "hub", "kind": "provenance", "statement": "unknown to this build"},
		)
	})
	manifest, parseError := ParseManifest(document)
	if parseError != nil {
		test.Fatalf("ParseManifest() = %v, want a newer manifest accepted", parseError)
	}
	if manifest.Version != "0.3.0" {
		test.Errorf("Version = %q, want 0.3.0", manifest.Version)
	}
	want := slices.Concat(validManifest().Artifacts, []Artifact{
		{Component: "cli", Kind: KindBinary, OS: "darwin", Architecture: "arm64", FileName: "elohim-darwin-arm64", SHA256: repeatedDigit('1')},
		{Component: ComponentAgent, Kind: KindBinary, OS: "freebsd", Architecture: "amd64", FileName: "elohim-agent-freebsd-amd64", SHA256: repeatedDigit('2'), AgentProtocolMajor: 2},
		{Component: ComponentHub, Kind: "provenance"},
	})
	if !reflect.DeepEqual(manifest.Artifacts, want) {
		test.Errorf("Artifacts = %+v, want %+v", manifest.Artifacts, want)
	}
}

// AC-3: a field that belongs to the other known kind is ignored like an
// unknown field, whatever it holds, so a later release can add one.
func TestParseManifestIgnoresFieldsOfTheOtherKind(test *testing.T) {
	document := mutated(test, func(_ map[string]any, artifacts []any) {
		binary := artifacts[linuxBinaryIndex].(map[string]any)
		binary["digest"] = "sha256:" + repeatedDigit('9')
		agentImage := artifacts[agentImageIndex].(map[string]any)
		agentImage["sha256"] = repeatedDigit('9')
		agentImage["os"] = "linux"
		hubImage := artifacts[hubImageIndex].(map[string]any)
		hubImage["architecture"] = "Not A Platform"
		hubImage["fileName"] = 5
	})
	manifest, parseError := ParseManifest(document)
	if parseError != nil {
		test.Fatalf("ParseManifest() = %v, want fields of the other kind ignored", parseError)
	}
	if !reflect.DeepEqual(manifest, validManifest()) {
		test.Errorf("ParseManifest() = %+v, want the ignored fields left empty: %+v", manifest, validManifest())
	}
}

// AC-3: an entry of an unknown kind has only its component and kind checked.
// Its other fields aren't interpreted, even under names this build knows, and
// two such entries are never duplicates.
func TestParseManifestUnknownKind(test *testing.T) {
	document := mutated(test, func(document map[string]any, artifacts []any) {
		document["artifacts"] = append(artifacts,
			map[string]any{"component": "hub", "kind": "provenance", "digest": "sha512:" + repeatedDigit('7')},
			map[string]any{"component": "hub", "kind": "provenance", "digest": "sha512:" + repeatedDigit('8')},
			map[string]any{"component": "agent", "kind": "provenance", "os": 5, "agentProtocolMajor": "two"},
		)
	})
	manifest, parseError := ParseManifest(document)
	if parseError != nil {
		test.Fatalf("ParseManifest() = %v, want entries of an unknown kind accepted", parseError)
	}
	want := slices.Concat(validManifest().Artifacts, []Artifact{
		{Component: ComponentHub, Kind: "provenance"},
		{Component: ComponentHub, Kind: "provenance"},
		{Component: ComponentAgent, Kind: "provenance"},
	})
	if !reflect.DeepEqual(manifest.Artifacts, want) {
		test.Errorf("Artifacts = %+v, want %+v", manifest.Artifacts, want)
	}

	// The component and kind themselves are still checked.
	malformed := mutated(test, func(document map[string]any, artifacts []any) {
		document["artifacts"] = append(artifacts, map[string]any{"component": "Hub", "kind": "provenance"})
	})
	if _, malformedError := ParseManifest(malformed); !errors.Is(malformedError, ErrManifestInvalid) {
		test.Errorf("ParseManifest(unknown kind, malformed component) = %v, want ErrManifestInvalid", malformedError)
	}
}
