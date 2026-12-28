package hub

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"

	"elohim/internal/hub/screens"
	"elohim/internal/hub/settings"
)

// apiMentionPattern finds what the pages for users may not say about the API:
// its name, a command for it, its paths and its description's file.
var apiMentionPattern = regexp.MustCompile(`(?i)\bAPIs?\b|\bcurl\b|openapi`)

// m2/accounts-and-sessions AC-18, which supersedes a part of m2/hub-tls AC-12:
// docs/updating-agents.md has nothing about the API, and names the field for
// the redirect servers, and where it is, as the Settings screen does.
func TestTheUpdateGuideNamesTheFieldAndNotTheAPI(test *testing.T) {
	guideFile, readError := os.ReadFile("../../docs/updating-agents.md")
	if readError != nil {
		test.Fatal(readError)
	}
	guide := string(guideFile)

	if mentions := apiMentionPattern.FindAllString(guide, -1); len(mentions) > 0 {
		test.Errorf("the guide mentions the API: %q", mentions)
	}
	if strings.Contains(guide, string(settings.NameReleaseRedirectServers)) {
		test.Errorf("the guide has the API's name of the setting, %s", settings.NameReleaseRedirectServers)
	}
	screenTitle, sectionTitle, fieldTitle := settingsFieldTitles(test, settings.NameReleaseRedirectServers)
	for _, name := range []string{fmt.Sprintf("**%s**", fieldTitle), fmt.Sprintf("**%s → %s**", screenTitle, sectionTitle)} {
		if !strings.Contains(guide, name) {
			test.Errorf("the guide doesn't have %s, as the screen names it", name)
		}
	}
}

// m2/hub-image AC-13 and m2/release-workflow AC-13, which supersedes a part of
// it: docs/installing-the-hub.md has nothing about the API. It doesn't ask for
// the two addresses that a release knows by itself, which docs/process/release.md
// has, but says that the hub contacts GitHub. It names the setting that Windows
// needs, and where it is, as the Settings screen does.
func TestTheInstallationGuideHasOnlyTheSettingForWindows(test *testing.T) {
	guideFile, readError := os.ReadFile("../../docs/installing-the-hub.md")
	if readError != nil {
		test.Fatal(readError)
	}
	releaseFile, readError := os.ReadFile("../../docs/process/release.md")
	if readError != nil {
		test.Fatal(readError)
	}
	guide, releaseSteps := string(guideFile), string(releaseFile)

	if mentions := apiMentionPattern.FindAllString(guide, -1); len(mentions) > 0 {
		test.Errorf("the guide mentions the API: %q", mentions)
	}
	for _, setting := range []struct {
		name  settings.Name
		value string
	}{
		{settings.NameReleaseFilesURL, "https://github.com/<owner>/elohim/releases/download"},
		{settings.NameAgentImageRepository, "ghcr.io/<owner>/elohim-agent"},
	} {
		if !strings.Contains(releaseSteps, fmt.Sprintf("| `%s` |", setting.value)) {
			test.Errorf("release.md doesn't have the value %s for %s", setting.value, setting.name)
		}
		_, _, fieldTitle := settingsFieldTitles(test, setting.name)
		for _, unwanted := range []string{fieldTitle, strings.ReplaceAll(setting.value, "<owner>", "joshuareeves")} {
			if strings.Contains(guide, unwanted) {
				test.Errorf("the guide has %s, which nobody has to enter", unwanted)
			}
		}
	}
	screenTitle, sectionTitle, hubAddressTitle := settingsFieldTitles(test, settings.NameHubAddress)
	for _, want := range []string{
		fmt.Sprintf("**%s**, under **%s → %s**", hubAddressTitle, screenTitle, sectionTitle),
		"**The hub contacts GitHub by itself**",
	} {
		if !strings.Contains(guide, want) {
			test.Errorf("the guide doesn't have %s", want)
		}
	}
}

// m2/backup AC-15: docs/backing-up-the-hub.md has nothing about the API, and names
// the setting with the hub's address, and the section for backups, as the Settings
// screen does.
func TestTheBackupGuideNamesTheSettings(test *testing.T) {
	guideFile, readError := os.ReadFile("../../docs/backing-up-the-hub.md")
	if readError != nil {
		test.Fatal(readError)
	}
	guide := string(guideFile)

	if mentions := apiMentionPattern.FindAllString(guide, -1); len(mentions) > 0 {
		test.Errorf("the guide mentions the API: %q", mentions)
	}
	screenTitle, sectionTitle, hubAddressTitle := settingsFieldTitles(test, settings.NameHubAddress)
	for _, want := range []string{
		fmt.Sprintf("**%s**, under **%s → %s**", hubAddressTitle, screenTitle, sectionTitle),
		fmt.Sprintf("**%s → Backups**", screenTitle),
	} {
		if !strings.Contains(guide, want) {
			test.Errorf("the guide doesn't have %s", want)
		}
	}
}

// m2/upgrade AC-9: docs/updating-the-hub.md has nothing about the API, and names the places where the
// hub is backed up and shows its version as the Settings screen does.
func TestTheHubUpdateGuideNamesTheSettings(test *testing.T) {
	guideFile, readError := os.ReadFile("../../docs/updating-the-hub.md")
	if readError != nil {
		test.Fatal(readError)
	}
	guide := string(guideFile)

	if mentions := apiMentionPattern.FindAllString(guide, -1); len(mentions) > 0 {
		test.Errorf("the guide mentions the API: %q", mentions)
	}
	screenTitle, sectionTitle, _ := settingsFieldTitles(test, settings.NameReleaseFilesURL)
	declaration, _ := screens.CoreScreen("settings")
	const releaseTitle = "Hub release"
	if !strings.Contains(string(declaration), fmt.Sprintf("%q", releaseTitle)) {
		test.Errorf("the Settings screen has nothing called %s", releaseTitle)
	}
	for _, want := range []string{
		fmt.Sprintf("**%s → %s**. The new version stands under **%s**", screenTitle, sectionTitle, releaseTitle),
		fmt.Sprintf("**%s → Backups**", screenTitle),
	} {
		if !strings.Contains(guide, want) {
			test.Errorf("the guide doesn't have %s", want)
		}
	}
}

// settingsFieldTitles returns the titles of the Settings screen, of the section
// that has the field for the setting, and of that field.
func settingsFieldTitles(test *testing.T, name settings.Name) (screenTitle, sectionTitle, fieldTitle string) {
	test.Helper()
	declaration, found := screens.CoreScreen("settings")
	if !found {
		test.Fatal("there is no Settings screen")
	}
	var settingsScreen struct {
		Title    string `json:"title"`
		Sections []struct {
			Title  string `json:"title"`
			Panels []struct {
				Options struct {
					Schema struct {
						Properties map[string]struct {
							Title string `json:"title"`
						} `json:"properties"`
					} `json:"schema"`
				} `json:"options"`
			} `json:"panels"`
		} `json:"sections"`
	}
	if decodeError := json.Unmarshal(declaration, &settingsScreen); decodeError != nil {
		test.Fatal(decodeError)
	}
	for _, section := range settingsScreen.Sections {
		for _, panel := range section.Panels {
			if field, isField := panel.Options.Schema.Properties[string(name)]; isField {
				return settingsScreen.Title, section.Title, field.Title
			}
		}
	}
	test.Fatalf("the Settings screen has no field for %s", name)
	return "", "", ""
}
