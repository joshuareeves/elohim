package httpserver

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"elohim/internal/hub/accounts/accountstest"
	"elohim/internal/hub/agents"
)

// Tests for spec m2/accounts-and-sessions, task h: the hub's databases have a
// limited number of connections. AC numbers refer to it.

// holdConnections takes count connections of pool, and returns them with what
// gives them back.
func holdConnections(test *testing.T, pool *sql.DB, count int) (held []*sql.Conn, release func()) {
	test.Helper()
	held = make([]*sql.Conn, 0, count)
	for range count {
		connection, connectError := pool.Conn(context.Background())
		if connectError != nil {
			test.Fatal(connectError)
		}
		held = append(held, connection)
	}
	return held, func() {
		for _, connection := range held {
			if closeError := connection.Close(); closeError != nil {
				test.Error(closeError)
			}
		}
	}
}

// waitForWaiting waits until count requests in all have had to wait for a
// connection of pool.
func waitForWaiting(test *testing.T, pool *sql.DB, count int64) {
	test.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		if pool.Stats().WaitCount >= count {
			return
		}
	}
	test.Fatalf("%d requests waited for a connection, want %d", pool.Stats().WaitCount, count)
}

// AC-7, AC-10: no operation in the table of permissions needs a second connection of a database while it holds one:
// each succeeds with a single one. One that did need two would wait for others
// that do as well, forever, once all connections are taken.
func TestEveryOperationNeedsOneConnectionAtATime(test *testing.T) {
	api := newWholeAPI(test)
	_, insertError := api.mainDatabase.ExecContext(context.Background(),
		"INSERT INTO machine_modules (machine_id, module_id, enabled, config, revision) VALUES (?, 'diagnostics', 1, '{}', 1)", api.machineID)
	if insertError != nil {
		test.Fatal(insertError)
	}
	setupToken, issueError := api.accountStore.IssueSetupToken(context.Background())
	if issueError != nil {
		test.Fatal(issueError)
	}
	// Which routes the test hasn't been through yet, by the patterns of the table.
	routes, uncalledRoutes := http.NewServeMux(), map[string]bool{}
	for route := range routePermissions {
		routes.Handle(route, http.NotFoundHandler())
		uncalledRoutes[route] = true
	}
	api.mainDatabase.SetMaxOpenConns(1)
	api.auditDatabase.SetMaxOpenConns(1)

	var sessionToken string // empty until setup has signed the admin in
	var signInToken string  // of the unfinished sign-in, or empty
	send := func(method, path, body string, wantStatus int) *httptest.ResponseRecorder {
		test.Helper()
		// Only so that a request that waits for itself fails.
		timeoutContext, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		request := newRequestWithoutSession(method, path, strings.NewReader(body)).WithContext(timeoutContext)
		request.Header.Set("Content-Type", "application/json")
		if sessionToken != "" {
			setSessionToken(request, sessionToken)
			request.Header.Set(userPresentHeader, userPresentValue)
		}
		if signInToken != "" {
			addCookie(request, signInCookieName, signInToken)
		}
		_, route := routes.Handler(request)
		delete(uncalledRoutes, route)
		api.logs.Reset()
		response := httptest.NewRecorder()
		api.handler.ServeHTTP(response, request)
		if response.Code != wantStatus {
			test.Errorf("%s %s answers %d, want %d; logged %s", method, path, response.Code, wantStatus, api.logs.String())
		}
		return response
	}
	send(http.MethodGet, setupPath, "", http.StatusOK)
	send(http.MethodGet, sessionPath, "", http.StatusUnauthorized)
	send(http.MethodPost, setupPath, setupBody("wrong", "admin", fixturePassword), http.StatusBadRequest) // audited too
	signInToken = cookieValue(test, send(http.MethodPost, setupPath, setupBody(setupToken, "admin", fixturePassword), http.StatusOK), signInCookieName)
	send(http.MethodPost, setupPath, setupBody(setupToken, "second", fixturePassword), http.StatusConflict)
	send(http.MethodGet, stepPath, "", http.StatusOK)
	send(http.MethodPost, stepCodePath, recoveryCodeBody(wrongRecoveryCode), http.StatusConflict)
	firstKey := decodeResponse[AuthenticatorSetup](test, send(http.MethodGet, signInSetupPath, "", http.StatusOK)).Key
	send(http.MethodPost, signInSetupCodePath, codeBody(accountstest.WrongAuthenticatorCode(test, firstKey, api.current)), http.StatusBadRequest) // audited too
	signedInResponse := send(http.MethodPost, signInSetupCodePath, codeBody(accountstest.AuthenticatorCode(test, firstKey, api.current)), http.StatusCreated)
	sessionToken, signInToken = cookieValue(test, signedInResponse, sessionCookieName), ""
	recoveryCodes := jsonFields(test, signedInResponse, http.StatusCreated)["recoveryCodes"].([]any)
	nextRecoveryCode := func() string {
		body := recoveryCodeBody(recoveryCodes[0].(string))
		recoveryCodes = recoveryCodes[1:]
		return body
	}
	// signIn signs the admin in with this password, and ends the session of before.
	signIn := func(password string) {
		test.Helper()
		signInToken = cookieValue(test, send(http.MethodPost, sessionPath, signInBody("admin", password), http.StatusOK), signInCookieName)
		sessionToken = cookieValue(test, send(http.MethodPost, stepCodePath, nextRecoveryCode(), http.StatusCreated), sessionCookieName)
	}
	send(http.MethodGet, sessionPath, "", http.StatusOK)
	api.current = api.current.Add(time.Minute) // so that the next request's use is stored
	send(http.MethodGet, sessionPath, "", http.StatusOK)

	zoneID, isText := jsonFields(test, send(http.MethodPost, zonesPath, `{"name": "DMZ"}`, http.StatusCreated), http.StatusCreated)["id"].(string)
	if !isText {
		test.Fatal("the new zone has no ID")
	}
	nasPath := machinePath(api.machineID)
	send(http.MethodPatch, zonePath(zoneID), `{"name": "Exposed", "exposed": true}`, http.StatusOK)
	send(http.MethodPatch, nasPath, fmt.Sprintf(`{"displayName": "Storage", "zoneId": "%s"}`, zoneID), http.StatusOK)
	send(http.MethodPost, "/api/v1/machines",
		fmt.Sprintf(`{"address": "pi", "displayName": "Pi", "platform": "linux", "zoneId": "%s"}`, zoneID), http.StatusCreated)
	send(http.MethodPost, nasPath+"/token", `{"platform": "docker"}`, http.StatusOK)
	send(http.MethodPost, updatePath(api.updatableID), "", http.StatusAccepted)
	send(http.MethodPost, updatePath(api.machineID), "", http.StatusConflict) // refused, which is audited too
	send(http.MethodPut, api.path("modules/docker"), `{"enabled": true, "config": {"note": "a"}}`, http.StatusOK)
	api.dialer.report.Statuses = []agents.ModuleStatus{{ID: "docker", State: agents.ModuleStateRunning, Revision: 2}}
	send(http.MethodPost, api.path("modules/docker/capabilities/restart"), `{}`, http.StatusOK)
	send(http.MethodPatch, "/api/v1/settings", `{"developerMode": true, "hubAddress": "192.0.2.10"}`, http.StatusOK)
	send(http.MethodPatch, "/api/v1/settings", `{"developerMode": false}`, http.StatusOK)
	for _, path := range []string{
		"/api/v1/machines", nasPath, api.path("modules"), api.path("events"), "/api/v1/screens/host?machine=" + api.machineID,
		"/api/v1/modules/docker", "/api/v1/overview", "/api/v1/metrics/latest?name=core.load_average",
		metricAPI{machineAPI: api.machineAPI, machineID: api.machineID}.historyPath(""),
		zonesPath, zonePath(zoneID), "/api/v1/settings", "/api/v1/release", "/api/v1/version", "/api/v1/metrics/thresholds",
	} {
		send(http.MethodGet, path, "", http.StatusOK)
	}
	send(http.MethodDelete, zonePath(zoneID), "", http.StatusNoContent)
	api.storeRestore(test, "first", testBackupName)
	send(http.MethodGet, restoreNoticePath, "", http.StatusOK)
	send(http.MethodDelete, restoreNoticePath+"/other", "", http.StatusNotFound)
	send(http.MethodDelete, restoreNoticePath+"/first", "", http.StatusNoContent)

	const newPassword = "another long password"
	signIn(fixturePassword)
	send(http.MethodPut, accountChangePath, passwordChangeBody("wrong", newPassword), http.StatusBadRequest)
	send(http.MethodPut, accountChangePath, passwordChangeBody(fixturePassword, newPassword), http.StatusNoContent)
	hub := api.serveLive(test)
	connection, answer := dialLiveAs(test, hub, "https://"+hub.address, sessionToken)
	if connection == nil {
		test.Fatalf("the live channel answers %d %s", answer.status, answer.body)
	}
	delete(uncalledRoutes, liveChannelRoute)
	checkLiveRoundTrip(test, hub, connection)
	send(http.MethodDelete, sessionPath, "", http.StatusNoContent)
	checkLiveEnd(test, connection)
	sessionToken = ""
	for range 4 { // the username's second to fifth failures, the last of which begins a wait
		send(http.MethodPost, sessionPath, signInBody("admin", "wrong"), http.StatusBadRequest)
	}
	send(http.MethodPost, sessionPath, signInBody("admin", newPassword), http.StatusTooManyRequests)
	// newRequest's address.
	if allowError := api.accountStore.AllowSignIns(context.Background(), "192.0.2.1"); allowError != nil {
		test.Fatal(allowError)
	}
	send(http.MethodPost, sessionPath, signInBody("admin", "wrong"), http.StatusBadRequest)
	signIn(newPassword)
	api.current = api.current.Add(time.Hour)

	send(http.MethodGet, secondFactorPath, "", http.StatusOK)
	send(http.MethodPost, replacePath, nextRecoveryCode(), http.StatusNoContent)
	send(http.MethodDelete, authenticatorSetupPath, "", http.StatusNoContent)
	send(http.MethodPost, replacePath, nextRecoveryCode(), http.StatusNoContent)
	key := shownKey(test, send(http.MethodGet, authenticatorSetupPath, "", http.StatusOK))
	send(http.MethodPost, firstCodePath, codeBody(accountstest.WrongAuthenticatorCode(test, key, api.current)), http.StatusBadRequest) // audited too
	send(http.MethodPost, firstCodePath, codeBody(accountstest.AuthenticatorCode(test, key, api.current)), http.StatusOK)
	recoveryCodes = jsonFields(test, send(http.MethodPost, recoveryCodesPath, nextRecoveryCode(), http.StatusOK), http.StatusOK)["recoveryCodes"].([]any)
	send(http.MethodPost, turnOffPath, recoveryCodeBody(wrongRecoveryCode), http.StatusForbidden)

	api.current = api.current.Add(time.Minute) // so that the app shows a code that wasn't used yet
	send(http.MethodPost, backupsPath, "", http.StatusAccepted)
	api.waitUntilIdle(test)
	backups := decodeResponse[Backups](test, send(http.MethodGet, backupsPath, "", http.StatusOK)).Backups
	if len(backups) != 1 {
		test.Fatalf("the hub has the backups %+v, want one", backups)
	}
	send(http.MethodDelete, replacedDataPath, "", http.StatusNoContent)
	send(http.MethodPost, restorePath, restoreBody(backups[0].Name, accountstest.WrongAuthenticatorCode(test, key, api.current)), http.StatusBadRequest) // audited too
	send(http.MethodPost, restorePath, restoreBody(backups[0].Name, accountstest.AuthenticatorCode(test, key, api.current)), http.StatusAccepted)

	send(http.MethodGet, stepPath, "", http.StatusOK)
	signInToken = cookieValue(test, send(http.MethodPost, sessionPath, signInBody("admin", newPassword), http.StatusOK), signInCookieName)
	send(http.MethodGet, stepPath, "", http.StatusOK)
	send(http.MethodDelete, stepPath, "", http.StatusNoContent)
	signInToken = cookieValue(test, send(http.MethodPost, sessionPath, signInBody("admin", newPassword), http.StatusOK), signInCookieName)
	for range 5 { // the last of them begins a wait
		send(http.MethodPost, stepCodePath, recoveryCodeBody(wrongRecoveryCode), http.StatusBadRequest)
	}
	send(http.MethodPost, stepCodePath, recoveryCodeBody(wrongRecoveryCode), http.StatusTooManyRequests)
	send(http.MethodGet, signInSetupPath, "", http.StatusConflict)
	send(http.MethodGet, stepPath, "", http.StatusOK)
	if allowError := api.accountStore.AllowSignIns(context.Background(), "192.0.2.1"); allowError != nil {
		test.Fatal(allowError)
	}
	send(http.MethodPost, stepCodePath, recoveryCodeBody(wrongRecoveryCode), http.StatusBadRequest)
	send(http.MethodGet, stepPath, "", http.StatusOK)
	sessionToken = cookieValue(test, send(http.MethodPost, stepCodePath, nextRecoveryCode(), http.StatusCreated), sessionCookieName)
	if _, updateError := api.mainDatabase.ExecContext(context.Background(), "UPDATE users SET role = 'viewer'"); updateError != nil {
		test.Fatal(updateError)
	}
	send(http.MethodPost, turnOffPath, nextRecoveryCode(), http.StatusNoContent)
	send(http.MethodPost, turnOnPath, passwordEntryBody("wrong"), http.StatusBadRequest) // audited too
	send(http.MethodPost, turnOnPath, passwordEntryBody(newPassword), http.StatusNoContent)
	key = shownKey(test, send(http.MethodGet, authenticatorSetupPath, "", http.StatusOK))
	shownRecoveryCodes(test, send(http.MethodPost, firstCodePath, codeBody(accountstest.AuthenticatorCode(test, key, api.current)), http.StatusOK))

	reset, resetError := api.accountStore.ResetPassword(context.Background(), "admin")
	if resetError != nil {
		test.Fatal(resetError)
	}
	if _, resetError := api.accountStore.ResetSecondFactor(context.Background(), "admin"); resetError != nil {
		test.Fatal(resetError)
	}
	signInToken = cookieValue(test, send(http.MethodPost, sessionPath, signInBody("admin", reset.TemporaryPassword), http.StatusOK), signInCookieName)
	send(http.MethodPost, stepChangePath, newPasswordBody(reset.TemporaryPassword), http.StatusBadRequest)
	send(http.MethodPost, stepChangePath, newPasswordBody(newPassword), http.StatusCreated)
	for route := range uncalledRoutes {
		test.Errorf("nothing was sent to %s", route)
	}
}

