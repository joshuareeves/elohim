package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// releasedImageLine is the image's line in the compose file of a version, whose spaces
// belong to it.
func releasedImageLine(releaseVersion string) string {
	return fmt.Sprintf(`    image: "ghcr.io/some-owner/elohim-hub:v%s@%s"`, releaseVersion, hubImageDigest)
}

func releasedComposeFile(releaseVersion string) string {
	return fmt.Sprintf("services:\n  elohim-hub:\n    # image: the one below\n%s\n    restart: \"unless-stopped\"\n", releasedImageLine(releaseVersion))
}

// runPageCommand runs the command for a repository whose owner has capitals.
func runPageCommand(test *testing.T, releaseVersion, changeList, composeFile, outputPath string) error {
	test.Helper()
	return run([]string{
		"page",
		"--version", releaseVersion,
		"--server", "https://github.com",
		"--repository", "Some-Owner/elohim",
		"--registry", "ghcr.io",
		"--change-list", writeFile(test, "CHANGELOG.md", changeList),
		"--compose", writeFile(test, "compose.yaml", composeFile),
		"--output", outputPath,
	}, io.Discard, io.Discard)
}

// releasePageOf returns the text that the command writes.
func releasePageOf(test *testing.T, releaseVersion, changeList string) string {
	test.Helper()
	outputPath := filepath.Join(test.TempDir(), "page.md")
	if runError := runPageCommand(test, releaseVersion, changeList, releasedComposeFile(releaseVersion), outputPath); runError != nil {
		test.Fatalf("run() = %v", runError)
	}
	return readFile(test, outputPath)
}

const pageChangeList = `# Changelog

## 0.3.0

The release.

### Before you update

Stop the hub.

## 0.3.0-beta.1

The pre-release.
`

// Spec m2/release-workflow, AC-8: the whole page of a pre-release without a step by hand, and
// of a release with one.
func TestPageCommand(test *testing.T) {
	const wantEnding = "## The line for `compose.yaml`\n\n" +
		"The `compose.yaml` on this page has this line already. A hub that you have gets it with an update: " +
		"[Updating the hub](https://github.com/Some-Owner/elohim/blob/v%[1]s/docs/updating-the-hub.md) says how, and what to do with the old line.\n\n" +
		"```yaml\n%[2]s\n```\n\n" +
		"## How to\n\n" +
		"- [Install the hub](https://github.com/Some-Owner/elohim/blob/v%[1]s/docs/installing-the-hub.md)\n" +
		"- [Update the hub, or go back to the version before](https://github.com/Some-Owner/elohim/blob/v%[1]s/docs/updating-the-hub.md)\n" +
		"- [Back up the hub, or restore it](https://github.com/Some-Owner/elohim/blob/v%[1]s/docs/backing-up-the-hub.md)\n" +
		"- [Get back in without your password or your phone](https://github.com/Some-Owner/elohim/blob/v%[1]s/docs/getting-back-in.md)\n" +
		"- [Update the agents](https://github.com/Some-Owner/elohim/blob/v%[1]s/docs/updating-agents.md)\n"
	for releaseVersion, wantBeginning := range map[string]string{
		"0.3.0-beta.1": "> [!WARNING]\n> **This is a pre-release, for trials only.** Its data may not carry over to the release.\n\n" +
			"## What's new\n\nThe pre-release.\n\n",
		"0.3.0": "## Before you update\n\nStop the hub.\n\n## What's new\n\nThe release.\n\n",
	} {
		want := wantBeginning + fmt.Sprintf(wantEnding, releaseVersion, releasedImageLine(releaseVersion))
		if page := releasePageOf(test, releaseVersion, pageChangeList); page != want {
			test.Errorf("the page of %s is\n%s\nwant\n%s", releaseVersion, page, want)
		}
	}
	// What the links lead to.
	for _, document := range []string{"installing-the-hub.md", "updating-the-hub.md", "backing-up-the-hub.md", "getting-back-in.md", "updating-agents.md"} {
		if _, inspectError := os.Stat(filepath.Join("../../docs", document)); inspectError != nil {
			test.Error(inspectError)
		}
	}
}

// Spec m2/release-workflow, AC-8: whatever the change list has goes onto the page as it is.
func TestPageCommandLeavesTheTextAsItIs(test *testing.T) {
	folder := test.TempDir()
	hostileText := strings.Join([]string{
		fmt.Sprintf("$(touch %[1]s/ran) `touch %[1]s/ran` ; touch %[1]s/ran", folder),
		"${{ secrets.MINISIGN_PASSWORD }} $HOME \\1 & %s %[1]d {{.Version}}",
		"<version> <digest> <owner> 0.3.0",
		`<script>alert("1")</script> <!-- a comment --> <img src=x onerror=alert(1)> &amp;`,
		"    image: \"ghcr.io/other/elohim-hub:v0.3.0\"",
		"::set-output name=x::y",
		"EOF",
	}, "\n")
	page := releasePageOf(test, "0.3.0", fmt.Sprintf("## 0.3.0\n\n%[1]s\n\n### Before you update\n\n%[1]s\n", hostileText))
	for _, want := range []string{"## Before you update\n\n" + hostileText + "\n\n## What's new\n\n" + hostileText + "\n\n## The line", releasedImageLine("0.3.0")} {
		if strings.Count(page, want) != 1 {
			test.Errorf("the page doesn't have this once:\n%s\nIt is\n%s", want, page)
		}
	}
	if files, listError := os.ReadDir(folder); listError != nil || len(files) > 0 {
		test.Errorf("the text ran as a command: %v (%v)", files, listError)
	}
}

// Spec m2/release-workflow, AC-8: no page is written without a text for the version, or with
// another image than its own.
func TestPageCommandRejects(test *testing.T) {
	composeFile := releasedComposeFile("0.3.0")
	for _, testCase := range []struct{ name, releaseVersion, composeFile, wantReason string }{
		{"no text for the version", "0.4.0", releasedComposeFile("0.4.0"), "has no section for the version 0.4.0"},
		{"another version's image", "0.3.0", releasedComposeFile("0.3.0-beta.1"), "want one line with"},
		{"another owner's image", "0.3.0", strings.ReplaceAll(composeFile, "some-owner", "other"), "want one line with"},
		{"a prefix before the registry", "0.3.0", strings.ReplaceAll(composeFile, "ghcr.io/", "mirror.example/ghcr.io/"), "want one line with"},
		{"a digest that is too short", "0.3.0", strings.ReplaceAll(composeFile, hubImageDigest, hubImageDigest[:len(hubImageDigest)-1]), "want one line with"},
		{"more after the digest", "0.3.0", strings.ReplaceAll(composeFile, hubImageDigest, hubImageDigest+"2"), "want one line with"},
		{"two images", "0.3.0", composeFile + composeFile, "want one line with"},
		{"no image", "0.3.0", "services: {}\n", "want one line with"},
		{"an image to fill in", "0.3.0", readFile(test, composeTemplatePath), "want one line with"},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			outputPath := filepath.Join(test.TempDir(), "page.md")
			runError := runPageCommand(test, testCase.releaseVersion, pageChangeList, testCase.composeFile, outputPath)
			checkRefusal(test, runError, testCase.wantReason, outputPath)
		})
	}
}
