package hub

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

const noUsersMessage = "the hub has no users yet: create the first admin with this setup token, which the next start of the hub replaces"

// AC-1 to AC-4 of m2/accounts-and-sessions: each start without users logs a new
// setup token, as a warning, and only the last one works. It creates the first
// admin, whose session outlives a restart, and after that no start logs one.
// No token is anywhere else in the log or in the data folder.
func TestRunSetsUpTheFirstAdmin(test *testing.T) {
	dataDirectory := ownerOnlyDirectory(test)
	firstToken := loggedSetupToken(test, dataDirectory)
	hub := startHubWithoutUsers(test, dataDirectory)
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

	restartedHub := startHubWithoutUsers(test, dataDirectory)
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

// AC-4 to AC-8 and AC-15 of m2/accounts-and-sessions, on a running hub: a user
// signs in, changes the password and signs out, and a wrong password makes the
// username wait. The audit log says so, with the user's address, and no password or
// session token is in the log or in the data folder.
func TestRunSignsUsersInAndOut(test *testing.T) {
	const newPassword = "another long password"
	dataDirectory := ownerOnlyDirectory(test)
	hub := startHubWithoutUsers(test, dataDirectory)
	setupToken := loggedField(test, hub.logs.String(), noUsersMessage, "setup_token")
	_, setupCookies, _ := sendSetup(test, hub.address, setupToken)
	if len(setupCookies) != 1 {
		test.Fatalf("setup sets %d cookies, want one", len(setupCookies))
	}

	signInBody := `{"username": "admin", "password": "correct horse battery"}`
	status, signInCookies, body := sendAccountRequest(test, hub.address, http.MethodPost, "/api/v1/session", signInBody, nil)
	if status != http.StatusCreated || len(signInCookies) != 1 {
		test.Fatalf("signing in answers %d %s with %d cookies, want 201 with one", status, body, len(signInCookies))
	}
	// AC-6: the hub closes the live channels of the sessions that end.
	liveContext, cancelLive := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancelLive()
	firstChannel := dialLiveAs(liveContext, test, hubClient, hub.address, setupCookies[0].Value)
	secondChannel := dialLiveAs(liveContext, test, hubClient, hub.address, signInCookies[0].Value)
	checkEnded := func(connection *websocket.Conn) {
		test.Helper()
		if _, _, readError := connection.Read(liveContext); websocket.CloseStatus(readError) != 4401 {
			test.Errorf("a live channel whose session ended gives %v, want it closed with 4401", readError)
		}
	}
	checkSubscribes(liveContext, test, secondChannel)
	changeBody := fmt.Sprintf(`{"currentPassword": "correct horse battery", "newPassword": %q}`, newPassword)
	for _, step := range []struct {
		name, method, path, body string
		cookie                   *http.Cookie
		wantStatus               int
	}{
		{"changing the password", http.MethodPut, "/api/v1/account/password", changeBody, signInCookies[0], http.StatusNoContent},
		{"the other session after that", http.MethodGet, "/api/v1/session", "", setupCookies[0], http.StatusUnauthorized},
		{"the session that changed it", http.MethodGet, "/api/v1/session", "", signInCookies[0], http.StatusOK},
		{"signing out", http.MethodDelete, "/api/v1/session", "", signInCookies[0], http.StatusNoContent},
		{"the session after that", http.MethodGet, "/api/v1/session", "", signInCookies[0], http.StatusUnauthorized},
		{"the old password, a first time,", http.MethodPost, "/api/v1/session", signInBody, nil, http.StatusBadRequest},
		{"the old password, a second time,", http.MethodPost, "/api/v1/session", signInBody, nil, http.StatusBadRequest},
		{"the old password, a third time,", http.MethodPost, "/api/v1/session", signInBody, nil, http.StatusBadRequest},
		{"the old password, a fourth time,", http.MethodPost, "/api/v1/session", signInBody, nil, http.StatusBadRequest},
		{"the old password, a fifth time,", http.MethodPost, "/api/v1/session", signInBody, nil, http.StatusBadRequest},
	} {
		if status, _, body := sendAccountRequest(test, hub.address, step.method, step.path, step.body, step.cookie); status != step.wantStatus {
			test.Errorf("%s answers %d %s, want %d", step.name, status, body, step.wantStatus)
		}
		switch step.name {
		case "changing the password":
			checkEnded(firstChannel)
			checkSubscribes(liveContext, test, secondChannel)
		case "signing out":
			checkEnded(secondChannel)
		}
	}
	status, _, body = sendAccountRequest(test, hub.address, http.MethodPost, "/api/v1/session",
		fmt.Sprintf(`{"username": "admin", "password": %q}`, newPassword), nil)
	if status != http.StatusTooManyRequests || !strings.Contains(body, `"address":"127.0.0.1"`) {
		test.Errorf("the new password after five failures answers %d %s, want 429 with the caller's address", status, body)
	}

	logs := stopAndReadLogs(test, hub)
	secrets := []string{"correct horse battery", newPassword, setupCookies[0].Value, signInCookies[0].Value}
	for _, secret := range secrets {
		if strings.Contains(logs, secret) {
			test.Errorf("%q is in the log", secret)
		}
	}
	checkNoFileHolds(test, dataDirectory, secrets...)
	actions := auditActions(test, dataDirectory)
	wantActions := []string{
		"setup.completed", "sign_in.completed", "password.changed", "sign_out.completed",
		"sign_in.failed", "sign_in.failed", "sign_in.failed", "sign_in.failed", "sign_in.failed", "username.wait_started",
	}
	if skippedCount := len(actions) - len(wantActions); skippedCount < 0 || !slices.Equal(actions[skippedCount:], wantActions) {
		test.Errorf("audit actions %v, want them to end with %v", actions, wantActions)
	}
}

// sendAccountRequest sends a request to the hub at address, with the cookie unless
// it's nil.
func sendAccountRequest(test *testing.T, address, method, path, requestBody string, cookie *http.Cookie) (status int, cookies []*http.Cookie, body string) {
	test.Helper()
	request, requestError := http.NewRequestWithContext(context.Background(), method, fmt.Sprintf("https://%s%s", address, path), strings.NewReader(requestBody))
	if requestError != nil {
		test.Fatal(requestError)
	}
	request.Header.Set("Content-Type", "application/json")
	if cookie != nil {
		request.Header.Set("Cookie", fmt.Sprintf("%s=%s", cookie.Name, cookie.Value))
	}
	return sendRequest(test, request)
}

// startHubWithoutUsers starts a hub that the test isn't signed in to.
func startHubWithoutUsers(test *testing.T, dataDirectory string) runningHub {
	test.Helper()
	return startHubSignedOut(test, func(ctx context.Context, logger *slog.Logger) error {
		return Run(ctx, testConfig(dataDirectory, "127.0.0.1:0"), logger)
	})
}

// loggedSetupToken starts a hub, stops it, and returns the token it logged.
func loggedSetupToken(test *testing.T, dataDirectory string) string {
	test.Helper()
	return loggedField(test, stopAndReadLogs(test, startHubWithoutUsers(test, dataDirectory)), noUsersMessage, "setup_token")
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
				test.Errorf("%s holds a secret", path)
			}
		}
		return nil
	})
	if walkError != nil || fileCount == 0 {
		test.Errorf("searched %d files in the data folder (%v), want all of them", fileCount, walkError)
	}
}
