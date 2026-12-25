package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"elohim/internal/shared/distribution"
	"elohim/internal/shared/release"
)

// placeholderPattern finds what is still to be filled in, in the form that the
// compose file has for it.
var placeholderPattern = regexp.MustCompile(`<[^<>\n]*>`)

// runCompose writes the compose file that users run the hub with: the one in
// deploy, with the hub's image filled in. It takes the version and the digest
// from the manifest, so that the two can't name different images.
func runCompose(arguments []string, usageOutput io.Writer) error {
	flags := newFlags("compose", usageOutput)
	templatePath := flags.String("template", "", "the compose file with placeholders, deploy/compose.yaml")
	hubImage := flags.String("hub-image", "", "the hub's image without tag and digest, e.g. ghcr.io/owner/elohim-hub")
	manifestPath := flags.String("manifest", "", "the release's manifest")
	outputPath := flags.String("output", "", "file to write the compose file to")
	if parseError := parseFlags(flags, arguments); parseError != nil {
		return parseError
	}

	template, templateError := os.ReadFile(filepath.Clean(*templatePath))
	if templateError != nil {
		return fmt.Errorf("reading the compose file: %w", templateError)
	}
	encodedManifest, manifestError := os.ReadFile(filepath.Clean(*manifestPath))
	if manifestError != nil {
		return fmt.Errorf("reading the manifest: %w", manifestError)
	}
	manifest, manifestError := release.ParseManifest(encodedManifest)
	if manifestError != nil {
		return manifestError
	}
	composeFile, fillError := fillInComposeFile(string(template), *hubImage, manifest)
	if fillError != nil {
		return fillError
	}
	return writeText(*outputPath, composeFile)
}

// fillInComposeFile returns template with the hub's image of the manifest's
// release. Each placeholder has to be there once, and no other may be.
func fillInComposeFile(template, hubImage string, manifest release.Manifest) (string, error) {
	// The rules for the name are the same for every image.
	if !distribution.IsAgentImageRepository(hubImage) {
		return "", fmt.Errorf("%q isn't the name of an image with its registry, and without tag and digest", hubImage)
	}
	var digest string
	for _, artifact := range manifest.Artifacts {
		// A manifest always has this one, and only once.
		if artifact.Component == release.ComponentHub && artifact.Kind == release.KindImage {
			digest = artifact.Digest
		}
	}
	filledIn := template
	for _, replacement := range []struct{ placeholder, value string }{
		{"ghcr.io/<owner>/elohim-hub", hubImage},
		{"<version>", manifest.Version},
		{"<digest>", digest},
	} {
		if count := strings.Count(filledIn, replacement.placeholder); count != 1 {
			return "", fmt.Errorf("the compose file has %q %d times, want once", replacement.placeholder, count)
		}
		filledIn = strings.Replace(filledIn, replacement.placeholder, replacement.value, 1)
	}
	if leftOver := placeholderPattern.FindString(filledIn); leftOver != "" {
		return "", fmt.Errorf("the compose file has the placeholder %q, which nothing fills in", leftOver)
	}
	return filledIn, nil
}
