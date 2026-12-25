package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"elohim/internal/shared/release"
	"elohim/internal/shared/version"
)

// runCheck fails unless a release can be built from the tag: it's a version,
// the change list has text for it, and this source code trusts a key, without
// which no hub would accept the release. Whether the tag's commit is on main is
// for the workflow to check, with git.
func runCheck(arguments []string, usageOutput io.Writer) error {
	flags := newFlags("check", usageOutput)
	tag := flags.String("tag", "", "the release's tag, e.g. v0.3.0")
	changeListPath := flags.String("change-list", "", "the change list, CHANGELOG.md")
	if parseError := parseFlags(flags, arguments); parseError != nil {
		return parseError
	}

	releaseVersion, hasPrefix := strings.CutPrefix(*tag, "v")
	if !hasPrefix {
		return fmt.Errorf("the tag %.80q doesn't begin with v, as in v0.3.0", *tag)
	}
	if versionError := version.ValidateRelease(releaseVersion); versionError != nil {
		return fmt.Errorf("the tag %.80q isn't v and a version: %w", *tag, versionError)
	}
	changeList, readError := os.ReadFile(filepath.Clean(*changeListPath))
	if readError != nil {
		return fmt.Errorf("reading the change list: %w", readError)
	}
	if _, changesError := readChanges(string(changeList), releaseVersion); changesError != nil {
		return changesError
	}
	trustedKeys, keysError := release.EmbeddedTrustedKeys()
	if keysError != nil {
		return keysError
	}
	if len(trustedKeys) == 0 {
		return errors.New("trusted-keys.json lists no key, so no hub and no agent would accept this release")
	}
	return nil
}