// AC-7: many more requests at once than there are connections, ones that write
// among them, all succeed.
func TestManyRequestsShareTheConnections(test *testing.T) {
	api := newMachineAPI(test)
	machineID := api.register(test, `{"address": "nas", "displayName": "NAS", "platform": "docker"}`).MachineID
	connectionLimit := api.mainDatabase.Stats().MaxOpenConnections
	zoneIDs := make([]string, 0, 4*connectionLimit)
	for zoneIndex := range cap(zoneIDs) {
		zoneIDs = append(zoneIDs, api.createZone(test, fmt.Sprintf(`{"name": "Zone %d"}`, zoneIndex)))
	}
	held, release := holdConnections(test, api.mainDatabase, connectionLimit)
	// SQLite lets one write at a time, and the waiting ones in no order, for 5
	// seconds at most. On a slow disk the writes below take longer together,
	// and then one could fail that has nothing to do with the connections.
	for _, connection := range held {
		if _, waitError := connection.ExecContext(context.Background(), "PRAGMA busy_timeout = 60000"); waitError != nil {
			test.Fatal(waitError)
		}
	}
	waitCountBefore := api.mainDatabase.Stats().WaitCount
	var clients sync.WaitGroup
	for _, zoneID := range zoneIDs {
		clients.Go(func() {
			send := func(method, path, body string, wantStatus int) {
				if response := api.send(method, path, body); response.Code != wantStatus {
					test.Errorf("%s %s answers %d %s, want %d", method, path, response.Code, response.Body.String(), wantStatus)
				}
			}
			send(http.MethodPatch, zonePath(zoneID), `{"exposed": true}`, http.StatusOK)
			send(http.MethodPatch, machinePath(machineID), fmt.Sprintf(`{"zoneId": "%s"}`, zoneID), http.StatusOK)
			for _, path := range []string{zonesPath, "/api/v1/machines", "/api/v1/overview", "/api/v1/settings"} {
				send(http.MethodGet, path, "", http.StatusOK)
			}
			send(http.MethodDelete, zonePath(zoneID), "", http.StatusNoContent)
		})
	}
	waitForWaiting(test, api.mainDatabase, waitCountBefore+int64(len(zoneIDs)))
	release()
	clients.Wait()
	if body := api.send(http.MethodGet, zonesPath, "").Body.String(); strings.TrimSpace(body) != `{"zones":[]}` {
		test.Errorf("afterwards the zones are %s, want none", body)
	}
}

