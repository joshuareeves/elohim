package httpserver

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"elohim/internal/hub/accounts"
	"elohim/internal/hub/accounts/accountstest"
	"elohim/internal/hub/agents"
	"elohim/internal/hub/audit"
	"elohim/internal/hub/live"
	"elohim/internal/hub/vault/vaulttest"
)

// Tests for spec m2/accounts-and-sessions, AC-10 and AC-11.

// wholeAPI is the hub's handler over every real operation, with a machine that runs
// docker and one whose agent can be updated, and with no users yet.
type wholeAPI struct {
	moduleAPI
	accountStore *accounts.Store
	// liveChannel ends with the store's sessions, as in the hub.
	liveChannel *live.Channel
	handler     http.Handler
	logs        *bytes.Buffer
	// updatableID is the machine with the old agent.
	updatableID string
	backupHub
}

func newWholeAPI(test *testing.T) wholeAPI {
	test.Helper()
	api := wholeAPI{moduleAPI: newModuleAPI(test), logs: &bytes.Buffer{}}
	api.updatableID = api.registerWithAgent(test, "v0.2.0")
	api.useRelease(test, false)
	api.setReleaseFilesURL(test)
	api.setAgentImageRepository(test, "ghcr.io/owner/elohim-agent")
	api.enable(test)
	quietLogger := slog.New(slog.DiscardHandler)
	liveChannel, newError := live.NewChannel(quietLogger)
	if newError != nil {
		test.Fatal(newError)
	}
	api.liveChannel = liveChannel
	keyVault := vaulttest.OpenIn(test, api.mainDatabase, api.dataDirectory)
	api.accountStore = accounts.NewStore(api.mainDatabase, keyVault, api.auditLog,
		func() time.Time { return api.current }, quietLogger, liveChannel.EndSessions)
	api.operations.accounts = api.accountStore
	api.backupHub = newBackupHub(test, api.machineAPI, keyVault)
	api.operations.backups = api.runner
	api.handler = newHandler(slog.New(slog.NewJSONHandler(api.logs, nil)), api.operations, api.accountStore, fixtureUI, fixtureBoundAddress, liveChannel)
	return api
}

// signInAs begins a session of the user, one of accountstest's.
func (api wholeAPI) signInAs(test *testing.T, user accounts.User) accounts.SignIn {
	test.Helper()
	return accountstest.SignIn(test, api.accountStore, api.mainDatabase, user, "192.0.2.44")
}

// watchedBody is a request's body that knows whether it was read.
type watchedBody struct {
	io.Reader
	isRead bool
}

func (body *watchedBody) Read(buffer []byte) (int, error) {
	body.isRead = true
	return body.Reader.Read(buffer)
}

func (body *watchedBody) Close() error { return nil }

// serveWatched serves a request of a page of the hub, whose body has no declared
// length, and says whether the body was read. sessionToken is "" for no session.
func (api wholeAPI) serveWatched(method, path, body, sessionToken string) (response *httptest.ResponseRecorder, isBodyRead bool) {
	return api.serveWithLength(method, path, body, -1, sessionToken)
}

// serveWithLength is serveWatched with a declared length of the body, or with -1 for
// none.
func (api wholeAPI) serveWithLength(method, path, body string, declaredBytes int64, sessionToken string) (response *httptest.ResponseRecorder, isBodyRead bool) {
	watched := &watchedBody{Reader: strings.NewReader(body)}
	request := newRequestWithoutSession(method, path, watched)
	request.ContentLength = declaredBytes
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Origin", "https://"+fixtureBoundAddress.String())
	if sessionToken != "" {
		setSessionToken(request, sessionToken)
	}
	api.logs.Reset()
	response = httptest.NewRecorder()
	api.handler.ServeHTTP(response, request)
	return response, watched.isRead
}

