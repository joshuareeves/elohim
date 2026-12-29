package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Tests for spec m2/backup, ACs 15 and 16: what the pages for users say about each other and about
// the hub, without running anything.

const documentsFolder = "../../docs"

var (
	// documentLinkPattern finds a link to another document of the repository, or to a heading.
	documentLinkPattern = regexp.MustCompile(`\]\(([a-zA-Z0-9./-]*)(?:#([^)]+))?\)`)
	// codeBlockPattern finds a block of code, whose lines can look like headings and links.
	codeBlockPattern       = regexp.MustCompile("(?ms)^ *```.*?^ *```$")
	documentHeadingPattern = regexp.MustCompile(`(?m)^#+ (.+)$`)
	// anchorRemovalPattern finds what GitHub leaves out of a heading's address.
	anchorRemovalPattern = regexp.MustCompile(`[^a-z0-9 _-]`)
	// quotedPattern finds what a page quotes.
	quotedPattern = regexp.MustCompile(`"([^"]+)"`)
)

// What docs/getting-back-in.md quotes from the answers of its commands: of Docker when the hub doesn't
// run, and of "login allow", with exampleVisitorAddress for the user's own.
const (
	dockerNotRunning      = "is not running"
	exampleVisitorAddress = "192.0.2.7"
	allowanceAnswer       = "Sign-ins from " + exampleVisitorAddress + " don't have to wait for the next 2 minutes."
)

func readDocument(test *testing.T, path string) string {
	test.Helper()
	content, readError := os.ReadFile(filepath.Clean(path))
	if readError != nil {
		test.Fatal(readError)
	}
	return string(content)
}

// headingAnchors returns the addresses of the headings of a document without its blocks of code, as
// GitHub makes them.
func headingAnchors(document string) map[string]struct{} {
	anchors := map[string]struct{}{}
	for _, heading := range documentHeadingPattern.FindAllStringSubmatch(document, -1) {
		anchors[strings.ReplaceAll(anchorRemovalPattern.ReplaceAllString(strings.ToLower(heading[1]), ""), " ", "-")] = struct{}{}
	}
	return anchors
}

// AC-15, AC-16: every link of the pages for users leads to a document and a heading that are there.
func TestUserPagesLinkToWhatIsThere(test *testing.T) {
	type linkedDocument struct {
		// text is without the blocks of code.
		text    string
		anchors map[string]struct{}
	}
	documentsByName := map[string]linkedDocument{}
	documentCalled := func(name string) linkedDocument {
		document, isRead := documentsByName[name]
		if !isRead {
			document.text = codeBlockPattern.ReplaceAllString(readDocument(test, filepath.Join(documentsFolder, name)), "")
			document.anchors = headingAnchors(document.text)
			documentsByName[name] = document
		}
		return document
	}
	for _, name := range []string{"backing-up-the-hub.md", "installing-the-hub.md", "updating-the-hub.md", "getting-back-in.md", "updating-agents.md", "removing-the-agent.md"} {
		links := documentLinkPattern.FindAllStringSubmatch(documentCalled(name).text, -1)
		if len(links) == 0 {
			test.Errorf("%s has no links, so this shows nothing", name)
		}
		for _, link := range links {
			target := name
			if link[1] != "" {
				target = link[1]
			}
			if _, isThere := documentCalled(target).anchors[link[2]]; link[2] != "" && !isThere {
				test.Errorf("%s has the link %s, and that heading isn't there", name, link[0])
			}
		}
	}
}

// AC-15: the table of what the hub says has the words of the page for backups, of the command and of
// the hub's log.
func TestBackupGuideQuotesTheHub(test *testing.T) {
	allSources := hubSources(test)

	_, table, _ := strings.Cut(readDocument(test, filepath.Join(documentsFolder, "backing-up-the-hub.md")), "## If something is wrong")
	quoteCount := 0
	for line := range strings.Lines(table) {
		if !strings.HasPrefix(line, `| "`) {
			continue
		}
		firstColumn, _, _ := strings.Cut(line[1:], "|")
		for _, quoted := range quotedPattern.FindAllStringSubmatch(firstColumn, -1) {
			quoteCount++
			if !strings.Contains(allSources, quoted[1]) {
				test.Errorf("the table has %s, which the hub doesn't say", quoted[0])
			}
		}
	}
	if quoteCount < 20 {
		test.Errorf("the table has %d quotes, so this shows little", quoteCount)
	}
}

// AC-9 of m2/upgrade: the messages that docs/updating-the-hub.md quotes are ones that the hub has.
func TestUpdateGuideQuotesTheHub(test *testing.T) {
	page, allSources := readDocument(test, filepath.Join(documentsFolder, "updating-the-hub.md")), hubSources(test)
	for _, quoted := range []string{"the main database has schema version", "There is no data from before the update"} {
		if !strings.Contains(page, fmt.Sprintf("%q", quoted)) || !strings.Contains(allSources, quoted) {
			test.Errorf("the page and the hub don't both say %q", quoted)
		}
	}
}

