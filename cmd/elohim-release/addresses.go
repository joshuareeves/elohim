package main

import (
	"fmt"
	"io"
	"regexp"
	"strings"

	"elohim/internal/shared/distribution"
	"elohim/internal/shared/version"
)

// repositoryPattern is a repository of GitHub's, with its owner. Neither part
// can be "." or "..", which would lead to another address.
var repositoryPattern = regexp.MustCompile(`^[A-Za-z0-9-]+/\.?[A-Za-z0-9_-][A-Za-z0-9._-]*$`)

// addresses are where the parts of a release are published.
type addresses struct {
	// repositoryURL is the repository's page.
	repositoryURL string
	// releaseFilesURL and agentImage are what a hub has built in as the
	// defaults of its settings.
	releaseFilesURL string
	agentImage      string
	hubImage        string
}

// makeAddresses returns the addresses of the releases of a repository
// ("owner/name") on server ("https://github.com"), with their images in
// registry ("ghcr.io"). Each is one that a hub accepts in its settings. So none
// has a character that means something in a command, a Go linker flag or a
// Markdown link.
func makeAddresses(server, repository, registry string) (addresses, error) {
	if !repositoryPattern.MatchString(repository) {
		return addresses{}, fmt.Errorf("the repository %q isn't an owner and a name, such as owner/elohim", repository)
	}
	owner, _, _ := strings.Cut(repository, "/")
	repositoryURL := fmt.Sprintf("%s/%s", server, repository)
	releaseFilesURL, isURL := distribution.NormalizeReleaseFilesURL(fmt.Sprintf("%s/releases/download", repositoryURL))
	if !isURL {
		return addresses{}, fmt.Errorf("the server %q isn't one that a hub fetches releases from, such as https://github.com", server)
	}
	// The name of an image can't have capitals; the owner's can.
	imagePrefix := fmt.Sprintf("%s/%s", registry, strings.ToLower(owner))
	releaseAddresses := addresses{
		repositoryURL:   repositoryURL,
		releaseFilesURL: releaseFilesURL,
		agentImage:      fmt.Sprintf("%s/elohim-agent", imagePrefix),
		hubImage:        fmt.Sprintf("%s/elohim-hub", imagePrefix),
	}
	// The hub's differs only in its last part, which is shorter.
	if !distribution.IsAgentImageRepository(releaseAddresses.agentImage) {
		return addresses{}, fmt.Errorf("%q isn't the name of an image: the registry %q or the owner %q can't be in one", releaseAddresses.agentImage, registry, owner)
	}
	return releaseAddresses, nil
}

// runAddresses checks the values that tools/build-release.sh puts into
// commands, the version among them, and writes the addresses that it needs, one
// per line: that of the release files, the agent's image and the hub's image.
func runAddresses(arguments []string, standardOutput, usageOutput io.Writer) error {
	flags := newFlags("addresses", usageOutput)
	releaseVersion := flags.String("version", "", "release version without the tag's v, e.g. 0.3.0")
	server := flags.String("server", "", "address of the server that has the repository, e.g. https://github.com")
	repository := flags.String("repository", "", "the repository with its owner, e.g. owner/elohim")
	registry := flags.String("registry", "", "host of the image registry, e.g. ghcr.io")
	if parseError := parseFlags(flags, arguments); parseError != nil {
		return parseError
	}
	if versionError := version.ValidateRelease(*releaseVersion); versionError != nil {
		return fmt.Errorf("the version: %w", versionError)
	}
	releaseAddresses, addressesError := makeAddresses(*server, *repository, *registry)
	if addressesError != nil {
		return addressesError
	}
	if _, writeError := fmt.Fprintf(standardOutput, "%s\n%s\n%s\n", releaseAddresses.releaseFilesURL, releaseAddresses.agentImage, releaseAddresses.hubImage); writeError != nil {
		return fmt.Errorf("writing the addresses: %w", writeError)
	}
	return nil
}
