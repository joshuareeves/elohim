package hub

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"
)

// shellBlockPattern finds the shell commands of a Markdown document, by block.
var shellBlockPattern = regexp.MustCompile("(?ms)^```sh\n(.*?)^```$")

// m2/hub-tls AC-12: docs/updating-agents.md has one command for the API, for
// the hub's default address, and it works as written against a running hub.
// Only the port is another one here, since the default may be taken.
func TestTheUpdateGuidesCommandWorks(test *testing.T) {
	guide, readError := os.ReadFile("../../docs/updating-agents.md")
	if readError != nil {
		test.Fatal(readError)
	}
	var commands []string
	for _, block := range shellBlockPattern.FindAllStringSubmatch(string(guide), -1) {
		if strings.Contains(block[1], "/api/v1/") {
			commands = append(commands, block[1])
		}
	}
	if len(commands) != 1 || strings.Count(string(guide), "/api/v1/") != 1 {
		test.Fatalf("the guide has these commands for the API, want one:\n%s", strings.Join(commands, "\n"))
	}
	documentedURL := fmt.Sprintf("https://%s/", defaultListenAddress)
	if !strings.Contains(commands[0], documentedURL) {
		test.Fatalf("the command isn't for %s:\n%s", documentedURL, commands[0])
	}
	hub := startHub(test, ownerOnlyDirectory(test), "127.0.0.1:0")
	commandContext, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	//nolint:gosec // G204: the "variable" is the command in this repository's own document.
	command := exec.CommandContext(commandContext, "sh", "-c", strings.Replace(commands[0], documentedURL, fmt.Sprintf("https://%s/", hub.address), 1))
	// Nothing of the developer's: no proxy, and no .curlrc.
	command.Env = []string{fmt.Sprintf("PATH=%s", os.Getenv("PATH")), fmt.Sprintf("HOME=%s", test.TempDir())}

	output, runError := command.CombinedOutput()

	if runError != nil {
		test.Fatalf("the command failed: %v\n%s", runError, output)
	}
	status, body := get(test, fmt.Sprintf("https://%s/api/v1/settings", hub.address))
	if status != http.StatusOK || !strings.Contains(body, `"releaseRedirectServers":["files.example.com:8443"]`) {
		test.Errorf("after the command, GET /api/v1/settings = %d %s, want the server on the list; the command said:\n%s", status, body, output)
	}
}
