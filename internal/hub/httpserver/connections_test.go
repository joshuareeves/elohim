package httpserver

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"elohim/internal/hub/accounts"
	"elohim/internal/hub/agents"
)

// Tests for spec m2/accounts-and-sessions, task h: the hub's databases have a
// limited number of connections. AC numbers refer to it.

// holdConnections takes count connections of pool, and returns what gives them
// back.
func holdConnections(test *testing.T, pool *sql.DB, count int) (release func()) {
	test.Helper()
	held := make([]*sql.Conn, 0, count)
	for range count {
		connection, connectError := pool.Conn(context.Background())
		if connectError != nil {
			test.Fatal(connectError)
		}
		held = append(held, connection)
	}
	return func() {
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

// AC-7: no operation needs a second connection of a database while it holds one:
// each succeeds with a single one. One that did need two would wait for others
// that do as well, forever, once all connections are taken.
func TestEveryOperationNeedsOneConnectionAtATime(test *testing.T) {
	api := newModuleAPI(test)
	updatableID := api.registerWithAgent(test, "v0.2.0")
	api.useRelease(test, false)
	api.setReleaseFilesURL(test)
	api.setAgentImageRepository(test, "ghcr.io/owner/elohim-agent")
	_, insertError := api.mainDatabase.ExecContext(context.Background(),
		"INSERT INTO machine_modules (machine_id, module_id, enabled, config, revision) VALUES (?, 'diagnostics', 1, '{}', 1)", api.machineID)
	if insertError != nil {
		test.Fatal(insertError)
	}
	accountStore := accounts.NewStore(api.mainDatabase, api.auditLog, func() time.Time { return api.current }, slog.New(slog.DiscardHandler))
	setupToken, issueError := accountStore.IssueSetupToken(context.Background())
	if issueError != nil {
		test.Fatal(issueError)
	}
	api.operations.accounts = accountStore
	var logs bytes.Buffer
	handler := newHandler(slog.New(slog.NewJSONHandler(&logs, nil)), api.operations, accountStore, fixtureUI, fixtureBoundAddress, nil)
	api.mainDatabase.SetMaxOpenConns(1)
	api.auditDatabase.SetMaxOpenConns(1)

	var sessionToken string // empty until setup has signed the admin in
	send := func(method, path, body string, wantStatus int) *httptest.ResponseRecorder {
		test.Helper()
		// Only so that a request that waits for itself fails.
		timeoutContext, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		request := newRequest(method, path, strings.NewReader(body)).WithContext(timeoutContext)
		request.Header.Set("Content-Type", "application/json")
		if sessionToken != "" {
			request.Header.Set("Cookie", fmt.Sprintf("%s=%s", sessionCookieName, sessionToken))
			request.Header.Set(userPresentHeader, userPresentValue)
		}
		logs.Reset()
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != wantStatus {
			test.Errorf("%s %s answers %d, want %d; logged %s", method, path, response.Code, wantStatus, logs.String())
		}
		return response
	}
	send(http.MethodGet, setupPath, "", http.StatusOK)
	send(http.MethodGet, sessionPath, "", http.StatusUnauthorized)
	send(http.MethodPost, setupPath, setupBody("wrong", "admin", fixturePassword), http.StatusBadRequest) // audited too
	cookies := send(http.MethodPost, setupPath, setupBody(setupToken, "admin", fixturePassword), http.StatusCreated).Result().Cookies()
	if len(cookies) != 1 {
		test.Fatalf("setup sets %d cookies, want one", len(cookies))
	}
	send(http.MethodPost, setupPath, setupBody(setupToken, "second", fixturePassword), http.StatusConflict)
	sessionToken = cookies[0].Value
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
	send(http.MethodPost, updatePath(updatableID), "", http.StatusAccepted)
	send(http.MethodPost, updatePath(api.machineID), "", http.StatusConflict) // refused, which is audited too
	send(http.MethodPut, api.path("modules/docker"), `{"enabled": true, "config": {"note": "a"}}`, http.StatusOK)
	api.dialer.report.Statuses = []agents.ModuleStatus{{ID: "docker", State: agents.ModuleStateRunning, Revision: 1}}
	send(http.MethodPost, api.path("modules/docker/capabilities/restart"), `{}`, http.StatusOK)
	send(http.MethodPatch, "/api/v1/settings", `{"developerMode": true, "hubAddress": "192.0.2.10"}`, http.StatusOK)
	send(http.MethodPatch, "/api/v1/settings", `{"developerMode": false}`, http.StatusOK)
	for _, path := range []string{
		"/api/v1/machines", nasPath, api.path("modules"), api.path("events"), "/api/v1/screens/host?machine=" + api.machineID,
		"/api/v1/modules/docker", "/api/v1/overview", "/api/v1/metrics/latest?name=core.load_average",
		metricAPI{machineAPI: api.machineAPI, machineID: api.machineID}.historyPath(""),
		zonesPath, zonePath(zoneID), "/api/v1/settings", "/api/v1/release",
	} {
		send(http.MethodGet, path, "", http.StatusOK)
	}
	send(http.MethodDelete, zonePath(zoneID), "", http.StatusNoContent)

	const newPassword = "another long password"
	cookies = send(http.MethodPost, sessionPath, signInBody("admin", fixturePassword), http.StatusCreated).Result().Cookies()
	if len(cookies) != 1 {
		test.Fatalf("signing in sets %d cookies, want one", len(cookies))
	}
	sessionToken = cookies[0].Value
	send(http.MethodPut, accountChangePath, passwordChangeBody("wrong", newPassword), http.StatusBadRequest)
	send(http.MethodPut, accountChangePath, passwordChangeBody(fixturePassword, newPassword), http.StatusNoContent)
	send(http.MethodDelete, sessionPath, "", http.StatusNoContent)
	sessionToken = ""
	for range 4 { // the username's second to fifth failures, the last of which begins a wait
		send(http.MethodPost, sessionPath, signInBody("admin", "wrong"), http.StatusBadRequest)
	}
	send(http.MethodPost, sessionPath, signInBody("admin", newPassword), http.StatusTooManyRequests)
	// newRequest's address.
	if allowError := accountStore.AllowSignIns(context.Background(), "192.0.2.1"); allowError != nil {
		test.Fatal(allowError)
	}
	send(http.MethodPost, sessionPath, signInBody("admin", "wrong"), http.StatusBadRequest)
	send(http.MethodPost, sessionPath, signInBody("admin", newPassword), http.StatusCreated)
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
	release := holdConnections(test, api.mainDatabase, connectionLimit)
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
			release := holdConnections(test, pool, pool.Stats().MaxOpenConnections)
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
