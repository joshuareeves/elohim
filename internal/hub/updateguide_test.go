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

// apiMentionPattern finds what docs/updating-agents.md may not say about the
// API: its name, a command for it, its paths and its description's file.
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
	screenTitle, sectionTitle, fieldTitle := redirectServersFieldTitles(test)
	for _, name := range []string{fmt.Sprintf("**%s**", fieldTitle), fmt.Sprintf("**%s → %s**", screenTitle, sectionTitle)} {
		if !strings.Contains(guide, name) {
			test.Errorf("the guide doesn't have %s, as the screen names it", name)
		}
	}
}

// redirectServersFieldTitles returns the titles of the Settings screen, of the
// section that has the field for the redirect servers, and of that field.
func redirectServersFieldTitles(test *testing.T) (screenTitle, sectionTitle, fieldTitle string) {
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
			if field, isField := panel.Options.Schema.Properties[string(settings.NameReleaseRedirectServers)]; isField {
				return settingsScreen.Title, section.Title, field.Title
			}
		}
	}
	test.Fatal("the Settings screen has no field for the redirect servers")
	return "", "", ""
}
