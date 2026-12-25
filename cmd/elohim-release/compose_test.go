package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"elohim/internal/shared/release/releasetest"
)

const composeTemplatePath = "../../deploy/compose.yaml"

// writeFile writes a file of the test's own, and returns its path.
func writeFile(test *testing.T, name, content string) string {
	test.Helper()
	path := filepath.Join(test.TempDir(), name)
	if writeError := os.WriteFile(path, []byte(content), 0o600); writeError != nil {
		test.Fatal(writeError)
	}
	return path
}

func readFile(test *testing.T, path string) string {
	test.Helper()
	content, readError := os.ReadFile(filepath.Clean(path))
	if readError != nil {
		test.Fatal(readError)
	}
	return string(content)
}

// Spec m2/release-workflow, AC-9: the published compose file is the one in deploy, with the
// image's owner, version and digest filled in and nothing else changed.
func TestComposeCommand(test *testing.T) {
	outputPath := filepath.Join(test.TempDir(), "compose.yaml")
	if runError := run([]string{
		"compose",
		"--template", composeTemplatePath,
		"--hub-image", "ghcr.io/some-owner/elohim-hub",
		"--manifest", writeFile(test, "manifest.json", string(releasetest.Manifest(test, "0.3.0"))),
		"--output", outputPath,
	}, io.Discard, io.Discard); runError != nil {
		test.Fatalf("run() = %v", runError)
	}

	templateLines, lines := strings.Split(readFile(test, composeTemplatePath), "\n"), strings.Split(readFile(test, outputPath), "\n")
	if len(lines) != len(templateLines) {
		test.Fatalf("the compose file has %d lines, want %d", len(lines), len(templateLines))
	}
	// The digest is the one that releasetest gives the hub's image.
	wantChanges := []string{`    image: "ghcr.io/some-owner/elohim-hub:v0.3.0@sha256:` + strings.Repeat("e", 64) + `"`}
	var changedLines []string
	for lineIndex, line := range lines {
		if line != templateLines[lineIndex] {
			changedLines = append(changedLines, line)
		}
	}
	if strings.Join(changedLines, "\n") != strings.Join(wantChanges, "\n") {
		test.Errorf("the changed lines are %q, want %q", changedLines, wantChanges)
	}
}

// Spec m2/release-workflow, AC-9: with a placeholder that is missing, there twice or unknown,
// no compose file is written.
func TestComposeCommandRejects(test *testing.T) {
	template := readFile(test, composeTemplatePath)
	const hubImage = "ghcr.io/some-owner/elohim-hub"
	manifest := string(releasetest.Manifest(test, "0.3.0"))
	for _, testCase := range []struct{ name, template, hubImage, manifest, wantReason string }{
		{"no owner", strings.ReplaceAll(template, "<owner>", "owner"), hubImage, manifest, "want once"},
		{"no version", strings.ReplaceAll(template, "<version>", "0.3.0"), hubImage, manifest, `"<version>" 0 times`},
		{"no digest", strings.ReplaceAll(template, "@<digest>", ""), hubImage, manifest, `"<digest>" 0 times`},
		{"two versions", template + "# <version>\n", hubImage, manifest, `"<version>" 2 times`},
		{"an unknown placeholder", template + "# <folder>\n", hubImage, manifest, `the placeholder "<folder>"`},
		{"an image with a tag", template, hubImage + ":latest", manifest, "isn't the name of an image"},
		{"an image that ends the line", template, hubImage + "\"\n    privileged: true", manifest, "isn't the name of an image"},
		{"a manifest that isn't one", template, hubImage, "{}", "the release manifest is invalid"},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			outputPath := filepath.Join(test.TempDir(), "compose.yaml")
			runError := run([]string{
				"compose",
				"--template", writeFile(test, "template.yaml", testCase.template),
				"--hub-image", testCase.hubImage,
				"--manifest", writeFile(test, "manifest.json", testCase.manifest),
				"--output", outputPath,
			}, io.Discard, io.Discard)
			checkRefusal(test, runError, testCase.wantReason, outputPath)
		})
	}
}
