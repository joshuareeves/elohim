package main

import (
	"errors"
	"fmt"
	"strings"

	"elohim/internal/shared/version"
)

const (
	versionHeadingMark = "##"
	partHeadingMark    = "### "
	// beforeUpdateHeading begins the one part that a version's text can have.
	beforeUpdateHeading = "### Before you update"
)

// errNoSection reports that the change list says nothing about a version.
var errNoSection = errors.New("the change list has no section for the version")

// changes are what the change list says about one version, as it's written
// there.
type changes struct {
	whatIsNew string
	// beforeUpdate is what an update to the version needs by hand, or "" if it
	// needs nothing.
	beforeUpdate string
}

// readChanges returns the text for releaseVersion from the change list
// (CHANGELOG.md, which describes its form). It returns errNoSection if there is
// none, and another error if there are two or one is empty.
//
// It is strict about headings, so that a mistyped one can't put a text on the
// page of another version: a line that begins with "##" has to name a version,
// also in a block of code.
func readChanges(changeList, releaseVersion string) (changes, error) {
	var whatIsNew, beforeUpdate strings.Builder
	isFound, isInSection, isInPart := false, false, false
	for line := range strings.Lines(changeList) {
		trimmedLine := strings.TrimSpace(line)
		if strings.HasPrefix(trimmedLine, versionHeadingMark) && !strings.HasPrefix(trimmedLine, versionHeadingMark+"#") {
			headingVersion, _ := strings.CutPrefix(trimmedLine, versionHeadingMark+" ")
			if version.ValidateRelease(headingVersion) != nil {
				return changes{}, fmt.Errorf("the change list has the heading %q; one with %s has only a version, such as %s 0.3.0", trimmedLine, versionHeadingMark, versionHeadingMark)
			}
			isInSection = headingVersion == releaseVersion
			if isInSection && isFound {
				return changes{}, fmt.Errorf("the change list has two sections for the version %s", releaseVersion)
			}
			isFound = isFound || isInSection
			continue
		}
		switch {
		case !isInSection:
		case isInPart && strings.HasPrefix(trimmedLine, partHeadingMark):
			return changes{}, fmt.Errorf("the change list's section for %s has the heading %q after %q, which has to be its last part", releaseVersion, trimmedLine, beforeUpdateHeading)
		case trimmedLine == beforeUpdateHeading:
			isInPart = true
		case isInPart:
			beforeUpdate.WriteString(line)
		default:
			whatIsNew.WriteString(line)
		}
	}

	if !isFound {
		return changes{}, fmt.Errorf("%w %s", errNoSection, releaseVersion)
	}
	if strings.TrimSpace(whatIsNew.String()) == "" {
		return changes{}, fmt.Errorf("the change list doesn't say what is new in %s", releaseVersion)
	}
	if isInPart && strings.TrimSpace(beforeUpdate.String()) == "" {
		return changes{}, fmt.Errorf("the change list has nothing below %q for %s", beforeUpdateHeading, releaseVersion)
	}
	return changes{whatIsNew: strings.Trim(whatIsNew.String(), "\n"), beforeUpdate: strings.Trim(beforeUpdate.String(), "\n")}, nil
}
