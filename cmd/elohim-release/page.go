package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// imageLinePattern finds the line of a compose file that names the image.
var imageLinePattern = regexp.MustCompile(`(?m)^ +image: .*$`)

// runPage writes the text of the release's page, in Markdown. The image's line
// comes from the finished compose file, so that a user who copies it from the
// page gets the same one.
func runPage(arguments []string, usageOutput io.Writer) error {
	flags := newFlags("page", usageOutput)
	releaseVersion := flags.String("version", "", "release version without the tag's v, e.g. 0.3.0")
	server := flags.String("server", "", "address of the server that has the repository, e.g. https://github.com")
	repository := flags.String("repository", "", "the repository with its owner, e.g. owner/elohim")
	registry := flags.String("registry", "", "host of the image registry, e.g. ghcr.io")
	changeListPath := flags.String("change-list", "", "the change list, CHANGELOG.md")
	composePath := flags.String("compose", "", "the release's compose file, with nothing left to fill in")
	outputPath := flags.String("output", "", "file to write the page's text to")
	if parseError := parseFlags(flags, arguments); parseError != nil {
		return parseError
	}

	releaseAddresses, addressesError := makeAddresses(*server, *repository, *registry)
	if addressesError != nil {
		return addressesError
	}
	changeList, changeListError := os.ReadFile(filepath.Clean(*changeListPath))
	if changeListError != nil {
		return fmt.Errorf("reading the change list: %w", changeListError)
	}
	composeFile, composeError := os.ReadFile(filepath.Clean(*composePath))
	if composeError != nil {
		return fmt.Errorf("reading the compose file: %w", composeError)
	}
	page, pageError := releasePage(*releaseVersion, releaseAddresses, string(changeList), string(composeFile))
	if pageError != nil {
		return pageError
	}
	return writeText(*outputPath, page)
}

// releasePage puts the page together (docs/specs/m2/release-workflow.md, AC 8).
// The change list's text is on it as it's written there. It fails if the
// compose file doesn't have exactly one line for an image, or if that line is
// anything but the version's image at the addresses, in quotes, with a SHA-256
// digest: users paste it, and the release's signature doesn't cover the page.
func releasePage(releaseVersion string, published addresses, changeList, composeFile string) (string, error) {
	// Only versions have a section, so this also checks releaseVersion.
	versionChanges, changesError := readChanges(changeList, releaseVersion)
	if changesError != nil {
		return "", changesError
	}
	imageLines := imageLinePattern.FindAllString(composeFile, -1)
	wantLineStart := fmt.Sprintf(`image: "%s:v%s@sha256:`, published.hubImage, releaseVersion)
	// The whole line, so that nothing before the registry or after the digest gets through.
	wantLinePattern := regexp.MustCompile(fmt.Sprintf(`^ +%s[0-9a-f]{64}"$`, regexp.QuoteMeta(wantLineStart)))
	if len(imageLines) != 1 || !wantLinePattern.MatchString(imageLines[0]) {
		return "", fmt.Errorf(`the compose file has the images %q, want one line with %s<64 hex digits>"`, imageLines, wantLineStart)
	}

	var page strings.Builder
	// The hyphen makes a version a pre-release.
	if strings.Contains(releaseVersion, "-") {
		page.WriteString("> [!WARNING]\n> **This is a pre-release, for trials only.** Its data may not carry over to the release.\n\n")
	}
	if versionChanges.beforeUpdate != "" {
		fmt.Fprintf(&page, "## Before you update\n\n%s\n\n", versionChanges.beforeUpdate)
	}
	fmt.Fprintf(&page, "## What's new\n\n%s\n\n", versionChanges.whatIsNew)
	documentsURL := fmt.Sprintf("%s/blob/v%s/docs", published.repositoryURL, releaseVersion)
	fmt.Fprintf(&page, "## The line for `compose.yaml`\n\nThe `compose.yaml` on this page has this line already. A hub that you have gets it with an update: [Updating the hub](%s/updating-the-hub.md) says how, and what to do with the old line.\n\n```yaml\n%s\n```\n\n", documentsURL, imageLines[0])
	fmt.Fprintf(&page, "## How to\n\n- [Install the hub](%[1]s/installing-the-hub.md)\n- [Update the hub, or go back to the version before](%[1]s/updating-the-hub.md)\n- [Back up the hub, or restore it](%[1]s/backing-up-the-hub.md)\n- [Get back in without your password or your phone](%[1]s/getting-back-in.md)\n- [Update the agents](%[1]s/updating-agents.md)\n", documentsURL)
	return page.String(), nil
}
