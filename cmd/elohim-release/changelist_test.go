package main

import (
	"errors"
	"os"
	"strings"
	"testing"
)

// Spec m2/release-workflow, "Settled before building tasks b and c": each version finds its
// own section, also one that is the beginning of another.
func TestReadChanges(test *testing.T) {
	const changeList = `# Changelog

About the form: a heading such as ` + "`0.1.0`" + `.

## 0.1.0

The release.

### Before you update

Stop the hub:

    docker compose stop

## 0.1.0-alpha.10

The tenth.

## 0.1.0-alpha.1

### Hosts

    indented

- One
- Two
`
	for releaseVersion, want := range map[string]changes{
		"0.1.0":          {whatIsNew: "The release.", beforeUpdate: "Stop the hub:\n\n    docker compose stop"},
		"0.1.0-alpha.10": {whatIsNew: "The tenth."},
		"0.1.0-alpha.1":  {whatIsNew: "### Hosts\n\n    indented\n\n- One\n- Two"},
	} {
		if versionChanges, changesError := readChanges(changeList, releaseVersion); changesError != nil || versionChanges != want {
			test.Errorf("readChanges(%s) = %+v, %v, want %+v", releaseVersion, versionChanges, changesError, want)
		}
	}
	for _, releaseVersion := range []string{"0.1", "0.1.0-alpha", "0.1.0-alpha.2", "1.0.0", ""} {
		if versionChanges, changesError := readChanges(changeList, releaseVersion); !errors.Is(changesError, errNoSection) {
			test.Errorf("readChanges(%q) = %+v, %v, want errNoSection", releaseVersion, versionChanges, changesError)
		}
	}
}

// The same ruling: a section that is empty or there twice is an error, and so is a heading
// that could put a text on another version's page.
func TestReadChangesRejects(test *testing.T) {
	const partHeading = "### Before you update\n"
	for _, testCase := range []struct{ name, changeList, wantReason string }{
		{"no section at all", "# Changelog\n", "has no section for the version 0.3.0"},
		{"an empty section", "## 0.3.0\n\n \n## 0.2.0\n\nText\n", "doesn't say what is new in 0.3.0"},
		{"an empty section at the end", "## 0.3.0", "doesn't say what is new in 0.3.0"},
		{"two sections", "## 0.3.0\n\nText\n\n## 0.2.0\n\nText\n\n## 0.3.0\n\nText\n", "two sections for the version 0.3.0"},
		{"two sections in a row", "## 0.3.0\n## 0.3.0\n\nText\n", "two sections for the version 0.3.0"},
		{"only a step by hand", "## 0.3.0\n\n" + partHeading + "\nText\n", "doesn't say what is new in 0.3.0"},
		{"an empty step by hand", "## 0.3.0\n\nText\n\n" + partHeading + "\n\n## 0.2.0\n\nText\n", "has nothing below"},
		{"two steps by hand", "## 0.3.0\n\nText\n\n" + partHeading + "\nText\n\n" + partHeading + "\nText\n", "has to be its last part"},
		{"a part after the step by hand", "## 0.3.0\n\nText\n\n" + partHeading + "\nText\n\n### Hosts\n\nText\n", "has to be its last part"},
		{"a heading with the tag's v", "## 0.3.0\n\nText\n\n## v0.2.0\n\nText\n", `the heading "## v0.2.0"`},
		{"a heading with a date", "## 0.3.0 (2027-01-31)\n\nText\n", "one with ## has only a version"},
		{"a heading without a space", "## 0.3.0\n\nText\n\n##0.2.0\n\nText\n", `the heading "##0.2.0"`},
		{"an indented heading", "## 0.3.0\n\nText\n\n  ## Older\n\nText\n", `the heading "## Older"`},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			versionChanges, changesError := readChanges(testCase.changeList, "0.3.0")
			if changesError == nil || !strings.Contains(changesError.Error(), testCase.wantReason) || versionChanges != (changes{}) {
				test.Errorf("readChanges() = %+v, %v, want an error with %q", versionChanges, changesError, testCase.wantReason)
			}
		})
	}
}

// Spec m2/release-workflow, AC-1: the text for each version in the repository's own change
// list can be read, before the tag of one is pushed.
func TestCommittedChangeList(test *testing.T) {
	content, readError := os.ReadFile("../../CHANGELOG.md")
	if readError != nil {
		test.Fatal(readError)
	}
	changeList := string(content)
	// It reads all headings before it says that there is no such version.
	if _, changesError := readChanges(changeList, "0.0.0-none"); !errors.Is(changesError, errNoSection) {
		test.Fatalf("readChanges() = %v, want errNoSection", changesError)
	}
	for line := range strings.Lines(changeList) {
		if releaseVersion, isHeading := strings.CutPrefix(strings.TrimSpace(line), "## "); isHeading {
			if _, changesError := readChanges(changeList, releaseVersion); changesError != nil {
				test.Error(changesError)
			}
		}
	}
}