// serveSignedOut serves a request of a page of the hub without a session. signInToken is
// that of an unfinished sign-in, or "" for none.
func (api wholeAPI) serveSignedOut(method, path, body, signInToken string) *httptest.ResponseRecorder {
	request := newRequestWithoutSession(method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Origin", "https://"+fixtureBoundAddress.String())
	if signInToken != "" {
		addCookie(request, signInCookieName, signInToken)
	}
	response := httptest.NewRecorder()
	api.handler.ServeHTTP(response, request)
	return response
}

// stored returns every row of elohim.db and audit.db as text.
func (api wholeAPI) stored(test *testing.T) string {
	test.Helper()
	var text strings.Builder
	for _, pool := range []*sql.DB{api.mainDatabase, api.auditDatabase} {
		tableNames := queryTexts(test, pool, "SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name")
		for _, tableName := range tableNames {
			fmt.Fprintln(&text, tableName, queryTexts(test, pool, fmt.Sprintf("SELECT * FROM %q", tableName)))
		}
	}
	return text.String()
}

// queryTexts returns the rows of a query, each as text.
func queryTexts(test *testing.T, pool *sql.DB, query string) (rowTexts []string) {
	test.Helper()
	rows, queryError := pool.QueryContext(context.Background(), query)
	if queryError != nil {
		test.Fatal(queryError)
	}
	defer func() {
		if closeError := rows.Close(); closeError != nil {
			test.Error(closeError)
		}
	}()
	columnNames, columnsError := rows.Columns()
	if columnsError != nil {
		test.Fatal(columnsError)
	}
	for rows.Next() {
		values, targets := make([]sql.NullString, len(columnNames)), make([]any, len(columnNames))
		for columnIndex := range values {
			targets[columnIndex] = &values[columnIndex]
		}
		if scanError := rows.Scan(targets...); scanError != nil {
			test.Fatal(scanError)
		}
		fields := make([]string, 0, len(values))
		for _, value := range values {
			fields = append(fields, value.String)
		}
		rowTexts = append(rowTexts, strings.Join(fields, "|"))
	}
	if rowsError := rows.Err(); rowsError != nil {
		test.Fatal(rowsError)
	}
	return rowTexts
}

// turnOffRoute is the operation that itself refuses the roles that need a second
// factor. They have the permission, so that isn't logged as a missing one.
const turnOffRoute = "POST /api/v1/account/second-factor/turn-off"

// cancelSetupRoute is the operation that has nothing to change, or to audit, for a
// session that isn't setting up an authenticator.
const cancelSetupRoute = "DELETE /api/v1/account/second-factor/setup"

// expectedResult is what a request to a route answers to each kind of caller.
type expectedResult struct {
	route, path, body                  string
	anonymous, viewer, operator, admin int
	// missing is the permission that the 403s are for.
	missing Permission
}

// expectedResults has every operation. It's written by hand: taken from
// routePermissions, a mistake there would be expected here.
func expectedResults(test *testing.T, api wholeAPI) []expectedResult {
	test.Helper()
	zoneID := api.createZone(test, `{"name": "DMZ"}`)
	api.storeRestore(test, "first", testBackupName)
	nasPath := machinePath(api.machineID)
	historyPath := metricAPI{machineAPI: api.machineAPI, machineID: api.machineID}.historyPath("")
	passwordChange := passwordChangeBody(accountstest.Password, "another long password")
	return []expectedResult{
		{"GET /api/v1/setup", setupPath, "", 200, 200, 200, 200, ""},
		// The hub is set up.
		{"POST /api/v1/setup", setupPath, setupBody("wrong", "second", fixturePassword), 409, 409, 409, 409, ""},
		{"POST /api/v1/session", sessionPath, signInBody("viewer", accountstest.Password), 201, 201, 201, 201, ""},
		{"GET /api/v1/session/step", stepPath, "", 200, 200, 200, 200, ""},
		// A session is no help there: they need an unfinished sign-in.
		{"DELETE /api/v1/session/step", stepPath, "", 401, 401, 401, 401, ""},
		{"POST /api/v1/session/step/code", stepCodePath, codeBody("123456"), 401, 401, 401, 401, ""},
		{"POST /api/v1/session/step/password", stepChangePath, newPasswordBody("another long password"), 401, 401, 401, 401, ""},
		{"GET /api/v1/session/step/setup", signInSetupPath, "", 401, 401, 401, 401, ""},
		{"POST /api/v1/session/step/setup/code", signInSetupCodePath, codeBody("123456"), 401, 401, 401, 401, ""},

		{"GET /api/v1/version", "/api/v1/version", "", 401, 200, 200, 200, ""},
		{"GET /api/v1/session", sessionPath, "", 401, 200, 200, 200, ""},
		{"GET /api/v1/screens/{id}", "/api/v1/screens/host?machine=" + api.machineID, "", 401, 200, 200, 200, ""},
		{"GET /api/v1/machines", "/api/v1/machines", "", 401, 200, 200, 200, ""},
		{"GET /api/v1/machines/{id}", nasPath, "", 401, 200, 200, 200, ""},
		{"GET /api/v1/machines/{id}/metrics", historyPath, "", 401, 200, 200, 200, ""},
		{"GET /api/v1/machines/{id}/modules", api.path("modules"), "", 401, 200, 200, 200, ""},
		{"GET /api/v1/machines/{id}/events", api.path("events"), "", 401, 200, 200, 200, ""},
		{"GET /api/v1/modules/{module}", "/api/v1/modules/docker", "", 401, 200, 200, 200, ""},
		{"GET /api/v1/metrics/latest", "/api/v1/metrics/latest?name=core.load_average", "", 401, 200, 200, 200, ""},
		{"GET /api/v1/metrics/thresholds", "/api/v1/metrics/thresholds", "", 401, 200, 200, 200, ""},
		{"GET /api/v1/overview", "/api/v1/overview", "", 401, 200, 200, 200, ""},
		{"GET /api/v1/zones", zonesPath, "", 401, 200, 200, 200, ""},
		{"GET /api/v1/zones/{id}", zonePath(zoneID), "", 401, 200, 200, 200, ""},
		{"GET /api/v1/settings", "/api/v1/settings", "", 401, 200, 200, 200, ""},
		{"GET /api/v1/release", "/api/v1/release", "", 401, 200, 200, 200, ""},
		// Not a WebSocket's handshake, which the live channel itself says.
		{"GET /api/v1/live", liveChannelPath, "", 401, 426, 426, 426, ""},

		{"DELETE /api/v1/session", sessionPath, "", 401, 204, 204, 204, ""},
		{"PUT /api/v1/account/password", accountChangePath, passwordChange, 401, 204, 204, 204, ""},

		{"GET /api/v1/account/second-factor", secondFactorPath, "", 401, 200, 200, 200, ""},
		{"GET /api/v1/account/second-factor/setup", authenticatorSetupPath, "", 401, 200, 200, 200, ""},
		{"POST /api/v1/account/second-factor/turn-on", turnOnPath, passwordEntryBody(accountstest.Password), 401, 204, 409, 409, ""},
		// The Viewer's second factor is off, and the others' code is wrong.
		{"POST /api/v1/account/second-factor/replace", replacePath, recoveryCodeBody(wrongRecoveryCode), 401, 409, 400, 400, ""},
		{cancelSetupRoute, authenticatorSetupPath, "", 401, 204, 204, 204, ""},
		// Nothing is being set up.
		{"POST /api/v1/account/second-factor/setup/code", firstCodePath, codeBody("123456"), 401, 409, 409, 409, ""},
		{"POST /api/v1/account/second-factor/recovery-codes", recoveryCodesPath, recoveryCodeBody(wrongRecoveryCode), 401, 409, 400, 400, ""},
		{turnOffRoute, turnOffPath, codeBody("123456"), 401, 409, 403, 403, ""},

		// Only the first update is accepted while it runs.
		{"POST /api/v1/machines/{id}/update", updatePath(api.updatableID), "", 401, 403, 202, 409, OperateMachines},
		{"POST /api/v1/machines/{id}/modules/{module}/capabilities/{name}", api.path("modules/docker/capabilities/look"), `{}`, 401, 200, 200, 200, ""},
		{"POST /api/v1/machines/{id}/modules/{module}/capabilities/{name}", api.path("modules/docker/capabilities/restart"), `{}`, 401, 403, 200, 200, OperateMachines},

		{"POST /api/v1/machines", "/api/v1/machines", `{"address": "pi", "displayName": "Pi", "platform": "linux"}`, 401, 403, 403, 201, ManageMachines},
		{"PATCH /api/v1/machines/{id}", nasPath, `{"displayName": "Storage"}`, 401, 403, 403, 200, ManageMachines},
		{"POST /api/v1/machines/{id}/token", nasPath + "/token", `{"platform": "docker"}`, 401, 403, 403, 200, ManageMachines},
		{"PUT /api/v1/machines/{id}/modules/{module}", api.path("modules/docker"), `{"enabled": false}`, 401, 403, 403, 200, ManageMachines},

		{"POST /api/v1/zones", zonesPath, `{"name": "Lab"}`, 401, 403, 403, 201, ManageHub},
		{"PATCH /api/v1/zones/{id}", zonePath(zoneID), `{"exposed": true}`, 401, 403, 403, 200, ManageHub},
		{"DELETE /api/v1/zones/{id}", zonePath(zoneID), "", 401, 403, 403, 204, ManageHub},
		{"PATCH /api/v1/settings", "/api/v1/settings", `{"developerMode": true}`, 401, 403, 403, 200, ManageHub},
		{"GET /api/v1/backups", backupsPath, "", 401, 200, 200, 200, ""},
		{createBackupRoute, backupsPath, "", 401, 403, 403, 202, ManageHub},
		// There is no such backup.
		{"POST /api/v1/backups/restore", restorePath, restoreBody(testBackupName, "123456"), 401, 403, 403, 404, ManageHub},
		{"DELETE /api/v1/backups/replaced-data", replacedDataPath, "", 401, 403, 403, 204, ManageHub},
		{"GET /api/v1/restore-notice", restoreNoticePath, "", 401, 200, 200, 200, ""},
		{"DELETE /api/v1/restore-notice/{id}", restoreNoticePath + "/first", "", 401, 403, 403, 204, ManageHub},
	}
}

// AC-10, AC-11: every operation answers each role, and whoever has no session, as
// the table of roles says. What a user changes is audited as theirs. A refusal changes nothing, audits nothing and reads
// nothing of the body; a missing permission is logged with who tried what.
func TestEveryOperationForEveryRole(test *testing.T) {
	const restartRoute = "docker/capabilities/restart"
	for rowIndex := range expectedResults(test, newWholeAPI(test)) {
		// An API for each operation, so that none depends on what another did.
		api := newWholeAPI(test)
		row := expectedResults(test, api)[rowIndex]
		method, _, _ := strings.Cut(row.route, " ")
		users := []accounts.User{
			accountstest.AddUser(test, api.mainDatabase, "viewer", accounts.RoleViewer),
			accountstest.AddUser(test, api.mainDatabase, "operator", accounts.RoleOperator),
			accountstest.AddUser(test, api.mainDatabase, "admin", accounts.RoleAdmin),
		}
		check := func(caller, sessionToken string, wantStatus int) {
			test.Helper()
			storedBefore := api.stored(test)
			response, isBodyRead := api.serveWatched(method, row.path, row.body, sessionToken)
			if response.Code != wantStatus {
				test.Errorf("%s %s answers %s with %d %s, want %d", method, row.path, caller, response.Code, response.Body, wantStatus)
			}
			if wantStatus != http.StatusUnauthorized && wantStatus != http.StatusForbidden {
				return
			}
			checkProblem(test, response, wantStatus)
			if api.stored(test) != storedBefore {
				test.Errorf("%s %s of %s was refused but changed what is stored", method, row.path, caller)
			}
			// Whether a capability is read-only is known only to the registry.
			isRegistrysRefusal := wantStatus == http.StatusForbidden && strings.HasSuffix(row.path, restartRoute)
			isOperationsRefusal := wantStatus == http.StatusForbidden && row.route == turnOffRoute
			if isBodyRead && !isRegistrysRefusal && !isOperationsRefusal {
				test.Errorf("%s %s of %s was refused, but its body was read", method, row.path, caller)
			}
		}
		check("nobody", "", row.anonymous)
		if method == http.MethodGet {
			if response, _ := api.serveWatched(http.MethodHead, row.path, "", ""); response.Code != row.anonymous {
				test.Errorf("HEAD %s answers nobody with %d, want %d", row.path, response.Code, row.anonymous)
			}
		}
		for userIndex, wantStatus := range []int{row.viewer, row.operator, row.admin} {
			user := users[userIndex]
			signIn := api.signInAs(test, user)
			if row.route == cancelSetupRoute {
				api.startSetup(test, signIn.Session)
			}
			auditedCount := len(api.auditRecords(test))
			check(user.Username, signIn.Token, wantStatus)
			if row.route == createBackupRoute {
				api.waitUntilIdle(test) // a backup is audited when it's made
			}
			isWrite := row.missing != "" || method != http.MethodGet && routePermissions[row.route] == OwnAccount
			if isWrite && wantStatus < 300 {
				api.checkActor(test, auditedCount, signIn.Session, row)
			}
			if wantStatus == http.StatusForbidden && row.missing != "" {
				checkRefusalLogged(test, api.logs.String(), signIn.Session, row)
			}
		}
		if test.Failed() {
			return
		}
	}
}

// startSetup starts the setup of an authenticator for the session: the first one of a
// Viewer, or a replacement.
func (api wholeAPI) startSetup(test *testing.T, session accounts.Session) {
	test.Helper()
	testContext := context.Background()
	if session.User.Role == accounts.RoleViewer {
		if startError := api.accountStore.StartTurningOn(testContext, session, accountstest.Password, "192.0.2.44"); startError != nil {
			test.Fatal(startError)
		}
		return
	}
	code, detail := accounts.ParseCode(accounts.CodeFromRecovery, accountstest.NewRecoveryCode(test, api.mainDatabase, session.User))
	if startError := api.accountStore.StartReplacing(testContext, session, code, "192.0.2.44"); startError != nil {
		test.Fatal(detail, startError)
	}
}

// checkActor checks that everything audited after the first skippedCount entries has
// the session's user as its actor, and that there is something.
func (api wholeAPI) checkActor(test *testing.T, skippedCount int, session accounts.Session, row expectedResult) {
	test.Helper()
	entries := api.auditRecords(test)[skippedCount:]
	if len(entries) == 0 {
		test.Errorf("%s isn't audited", row.route)
	}
	for _, entry := range entries {
		if entry.ActorType != audit.ActorUser || entry.ActorID != session.User.ID || entry.ActorName != session.User.Username ||
			entry.SessionID != session.ID || entry.SourceIP != "192.0.2.1" {
			test.Errorf("%s is audited as %+v, want it by %+v from 192.0.2.1", row.route, entry, session)
		}
	}
}

// AC-10: an operation that nobody is known to have asked for fails and changes
// nothing, should a request ever get past the checks.
func TestAnOperationWithoutACallerFails(test *testing.T) {
	api := newWholeAPI(test)
	unguarded := HandlerFromMux(NewStrictHandler(api.operations, nil), http.NewServeMux())
	for _, row := range expectedResults(test, api) {
		if row.missing == "" {
			continue
		}
		method, _, _ := strings.Cut(row.route, " ")
		storedBefore, callCount := api.stored(test), len(api.dialer.calls)
		request := newRequestWithoutSession(method, row.path, strings.NewReader(row.body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		unguarded.ServeHTTP(response, request)
		if response.Code != http.StatusInternalServerError || api.stored(test) != storedBefore || len(api.dialer.calls) != callCount {
			test.Errorf("without a session %s answers %d %s, or changes something; want it to fail", row.route, response.Code, response.Body)
		}
	}
}

// checkRefusalLogged checks that the hub's log has who tried which route without
// which permission, and names the user by their ID only (m2/hub-image AC-3).
func checkRefusalLogged(test *testing.T, logs string, session accounts.Session, row expectedResult) {
	test.Helper()
	for line := range strings.Lines(logs) {
		var entry map[string]any
		if decodeError := json.Unmarshal([]byte(line), &entry); decodeError != nil {
			test.Fatal(decodeError)
		}
		if entry["permission"] == nil {
			continue
		}
		method, route, _ := strings.Cut(row.route, " ")
		if strings.Contains(line, fmt.Sprintf("%q", session.User.Username)) {
			test.Errorf("logged %v, which has the username", entry)
		}
		if entry["level"] != "WARN" || entry["user_id"] != session.User.ID || entry["session_id"] != session.ID ||
			entry["method"] != method || entry["route"] != route || entry["permission"] != string(row.missing) {
			test.Errorf("logged %v, want the user, the session, the route %s and the permission %s", entry, row.route, row.missing)
		}
		return
	}
	test.Errorf("the refusal of %s isn't in the log:\n%s", row.route, logs)
}

// routeRecorder is a router that only takes down the patterns it's given.
type routeRecorder struct {
	*http.ServeMux
	patterns map[string]bool
}

func (recorder routeRecorder) HandleFunc(pattern string, _ func(http.ResponseWriter, *http.Request)) {
	recorder.patterns[pattern] = true
}

// AC-10: the operations of the contract and the live channel are what the table of
// permissions has, and what TestEveryOperationForEveryRole goes through.
func TestEveryRouteHasItsPermission(test *testing.T) {
	recorder := routeRecorder{ServeMux: http.NewServeMux(), patterns: map[string]bool{liveChannelRoute: true}}
	HandlerFromMux(NewStrictHandler(operations{}, nil), recorder)
	registered := slices.Sorted(maps.Keys(recorder.patterns))
	if listed := slices.Sorted(maps.Keys(routePermissions)); !slices.Equal(listed, registered) {
		test.Errorf("the table has the routes\n%q\nwant\n%q", listed, registered)
	}
	testedRoutes := map[string]bool{}
	for _, row := range expectedResults(test, newWholeAPI(test)) {
		testedRoutes[row.route] = true
	}
	if tested := slices.Sorted(maps.Keys(testedRoutes)); !slices.Equal(tested, registered) {
		test.Errorf("tested are the routes\n%q\nwant\n%q", tested, registered)
	}
}

// The lines of api/openapi.yaml that say which refusals each operation declares. The
// contract is YAML, but always writes these the same way, which this reads without a
// YAML parser (and without one more dependency).
var (
	contractPathLine    = regexp.MustCompile(`^  (/api/\S+):$`)
	contractMethodLine  = regexp.MustCompile(`^    (get|put|post|patch|delete):$`)
	contractRefusalLine = regexp.MustCompile(`^        "(401|403)":$`)
	contractAnswerLine  = regexp.MustCompile(`^          \$ref: "#/components/responses/(\w+)"$`)
)

// declaredRefusals returns, for the route of each operation in api/openapi.yaml, the
// shared responses that it declares by the status 401 or 403.
func declaredRefusals(test *testing.T) map[string]map[string]string {
	test.Helper()
	contract, readError := os.ReadFile("../../../api/openapi.yaml")
	if readError != nil {
		test.Fatal(readError)
	}
	refusals := map[string]map[string]string{}
	path, route := "", ""
	refusalStatus := "" // that of the line before
	for line := range strings.Lines(string(contract)) {
		line = strings.TrimSuffix(line, "\n")
		if refusalStatus != "" {
			answer := contractAnswerLine.FindStringSubmatch(line)
			if answer == nil {
				test.Fatalf("the %s of %s isn't a shared response but %q", refusalStatus, route, line)
			}
			refusals[route][refusalStatus] = answer[1]
			refusalStatus = ""
		} else if match := contractPathLine.FindStringSubmatch(line); match != nil {
			path = match[1]
		} else if match := contractMethodLine.FindStringSubmatch(line); match != nil {
			route = fmt.Sprintf("%s %s", strings.ToUpper(match[1]), path)
			refusals[route] = map[string]string{}
		} else if match := contractRefusalLine.FindStringSubmatch(line); match != nil {
			refusalStatus = match[1]
		}
	}
	return refusals
}

// m2/accounts-and-sessions, leftovers: the contract declares a 401 for exactly the
// operations that need a session, and a 403 for exactly those that not every role may
// use, as the table of permissions has them.
func TestTheContractDeclaresTheRefusalsOfTheTable(test *testing.T) {
	// Besides turnOffRoute the one operation that may need more than its route: it
	// depends on the capability.
	const capabilityRoute = "POST /api/v1/machines/{id}/modules/{module}/capabilities/{name}"
	declared := declaredRefusals(test)
	for route := range declared {
		if _, isListed := routePermissions[route]; !isListed {
			test.Errorf("the contract has %s, which the table of permissions doesn't", route)
		}
	}
	for route, permission := range routePermissions {
		if route == liveChannelRoute {
			continue // a WebSocket, which the contract leaves to live.schema.json
		}
		wantUnauthorized, wantForbidden := "", "" // the shared responses, "" for none
		if permission != publicAccess {
			wantUnauthorized = "NotSignedIn"
			isRefusedToSome := route == capabilityRoute || route == turnOffRoute
			for role := range rolePermissions {
				isRefusedToSome = isRefusedToSome || permission != signInStepAccess && !mayUse(accounts.User{Role: role}, permission)
			}
			if isRefusedToSome {
				wantForbidden = "NotPermitted"
			}
		}
		refusals, isDeclared := declared[route]
		if !isDeclared {
			test.Errorf("the contract doesn't have %s, which the table of permissions does", route)
			continue
		}
		// These two are all that declaredRefusals reads, so a surplus one differs too.
		if refusals["401"] != wantUnauthorized || refusals["403"] != wantForbidden {
			test.Errorf("the contract declares the 401 %q and the 403 %q for %s, want %q and %q", refusals["401"], refusals["403"], route, wantUnauthorized, wantForbidden)
		}
	}
}

// Decisions: without a session, a route that isn't public refuses a body of any size
// before it reads any of it, and one that is public a body declared over 16 KiB. The
// others take one of up to 1 MiB, also where another method of the path is public.
func TestNothingOfABodyIsReadWithoutASession(test *testing.T) {
	const overPublicLimit, overLimit = 16*1024 + 1, 1024*1024 + 1
	api := newWholeAPI(test)
	for _, row := range expectedResults(test, api) {
		method, _, _ := strings.Cut(row.route, " ")
		check := func(bodyBytes int, declaredBytes int64, wantStatus int, wantDetail string) {
			test.Helper()
			response, isBodyRead := api.serveWithLength(method, row.path, strings.Repeat("a", bodyBytes), declaredBytes, "")
			if detail := checkProblem(test, response, wantStatus); !strings.Contains(detail, wantDetail) {
				test.Errorf("%s with %d bytes, declared as %d, is answered with %q, want it to have %q", row.route, bodyBytes, declaredBytes, detail, wantDetail)
			}
			if isBodyRead {
				test.Errorf("%s with %d bytes, declared as %d, was refused, but its body was read", row.route, bodyBytes, declaredBytes)
			}
		}
		if row.anonymous != http.StatusUnauthorized {
			check(overPublicLimit, overPublicLimit, http.StatusRequestEntityTooLarge, "16 KiB")
			continue
		}
		if routePermissions[row.route] == signInStepAccess {
			check(overPublicLimit, overPublicLimit, http.StatusRequestEntityTooLarge, "16 KiB")
			check(overPublicLimit, -1, http.StatusUnauthorized, "")
			continue
		}
		check(overPublicLimit, overPublicLimit, http.StatusUnauthorized, "")
		check(overPublicLimit, -1, http.StatusUnauthorized, "")
		check(overLimit, overLimit, http.StatusRequestEntityTooLarge, "1 MiB")
		check(overLimit, -1, http.StatusUnauthorized, "")
	}
}

// Decisions: being public in the table is all it takes for a route to have the
// smaller limit on bodies, declared or not.
func TestANewPublicRouteHasTheSmallerLimitOnBodies(test *testing.T) {
	const route, path, wantLimit = "POST /api/v1/made-up/{id}", "/api/v1/made-up/one", 16 * 1024
	routePermissions[route] = publicAccess
	defer delete(routePermissions, route)
	routes := guardedRoutes{mux: http.NewServeMux(), logger: slog.New(slog.DiscardHandler)}
	var readBytes int
	var readError error
	routes.HandleFunc(route, func(_ http.ResponseWriter, request *http.Request) {
		var content []byte
		content, readError = io.ReadAll(request.Body)
		readBytes = len(content)
	})
	handler := limitRequestBodies(routes, routes)
	request := newRequestWithoutSession(http.MethodPost, path, strings.NewReader(strings.Repeat("a", wantLimit+1)))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	checkProblem(test, response, http.StatusRequestEntityTooLarge)
	if readBytes != 0 {
		test.Errorf("%d bytes of a body declared over the limit were read", readBytes)
	}

	request.ContentLength = -1
	handler.ServeHTTP(httptest.NewRecorder(), request)
	if _, isTooLarge := errors.AsType[*http.MaxBytesError](readError); !isTooLarge || readBytes != wantLimit {
		test.Errorf("reading an undeclared one gave %d bytes and %v, want %d and *http.MaxBytesError", readBytes, readError, wantLimit)
	}
}

// Decisions: a route that isn't in the table refuses everyone, an admin too, and is
// logged as an error.
func TestARouteWithoutAPermissionRefusesEveryone(test *testing.T) {
	var logs bytes.Buffer
	routes := guardedRoutes{mux: http.NewServeMux(), logger: slog.New(slog.NewJSONHandler(&logs, nil))}
	routes.HandleFunc("POST /api/v1/unlisted", func(http.ResponseWriter, *http.Request) { test.Error("the handler was called") })
	handler := logRequests(slog.New(slog.DiscardHandler), routes, fixtureUI, rememberSession(fixtureSessions{}, problemErrorHandlers{logger: routes.logger}, routes))

	response := httptest.NewRecorder()
	handler.ServeHTTP(response, newRequestWithoutSession(http.MethodPost, "/api/v1/unlisted", nil))
	checkProblem(test, response, http.StatusUnauthorized)
	if logs.Len() != 0 {
		test.Errorf("a request without a session is logged as an error: %s", logs.String())
	}
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, newRequest(http.MethodPost, "/api/v1/unlisted", nil))
	checkProblem(test, response, http.StatusForbidden)
	if logged := logs.String(); !strings.Contains(logged, `"level":"ERROR"`) || !strings.Contains(logged, "POST /api/v1/unlisted") {
		test.Errorf("logged %q, want an error with the route", logged)
	}
}

// AC-10: a user has the permissions of the role they have now, not of the one they
// signed in with, and one with a role that the hub doesn't know has none.
func TestAChangedRoleCountsFromTheNextRequest(test *testing.T) {
	api := newWholeAPI(test)
	user := accountstest.AddUser(test, api.mainDatabase, "admin", accounts.RoleAdmin)
	sessionToken := api.signInAs(test, user).Token
	createZone := func(name string, wantStatus int) {
		test.Helper()
		response, _ := api.serveWatched(http.MethodPost, zonesPath, fmt.Sprintf(`{"name": %q}`, name), sessionToken)
		if response.Code != wantStatus {
			test.Errorf("creating %s answers %d, want %d", name, response.Code, wantStatus)
		}
	}
	createZone("Lab", http.StatusCreated)
	setRole := func(role accounts.Role) {
		test.Helper()
		if _, updateError := api.mainDatabase.ExecContext(context.Background(), "UPDATE users SET role = ?", role); updateError != nil {
			test.Fatal(updateError)
		}
	}
	setRole(accounts.RoleOperator)
	createZone("Attic", http.StatusForbidden)
	response, _ := api.serveWatched(http.MethodGet, sessionPath, "", sessionToken)
	wantPermissions := []any{"read", "ownAccount", "operateMachines"}
	if fields := jsonFields(test, response, http.StatusOK); !slices.Equal(fields["permissions"].([]any), wantPermissions) {
		test.Errorf("the session's permissions are %v, want %v", fields["permissions"], wantPermissions)
	}
	setRole("janitor")
	response, _ = api.serveWatched(http.MethodGet, sessionPath, "", sessionToken)
	checkProblem(test, response, http.StatusForbidden)
	// Signing in is the one answer that lists the permissions of such a user.
	signInToken := cookieValue(test, api.serveSignedOut(http.MethodPost, sessionPath, signInBody(user.Username, accountstest.Password), ""), signInCookieName)
	response = api.serveSignedOut(http.MethodPost, stepCodePath, recoveryCodeBody(accountstest.NewRecoveryCode(test, api.mainDatabase, user)), signInToken)
	if body := response.Body.String(); response.Code != http.StatusCreated || !strings.Contains(body, `"permissions":[]`) {
		test.Errorf("signing in with an unknown role answers %d %s, want 201 with an empty list of permissions", response.Code, body)
	}
	if mayUse(accounts.User{Role: "janitor"}, Read) || mayUse(accounts.User{}, Read) {
		test.Error("an unknown role has a permission")
	}
	if mayUse(fixtureSession.User, publicAccess) || mayUse(fixtureSession.User, signInStepAccess) {
		test.Error("a role has the permission of public routes or of the steps of signing in")
	}
}

// Decisions: the checks come in the settled order, so each says nothing about what a
// later one would find.
func TestTheChecksComeInOrder(test *testing.T) {
	api := newWholeAPI(test)
	viewerToken := api.signInAs(test, accountstest.AddUser(test, api.mainDatabase, "viewer", accounts.RoleViewer)).Token
	adminToken := api.signInAs(test, accountstest.AddUser(test, api.mainDatabase, "admin", accounts.RoleAdmin)).Token
	const unknownPath = "/api/v1/nothing-here"
	for _, step := range []struct {
		name, host, origin, sessionToken, method, path string
		bodyBytes                                      int
		wantStatus                                     int
		wantDetail                                     string
	}{
		{"a foreign Host", "attacker.example", "https://attacker.example", "", "POST", unknownPath, maxRequestBodyBytes + 1, 403, "The Host header"},
		{"a large body", "", "https://attacker.example", "", "POST", unknownPath, maxRequestBodyBytes + 1, 413, ""},
		{"a foreign origin", "", "https://attacker.example", "", "POST", unknownPath, 1, 403, "origin"},
		{"no session", "", "", "", "POST", unknownPath, 1, 401, ""},
		{"no session, another method", "", "", "", "PUT", zonesPath, 1, 401, ""},
		{"an unknown path", "", "", viewerToken, "POST", unknownPath, 1, 404, ""},
		{"another method", "", "", viewerToken, "PUT", zonesPath, 1, 405, ""},
		{"no permission", "", "", viewerToken, "POST", zonesPath, 1, 403, "Your role"},
		{"an invalid body", "", "", adminToken, "POST", zonesPath, 1, 400, ""},
	} {
		request := newRequestWithoutSession(step.method, step.path, strings.NewReader(strings.Repeat("x", step.bodyBytes)))
		request.Header.Set("Content-Type", "application/json")
		if step.host != "" {
			request.Host = step.host
		}
		if step.origin != "" {
			request.Header.Set("Origin", step.origin)
		}
		if step.sessionToken != "" {
			setSessionToken(request, step.sessionToken)
		}
		response := httptest.NewRecorder()
		api.handler.ServeHTTP(response, request)
		if detail := checkProblem(test, response, step.wantStatus); !strings.Contains(detail, step.wantDetail) {
			test.Errorf("%s is answered with %q, want it to have %q", step.name, detail, step.wantDetail)
		}
	}
}

// AC-10: no other way to write a path or a method reaches an operation, each of
// which panics when it's called, or leads to one with a redirect.
func TestNoSpellingGetsPastTheChecks(test *testing.T) {
	paths := []string{
		"/api/v1/machines/", "/api/v1//machines", "//api/v1/machines", "/api/v1/./machines", "/api/v1/setup/../machines", "/api/v1/setup/..%2Fmachines",
		"/api/v1/setup%2F..%2Fmachines", "/api%2Fv1%2Fmachines", "/%61pi/v1/machines", "/api/v1/%6Dachines", "/API/v1/machines", "/api/V1/machines",
		"/api/v1/machines;setup", "/api/v1/machines%00", "/api/v1/machines%20", "/api/v1/machines?/api/v1/setup", "/api/v1/machines/%2E%2E/setup",
		`/api/v1\machines`, "/api/v1/setup/", "/api/v1/live", "/hosts/../api/v1/machines",
	}
	for _, path := range paths {
		for _, method := range []string{"GET", "HEAD", "POST", "get", "PATCH", "OPTIONS", "TRACE", "CONNECT", "ANY"} {
			request := newRequestWithoutSession(http.MethodPost, "/", strings.NewReader(`{}`))
			request.Method = method
			target, parseError := request.URL.Parse(path)
			if strings.HasPrefix(path, "//") {
				target, parseError = request.URL.Parse("/")
				target.Path = path
			}
			if parseError != nil {
				test.Fatal(parseError)
			}
			request.URL = target
			request.Header.Set("X-HTTP-Method-Override", "GET")
			request.Header.Set("X-Original-URL", "/api/v1/setup")
			response, _ := serve(panickingOperations{}, request)
			isPage := response.Code == http.StatusOK && (response.Body.String() == fixtureIndex || method == "HEAD")
			if response.Code == http.StatusInternalServerError || response.Code < 400 && !isPage {
				test.Errorf("%s %s answers %d %s", method, path, response.Code, response.Body)
			}
		}
	}
}

// Decisions: no answer under /api/ may be kept by a browser or a cache, whatever it
// is, and the UI's files still may.
func TestNoAnswerOfTheAPIIsStored(test *testing.T) {
	foreignHost := newRequest(http.MethodGet, "/api/v1/version", nil)
	foreignHost.Host = "attacker.example"
	crossOrigin := newRequest(http.MethodPost, zonesPath, nil)
	crossOrigin.Header.Set("Origin", "https://attacker.example")
	for _, testCase := range []struct {
		api        StrictServerInterface
		request    *http.Request
		wantStatus int
	}{
		{operations{}, newRequest(http.MethodGet, "/api/v1/version", nil), 200},
		{operations{}, newRequestWithoutSession(http.MethodGet, "/api/v1/version", nil), 401},
		{operations{}, newRequest(http.MethodGet, "/api/v1/nothing-here", nil), 404},
		{operations{}, newRequest(http.MethodGet, "/api", nil), 404},
		{operations{}, newRequestWithoutSession(http.MethodGet, "/api", nil), 401},
		{operations{}, newRequest(http.MethodPost, "/api/v1/version", nil), 405},
		{operations{}, newRequest(http.MethodPost, zonesPath, strings.NewReader("x")), 400},
		{operations{}, newRequest(http.MethodPost, zonesPath, bytes.NewReader(make([]byte, maxRequestBodyBytes+1))), 413},
		{operations{}, foreignHost, 403},
		{operations{}, crossOrigin, 403},
		{failingOperations{}, newRequest(http.MethodGet, "/api/v1/version", nil), 500},
		{panickingOperations{}, newRequest(http.MethodGet, "/api/v1/version", nil), 500},
	} {
		response, _ := serve(testCase.api, testCase.request)
		if policies := response.Header().Values("Cache-Control"); response.Code != testCase.wantStatus || !slices.Equal(policies, []string{"no-store"}) {
			test.Errorf("%s %s answers %d with Cache-Control %q, want %d with no-store",
				testCase.request.Method, testCase.request.URL.Path, response.Code, policies, testCase.wantStatus)
		}
	}
}

// AC-10: an agent that no longer declares a capability as read-only, or a module
// that is replaced by one that doesn't, is believed from its next report on.
func TestReadOnlyIsWhatTheLatestReportSays(test *testing.T) {
	api := newWholeAPI(test)
	viewerToken := api.signInAs(test, accountstest.AddUser(test, api.mainDatabase, "viewer", accounts.RoleViewer)).Token
	lookPath := api.path("modules/docker/capabilities/look")
	if response, _ := api.serveWatched(http.MethodPost, lookPath, `{}`, viewerToken); response.Code != http.StatusOK {
		test.Errorf("the read-only capability answers %d %s, want 200", response.Code, response.Body)
	}
	api.dialer.report = agents.ModuleReport{Statuses: api.dialer.report.Statuses}
	callCount := len(api.dialer.calls)
	response, _ := api.serveWatched(http.MethodPost, lookPath, `{}`, viewerToken)
	checkProblem(test, response, http.StatusForbidden)
	if len(api.dialer.calls) != callCount {
		test.Error("the refused call was sent to the agent")
	}
}