// AC-10 of m2/upgrade: what docs/getting-back-in.md quotes, and the names of what to press there, are
// the ones that the hub's pages show.
func TestGettingBackInQuotesTheHub(test *testing.T) {
	page := codeBlockPattern.ReplaceAllString(readDocument(test, filepath.Join(documentsFolder, "getting-back-in.md")), "")
	unknownQuotes := map[string]struct{}{}
	for _, quoted := range quotedPattern.FindAllStringSubmatch(page, -1) {
		unknownQuotes[quoted[1]] = struct{}{}
	}
	for path, quotes := range map[string][]string{
		"web/src/session/failureText.ts":          {"Too many attempts have failed.", "Too many codes were wrong.", "The hub sees your address as"},
		"web/src/session/session.ts":              {"The username or the password is wrong."},
		"web/src/pages/SignInStepPage.vue":        {"Enter a code"},
		"web/src/App.vue":                         {"This hub was restored to"},
		"web/src/pages/SetupPage.vue":             {"Set up this hub"},
		"web/src/pages/HubUnreachablePage.vue":    {"The hub isn't available"},
		"internal/hub/httpserver/secondfactor.go": {"This code is wrong or was used already.", "This recovery code is wrong or was used already."},
	} {
		source := readDocument(test, filepath.Join("../..", path))
		for _, quote := range quotes {
			if _, isOnPage := unknownQuotes[quote]; !isOnPage || !strings.Contains(source, quote) {
				test.Errorf("the page and %s don't both say %q", path, quote)
			}
			delete(unknownQuotes, quote)
		}
	}
	// The test that runs the page's commands looks for these.
	delete(unknownQuotes, dockerNotRunning)
	delete(unknownQuotes, allowanceAnswer)
	for quote := range unknownQuotes {
		test.Errorf("the page quotes %q, which no test looks for in what the hub says", quote)
	}
	for path, names := range map[string][]string{
		"web/src/pages/SignInPage.vue":                    {"Sign in"},
		"web/src/components/account/CodeForm.vue":         {"Use a recovery code"},
		"web/src/components/account/NewPasswordStep.vue":  {"Save new password"},
		"web/src/components/account/SignInSetupStep.vue":  {"Turn on and sign in"},
		"web/src/components/account/RecoveryCodeList.vue": {"Continue"},
		"web/src/components/account/SecondFactorCard.vue": {"Replace the authenticator", "Make new recovery codes"},
		"web/src/components/shell/AccountMenu.vue":        {"Your account"},
	} {
		source := readDocument(test, filepath.Join("../..", path))
		for _, name := range names {
			// As a value or as an element's text. In quotes alone, it could be in a comment.
			shownName := regexp.MustCompile(fmt.Sprintf(`[:=] ?"%[1]s"|>%[1]s<`, regexp.QuoteMeta(name)))
			if !shownName.MatchString(source) || !strings.Contains(page, fmt.Sprintf("**%s**", name)) {
				test.Errorf("the page and %s don't both have something called %s", path, name)
			}
		}
	}
}

// hubSources returns the source code that has what the hub and its command say about data.
func hubSources(test *testing.T) string {
	test.Helper()
	var sources strings.Builder
	for _, pattern := range []string{
		"*.go", "../../internal/hub/*.go", "../../internal/hub/backup/*.go", "../../internal/hub/database/*.go", "../../internal/hub/restore/*.go",
		"../../web/src/backups/backupTexts.ts",
	} {
		paths, globError := filepath.Glob(pattern)
		if globError != nil {
			test.Fatal(globError)
		}
		for _, path := range paths {
			if !strings.HasSuffix(path, "_test.go") {
				sources.WriteString(readDocument(test, path))
			}
		}
	}
	// Linux's own words for a full disk, which the hub's message begins with.
	sources.WriteString("no space left on device")
	return sources.String()
}

// AC-15: the page's command for Windows, which no test can run, names the firewall rule that the
// installer makes.
func TestBackupGuideNamesTheWindowsRule(test *testing.T) {
	installer := readDocument(test, "../../internal/hub/bundles/install.ps1.tmpl")
	if !strings.Contains(installer, "$agentName = 'elohim-agent'") || !strings.Contains(installer, "New-NetFirewallRule -Name $agentName ") {
		test.Error("the installer's firewall rule has another name than elohim-agent, or this test doesn't see it")
	}
	if page := readDocument(test, filepath.Join(documentsFolder, "backing-up-the-hub.md")); !strings.Contains(page, "Set-NetFirewallRule -Name elohim-agent -RemoteAddress ") {
		test.Error("the page's command doesn't change the rule elohim-agent")
	}
}