// AC-7: a request that waits for a connection ends when its client goes away,
// also one that waits for the audit log's in a transaction, which then changes
// nothing.
func TestARequestStopsWaitingWhenItsClientGoes(test *testing.T) {
	for name, waitCase := range map[string]struct {
		method string
		// poolOf returns the database whose connections are all taken.
		poolOf func(api *machineAPI) *sql.DB
	}{
		"a read":                  {http.MethodGet, func(api *machineAPI) *sql.DB { return api.mainDatabase }},
		"a write":                 {http.MethodPost, func(api *machineAPI) *sql.DB { return api.mainDatabase }},
		"a write that is audited": {http.MethodPost, func(api *machineAPI) *sql.DB { return api.auditDatabase }},
	} {
		test.Run(name, func(test *testing.T) {
			api := newMachineAPI(test)
			pool := waitCase.poolOf(api)
			_, release := holdConnections(test, pool, pool.Stats().MaxOpenConnections)
			defer release()
			waitCountBefore := pool.Stats().WaitCount
			clientContext, leave := context.WithCancel(context.Background())
			defer leave()
			request := newRequest(waitCase.method, zonesPath, strings.NewReader(`{"name": "DMZ"}`)).WithContext(clientContext)
			request.Header.Set("Content-Type", "application/json")
			statuses := make(chan int, 1)
			go func() {
				response, _ := serve(api.operations, request)
				statuses <- response.Code
			}()
			waitForWaiting(test, pool, waitCountBefore+1)
			leave()
			select {
			case status := <-statuses:
				if status != statusClientClosedRequest {
					test.Errorf("the request ended with %d, want %d", status, statusClientClosedRequest)
				}
			case <-time.After(20 * time.Second):
				test.Fatal("the request still waits for a connection after its client has gone")
			}
			if pool == api.auditDatabase {
				if body := api.send(http.MethodGet, zonesPath, "").Body.String(); strings.TrimSpace(body) != `{"zones":[]}` {
					test.Errorf("afterwards the zones are %s, want none", body)
				}
			}
		})
	}
}
