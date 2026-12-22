package hub

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const noUsersMessage = "the hub has no users yet: create the first admin with this setup token, which the next start of the hub replaces"

// AC-1 to AC-4 of m2/accounts-and-sessions: each start without users logs a new
// setup token, as a warning, and only the last one works. It creates the first
// admin, whose session outlives a restart, and after that no start logs one.
// No token is anywhere else in the log or in the data folder.
func TestRunSetsUpTheFirstAdmin(test *testing.T) {
	dataDirectory := ownerOnlyDirectory(test)
	firstToken := loggedSetupToken(test, dataDirectory)
	hub := startHub(test, dataDirectory, "127.0.0.1:0")
	secondToken := loggedField(test, hub.logs.String(), noUsersMessage, "setup_token")
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(secondToken) || firstToken == secondToken {
		test.Errorf("two starts logged the tokens %q and %q, want different ones of 32 bytes in hex", firstToken, secondToken)
	}
	if entry, _ := findLogEntry(test, hub.logs.String(), noUsersMessage); entry["level"] != "WARN" || entry["valid_for"] != "1h0m0s" {
		test.Errorf("the token is logged as %v, want a warning that says it's valid for an hour", entry)
	}

	if status, _, body := sendSetup(test, hub.address, firstToken); status != http.StatusBadRequest {
		test.Errorf("setup with the first start's token answers %d %s, want 400", status, body)
	}
	status, cookies, body := sendSetup(test, hub.address, secondToken)
	if status != http.StatusCreated || len(cookies) != 1 {
		test.Fatalf("setup answers %d %s with %d cookies, want 201 with one", status, body, len(cookies))
	}
	stoppedLogs := stopAndReadLogs(test, hub)

	restartedHub := startHub(test, dataDirectory, "127.0.0.1:0")
	if _, isLogged := findLogEntry(test, restartedHub.logs.String(), noUsersMessage); isLogged {
		test.Error("a start with a user logged a setup token")
	}
	request, requestError := http.NewRequestWithContext(context.Background(), http.MethodGet, fmt.Sprintf("https://%s/api/v1/session", restartedHub.address), nil)
	if requestError != nil {
		test.Fatal(requestError)
	}
	request.Header.Set("Cookie", fmt.Sprintf("%s=%s", cookies[0].Name, cookies[0].Value))
	if status, _, body := sendRequest(test, request); status != http.StatusOK || !strings.Contains(body, `"username":"admin"`) {
		test.Errorf("after a restart the session answers %d %s, want 200 with the admin", status, body)
	}
	logs := stoppedLogs + stopAndReadLogs(test, restartedHub)

	if strings.Count(logs, secondToken) != 1 {
		test.Errorf("the setup token is in the log %d times, want once", strings.Count(logs, secondToken))
	}
	if strings.Contains(logs, cookies[0].Value) {
		test.Error("the session's token is in the log")
	}
	checkNoFileHolds(test, dataDirectory, firstToken, secondToken, cookies[0].Value)
	actions := auditActions(test, dataDirectory)
	if actionCount := len(actions); actionCount < 2 || !slices.Equal(actions[actionCount-2:], []string{"setup.failed", "setup.completed"}) {
		test.Errorf("audit actions %v, want them to end with setup.failed and setup.completed", actions)
	}
}

// loggedSetupToken starts a hub, stops it, and returns the token it logged.
func loggedSetupToken(test *testing.T, dataDirectory string) string {
	test.Helper()
	return loggedField(test, stopAndReadLogs(test, startHub(test, dataDirectory, "127.0.0.1:0")), noUsersMessage, "setup_token")
}

func stopAndReadLogs(test *testing.T, hub runningHub) string {
	test.Helper()
	if stopError := hub.stop(); stopError != nil {
		test.Fatalf("Run returned %v, want nil", stopError)
	}
	return hub.logs.String()
}

// sendSetup sets the hub at address up with an admin of the name admin.
func sendSetup(test *testing.T, address, setupToken string) (status int, cookies []*http.Cookie, body string) {
	test.Helper()
	request, requestError := http.NewRequestWithContext(context.Background(), http.MethodPost, fmt.Sprintf("https://%s/api/v1/setup", address),
		strings.NewReader(fmt.Sprintf(`{"token": %q, "username": "admin", "password": "correct horse battery"}`, setupToken)))
	if requestError != nil {
		test.Fatal(requestError)
	}
	request.Header.Set("Content-Type", "application/json")
	return sendRequest(test, request)
}

// sendRequest sends the request to a hub of this test and returns what it answers.
func sendRequest(test *testing.T, request *http.Request) (status int, cookies []*http.Cookie, body string) {
	test.Helper()
	response, sendError := hubClient.Do(request)
	if sendError != nil {
		test.Fatal(sendError)
	}
	content, readError := io.ReadAll(response.Body)
	if closeError := response.Body.Close(); readError != nil || closeError != nil {
		test.Fatal(errors.Join(readError, closeError))
	}
	return response.StatusCode, response.Cookies(), string(content)
}

// checkNoFileHolds asserts that none of the secrets is in a file in directory or
// a directory in it.
func checkNoFileHolds(test *testing.T, directory string, secrets ...string) {
	test.Helper()
	files := os.DirFS(directory)
	fileCount := 0
	walkError := fs.WalkDir(files, ".", func(path string, entry fs.DirEntry, entryError error) error {
		if entryError != nil || entry.IsDir() {
			return entryError
		}
		fileCount++
		content, readError := fs.ReadFile(files, path)
		if readError != nil {
			return readError
		}
		for _, secret := range secrets {
			if bytes.Contains(content, []byte(secret)) {
				test.Errorf("%s holds a token", path)
			}
		}
		return nil
	})
	if walkError != nil || fileCount == 0 {
		test.Errorf("searched %d files in the data folder (%v), want all of them", fileCount, walkError)
	}
}
