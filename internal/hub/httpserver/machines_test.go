package httpserver

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/database"
	"elohim/internal/hub/history"
	"elohim/internal/hub/machines"
	"elohim/internal/hub/settings"
	"elohim/internal/hub/zones"
	"elohim/internal/shared/agentprotocol"
	"elohim/internal/shared/release/releasetest"
)

// Tests for spec m1/agent-enrollment; AC numbers refer to it.

const fixturePin = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

var tokenForm = regexp.MustCompile(`^[0-9a-f]{64}$`)

// machineAPI is the real operations over a registry in a fresh, migrated
// elohim.db and audit.db, with a clock the test moves. The hub is a
// development build with no settings, so it has no install bundle to give.
type machineAPI struct {
	operations    operations
	current       time.Time
	mainDatabase  *sql.DB
	auditDatabase *sql.DB
	auditLog      *audit.Log
	// dataDirectory is the hub's data folder, with the databases.
	dataDirectory string
	// metricCounts is what the dialer says it hasn't stored.
	metricCounts map[string]machines.MetricCounts
	// connections is what the dialer says it last saw, of each machine where
	// it's registered now.
	connections map[string]machines.ConnectionStatus
	// metricTimes is what the dialer says of when metrics were stored.
	metricTimes map[string]machines.MetricTimes
	// metricsStore is where the registry and the metric operations read.
	metricsStore *history.SQLiteStore
	// updateOrders are the updates the dialer was given, by machine ID.
	updateOrders map[string]machines.UpdateOrder
	// wokenMachineIDs are the machines the dialer was woken for, in order.
	wokenMachineIDs []string
}

// notDialing is a dialer that dials nothing: these tests are about the API
// over the registry. It has the connections and metric counts the test gives
// the API.
type notDialing struct{ api *machineAPI }

func (dialing notDialing) Wake(machineID string) {
	dialing.api.wokenMachineIDs = append(dialing.api.wokenMachineIDs, machineID)
}

func (dialing notDialing) Connections() map[string]machines.Connection {
	connections := make(map[string]machines.Connection, len(dialing.api.connections))
	for machineID, status := range dialing.api.connections {
		connection := machines.Connection{Status: status}
		scanError := dialing.api.mainDatabase.QueryRowContext(context.Background(), "SELECT address, port FROM machines WHERE id = ?", machineID).
			Scan(&connection.Address, &connection.Port)
		if scanError != nil {
			panic(scanError)
		}
		connections[machineID] = connection
	}
	return connections
}

func (dialing notDialing) MetricCounts() map[string]machines.MetricCounts {
	return dialing.api.metricCounts
}

func (dialing notDialing) MetricTimes() map[string]machines.MetricTimes {
	return dialing.api.metricTimes
}

func (dialing notDialing) SendUpdate(machineID string, order machines.UpdateOrder) {
	dialing.api.updateOrders[machineID] = order
}

func newMachineAPI(test *testing.T) *machineAPI {
	test.Helper()
	testContext := context.Background()
	directory := test.TempDir()
	logger := slog.New(slog.DiscardHandler)
	mainDatabase := openTestDatabase(test, filepath.Join(directory, "elohim.db"))
	migrateError := database.MigrateMain(testContext, mainDatabase, database.MainMigrations(), "v0.1.0", filepath.Join(directory, "snapshots"), logger)
	if migrateError != nil {
		test.Fatal(migrateError)
	}
	auditDatabase := openTestDatabase(test, filepath.Join(directory, "audit.db"))
	if migrateAuditError := database.MigrateAudit(testContext, auditDatabase, database.AuditMigrations(), logger); migrateAuditError != nil {
		test.Fatal(migrateAuditError)
	}
	api := &machineAPI{
		current: time.Date(2026, 12, 17, 9, 30, 0, 0, time.UTC), mainDatabase: mainDatabase,
		auditDatabase: auditDatabase, auditLog: audit.New(auditDatabase), dataDirectory: directory,
		updateOrders: map[string]machines.UpdateOrder{},
	}
	now := func() time.Time { return api.current }
	settingsStore := settings.NewStore(mainDatabase, api.auditLog, settings.Addresses{}, make(chan struct{}, 1))
	metricsStore, openError := history.Open(testContext, history.Config{
		Path: filepath.Join(directory, "metrics.db"), IsFirstStart: true, Settings: settingsStore, Now: now, Logger: logger,
	})
	if openError != nil {
		test.Fatal(openError)
	}
	test.Cleanup(func() {
		if closeError := metricsStore.Close(); closeError != nil {
			test.Error(closeError)
		}
	})
	api.metricsStore = metricsStore
	api.operations = operations{
		machines: machines.NewRegistry(mainDatabase, api.auditLog, now, notDialing{api: api}, metricsStore, logger),
		hubPin:   fixturePin, settings: settingsStore, metrics: metricsStore,
		release: loadedFetcher(test, mainDatabase, api.auditLog, "dev", releasetest.NewSigner(test), nil, nil),
	}
	api.operations.zones = zones.NewRegistry(mainDatabase, api.auditLog, api.operations.machines)
	return api
}

func openTestDatabase(test *testing.T, path string) *sql.DB {
	test.Helper()
	pool, openError := database.Open(context.Background(), path)
	if openError != nil {
		test.Fatal(openError)
	}
	test.Cleanup(func() {
		if closeError := pool.Close(); closeError != nil {
			test.Errorf("closing %s: %v", path, closeError)
		}
	})
	return pool
}

func (api *machineAPI) post(path, body string) *httptest.ResponseRecorder {
	request := newRequest(http.MethodPost, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	response, _ := serve(api.operations, request)
	return response
}

// credentials is the body of a registration or token response.
type credentials struct {
	MachineID      string `json:"machineId"`
	Pin            string `json:"pin"`
	Token          string `json:"token"`
	TokenExpiresAt int64  `json:"tokenExpiresAt"`
	// Exactly one of these is set.
	Bundle        *string         `json:"bundle"`
	BundleProblem json.RawMessage `json:"bundleProblem"`
}

// checkCredentials asserts a response that carries a new token: the status,
// exactly the five fields, the hub's pin, a well-formed token expiring in 15
// minutes, a bundle or the reason there is none, and no caching.
func (api *machineAPI) checkCredentials(test *testing.T, response *httptest.ResponseRecorder, wantStatus int) credentials {
	test.Helper()
	if response.Code != wantStatus || response.Header().Get("Content-Type") != "application/json" {
		test.Fatalf("status %d, Content-Type %q, want %d application/json (body %s)",
			response.Code, response.Header().Get("Content-Type"), wantStatus, response.Body.String())
	}
	if cacheControl := response.Header().Get("Cache-Control"); cacheControl != "no-store" {
		test.Errorf("Cache-Control %q, want no-store", cacheControl)
	}
	if location := response.Header().Get("Location"); location != "" {
		test.Errorf("Location %q, want none", location)
	}
	var fields map[string]json.RawMessage
	if decodeError := json.Unmarshal(response.Body.Bytes(), &fields); decodeError != nil {
		test.Fatal(decodeError)
	}
	if len(fields) != 5 {
		test.Errorf("body %s, want exactly machineId, pin, token, tokenExpiresAt and either bundle or bundleProblem", response.Body.String())
	}
	var issued credentials
	if decodeError := json.Unmarshal(response.Body.Bytes(), &issued); decodeError != nil {
		test.Fatal(decodeError)
	}
	if (issued.Bundle != nil) == (issued.BundleProblem != nil) {
		test.Errorf("body %s, want either bundle or bundleProblem", response.Body.String())
	}
	if issued.Pin != fixturePin {
		test.Errorf("pin %q, want the hub's %q", issued.Pin, fixturePin)
	}
	if !tokenForm.MatchString(issued.Token) {
		test.Errorf("the token isn't 64 lower-case hex characters (length %d)", len(issued.Token))
	}
	if wantExpiry := api.current.Add(15 * time.Minute).UnixMilli(); issued.TokenExpiresAt != wantExpiry {
		test.Errorf("tokenExpiresAt %d, want %d (15 minutes from now, in Unix milliseconds)", issued.TokenExpiresAt, wantExpiry)
	}
	return issued
}

func (api *machineAPI) register(test *testing.T, body string) credentials {
	test.Helper()
	return api.checkCredentials(test, api.post("/api/v1/machines", body), http.StatusCreated)
}

// listed is one machine of the list response.
type listed struct {
	ID             string           `json:"id"`
	DisplayName    string           `json:"displayName"`
	Address        string           `json:"address"`
	Port           int              `json:"port"`
	Platform       string           `json:"platform"`
	State          string           `json:"state"`
	Icon           string           `json:"icon"`
	TokenExpiresAt int64            `json:"tokenExpiresAt"`
	TokenState     string           `json:"tokenState"`
	LastSeenAt     *int64           `json:"lastSeenAt"`
	ClockOffset    *int64           `json:"clockOffsetMilliseconds"`
	ClockSkewed    bool             `json:"clockSkewed"`
	Agent          *json.RawMessage `json:"agent"`
}

// list fetches the machine list and returns its body and the decoded
// machines.
func (api *machineAPI) list(test *testing.T) (string, []listed) {
	test.Helper()
	response, _ := serve(api.operations, newRequest(http.MethodGet, "/api/v1/machines", nil))
	if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "application/json" {
		test.Fatalf("status %d, Content-Type %q, want 200 application/json", response.Code, response.Header().Get("Content-Type"))
	}
	var body struct {
		Machines []listed `json:"machines"`
	}
	if decodeError := json.Unmarshal(response.Body.Bytes(), &body); decodeError != nil {
		test.Fatal(decodeError)
	}
	return response.Body.String(), body.Machines
}

func (api *machineAPI) auditRecords(test *testing.T) []audit.Record {
	test.Helper()
	records, readError := api.auditLog.Read(context.Background(), 0, 100)
	if readError != nil {
		test.Fatal(readError)
	}
	return records
}

// AC-4: registering returns 201 with the machine ID, the hub pin and the
// token, uncached and with no Location; the machine is then listed with its
// normalised address, and (m1/host-screens task h) a token that can be used.
func TestRegisterMachineReturnsTheIDPinAndToken(test *testing.T) {
	api := newMachineAPI(test)
	issued := api.register(test, `{"address": "NAS.Example.com", "port": 7480, "displayName": "Büro NAS", "platform": "docker"}`)

	if !regexp.MustCompile(`^[a-z2-7]{26}$`).MatchString(issued.MachineID) {
		test.Errorf("machineId %q isn't a lower-cased rand.Text", issued.MachineID)
	}
	_, machines := api.list(test)
	want := listed{
		ID: issued.MachineID, DisplayName: "Büro NAS", Address: "nas.example.com", Port: 7480, Platform: "docker",
		State: "awaitingEnrollment", Icon: "linuxServer", TokenExpiresAt: issued.TokenExpiresAt, TokenState: "usable",
	}
	if len(machines) != 1 || machines[0] != want {
		test.Errorf("listed %+v, want %+v", machines, want)
	}
}

// AC-4: an omitted port is 7475.
func TestRegisterMachineDefaultsThePort(test *testing.T) {
	api := newMachineAPI(test)
	api.register(test, `{"address": "10.0.0.5", "displayName": "Pi", "platform": "docker"}`)
	if _, machines := api.list(test); len(machines) != 1 || machines[0].Port != 7475 {
		test.Errorf("listed %+v, want port 7475", machines)
	}
}

// AC-4: the lowest and highest ports are accepted.
func TestRegisterMachineAcceptsThePortLimits(test *testing.T) {
	api := newMachineAPI(test)
	api.register(test, `{"address": "nas.example", "port": 1, "displayName": "lowest", "platform": "docker"}`)
	api.register(test, `{"address": "nas.example", "port": 65535, "displayName": "highest", "platform": "docker"}`)
	if _, machines := api.list(test); len(machines) != 2 || machines[0].Port != 65535 || machines[1].Port != 1 {
		test.Errorf("listed %+v, want ports 65535 and 1", machines)
	}
}

// AC-4: invalid input is a 400 problem that points at each wrong field, and
// registers nothing. Bodies with unknown or repeated names are refused.
func TestRegisterMachineRejectsInvalidInput(test *testing.T) {
	cases := map[string]struct {
		body         string
		wantPointers []string
	}{
		"invalid address":         {`{"address": "nas_1.example", "displayName": "NAS", "platform": "docker"}`, []string{"/address"}},
		"trailing dot":            {`{"address": "nas.example.", "displayName": "NAS", "platform": "docker"}`, []string{"/address"}},
		"IP with a zone":          {`{"address": "fe80::1%eth0", "displayName": "NAS", "platform": "docker"}`, []string{"/address"}},
		"port 0":                  {`{"address": "nas.example", "port": 0, "displayName": "NAS", "platform": "docker"}`, []string{"/port"}},
		"port over 32 bits":       {`{"address": "nas.example", "port": 99999999999999999999, "displayName": "NAS", "platform": "docker"}`, []string{"/port"}},
		"port with an exponent":   {`{"address": "nas.example", "port": 7e3, "displayName": "NAS", "platform": "docker"}`, []string{"/port"}},
		"whole port as a decimal": {`{"address": "nas.example", "port": 7475.0, "displayName": "NAS", "platform": "docker"}`, []string{"/port"}},
		"port 65536":              {`{"address": "nas.example", "port": 65536, "displayName": "NAS", "platform": "docker"}`, []string{"/port"}},
		"fractional port":         {`{"address": "nas.example", "port": 7475.5, "displayName": "NAS", "platform": "docker"}`, []string{"/port"}},
		"port as text":            {`{"address": "nas.example", "port": "7475", "displayName": "NAS", "platform": "docker"}`, []string{"/port"}},
		"null port":               {`{"address": "nas.example", "port": null, "displayName": "NAS", "platform": "docker"}`, []string{"/port"}},
		"huge port":               {`{"address": "nas.example", "port": 1e400, "displayName": "NAS", "platform": "docker"}`, nil},
		"empty display name":      {`{"address": "nas.example", "displayName": "", "platform": "docker"}`, []string{"/displayName"}},
		"long display name":       {`{"address": "nas.example", "displayName": "` + strings.Repeat("n", 65) + `", "platform": "docker"}`, []string{"/displayName"}},
		"control character":       {`{"address": "nas.example", "displayName": "NAS\u0007", "platform": "docker"}`, []string{"/displayName"}},
		"format character":        {`{"address": "nas.example", "displayName": "NAS\u202e", "platform": "docker"}`, []string{"/displayName"}},
		"line separator":          {`{"address": "nas.example", "displayName": "NAS\u2028", "platform": "docker"}`, []string{"/displayName"}},
		"paragraph separator":     {`{"address": "nas.example", "displayName": "NAS\u2029", "platform": "docker"}`, []string{"/displayName"}},
		"escaped lone surrogate":  {`{"address": "nas.example", "displayName": "NAS\ud800", "platform": "docker"}`, []string{"/displayName"}},
		"padded display name":     {`{"address": "nas.example", "displayName": " NAS", "platform": "docker"}`, []string{"/displayName"}},
		"numeric display name":    {`{"address": "nas.example", "displayName": 5, "platform": "docker"}`, []string{"/displayName"}},
		"null address":            {`{"address": null, "displayName": "NAS", "platform": "docker"}`, []string{"/address"}},
		"address as a list":       {`{"address": ["nas.example"], "displayName": "NAS", "platform": "docker"}`, []string{"/address"}},
		"missing address":         {`{"displayName": "NAS", "platform": "docker"}`, []string{"/address"}},
		"missing display name":    {`{"address": "nas.example", "platform": "docker"}`, []string{"/displayName"}},
		"missing platform":        {`{"address": "nas.example", "displayName": "NAS"}`, []string{"/platform"}},
		"null platform":           {`{"address": "nas.example", "displayName": "NAS", "platform": null}`, []string{"/platform"}},
		"unknown platform":        {`{"address": "nas.example", "displayName": "NAS", "platform": "plan9"}`, []string{"/platform"}},
		"platform in upper case":  {`{"address": "nas.example", "displayName": "NAS", "platform": "Docker"}`, []string{"/platform"}},
		"empty object":            {`{}`, []string{"/address", "/displayName", "/platform"}},
		"everything invalid":      {`{"address": "", "port": -1, "displayName": "", "platform": "plan9"}`, []string{"/address", "/port", "/displayName", "/platform"}},
		"unknown field":           {`{"address": "nas.example", "displayName": "NAS", "zone": "dmz", "platform": "docker"}`, []string{"/zone"}},
		"unknown fields, escaped": {`{"address": "nas.example", "displayName": "NAS", "b/c": 1, "a~b": 2, "platform": "docker"}`, []string{"/a~0b", "/b~1c"}},
		"field in the wrong case": {`{"Address": "nas.example", "displayName": "NAS", "platform": "docker"}`, []string{"/address", "/Address"}},
		"repeated name":           {`{"address": "nas.example", "displayName": "NAS", "address": "other.example", "platform": "docker"}`, nil},
		"repeated name, escaped":  {`{"address": "nas.example", "displayName": "NAS", "\u0061ddress": "other.example", "platform": "docker"}`, nil},
		"repeated unknown name":   {`{"address": "nas.example", "displayName": "NAS", "x": 1, "x": 2, "platform": "docker"}`, nil},
		"a list":                  {`[{"address": "nas.example", "displayName": "NAS", "platform": "docker"}]`, nil},
		"a string":                {`"nas.example"`, nil},
		"null":                    {`null`, nil},
		"not JSON":                {`address=nas.example`, nil},
		"truncated":               {`{"address": "nas.example"`, nil},
		"empty body":              {``, nil},
		"invalid UTF-8":           {"{\"address\": \"nas.example\", \"displayName\": \"NAS\xff\", \"platform\": \"docker\"}", nil},
	}
	for name, testCase := range cases {
		test.Run(name, func(test *testing.T) {
			api := newMachineAPI(test)
			response := api.post("/api/v1/machines", testCase.body)

			checkProblem(test, response, http.StatusBadRequest)
			var problem Problem
			if decodeError := json.Unmarshal(response.Body.Bytes(), &problem); decodeError != nil {
				test.Fatal(decodeError)
			}
			var gotPointers []string
			if problem.Errors != nil {
				for _, fieldError := range *problem.Errors {
					gotPointers = append(gotPointers, fieldError.Pointer)
					if fieldError.Detail == "" {
						test.Errorf("the error at %s has no detail", fieldError.Pointer)
					}
				}
			}
			if strings.Join(gotPointers, " ") != strings.Join(testCase.wantPointers, " ") {
				test.Errorf("errors point at %v, want %v (body %s)", gotPointers, testCase.wantPointers, response.Body.String())
			}
			if testCase.wantPointers == nil && strings.Contains(response.Body.String(), `"errors"`) {
				test.Errorf("body %s, want no errors member", response.Body.String())
			}
			if _, machines := api.list(test); len(machines) != 0 {
				test.Errorf("a refused registration stored %+v", machines)
			}
		})
	}
}

// AC-4: a second registration of the same address and port is a 409 problem.
func TestRegisterMachineTwiceIsA409Problem(test *testing.T) {
	api := newMachineAPI(test)
	first := api.register(test, `{"address": "nas.example.com", "displayName": "NAS", "platform": "docker"}`)

	for _, body := range []string{
		`{"address": "nas.example.com", "displayName": "NAS again", "platform": "docker"}`,
		`{"address": "NAS.EXAMPLE.COM", "port": 7475, "displayName": "NAS", "platform": "docker"}`,
	} {
		response := api.post("/api/v1/machines", body)
		checkProblem(test, response, http.StatusConflict)
		if strings.Contains(response.Body.String(), first.MachineID) {
			test.Errorf("the 409 names the existing machine: %s", response.Body.String())
		}
	}
	if _, machines := api.list(test); len(machines) != 1 {
		test.Errorf("%d machines, want 1", len(machines))
	}
	// Another port on the same address is another agent.
	api.register(test, `{"address": "nas.example.com", "port": 7476, "displayName": "NAS", "platform": "docker"}`)
}

// AC-1 of m1/agent-update: the API lists a machine whose agent speaks a
// protocol version the hub doesn't as incompatible, a state of its contract.
func TestIncompatibleMachineIsListedAsSuch(test *testing.T) {
	api := newMachineAPI(test)
	registered := api.register(test, `{"address": "nas.example.com", "displayName": "NAS", "platform": "docker"}`)
	api.connections = map[string]machines.ConnectionStatus{registered.MachineID: machines.ConnectionIncompatible}
	if _, listed := api.list(test); listed[0].State != "incompatible" || !MachineState(listed[0].State).Valid() {
		test.Errorf("state %s, want incompatible, as openapi.yaml has it", listed[0].State)
	}
}

// AC-5: POST /machines/{id}/token returns a new token in the registration's
// shape, with 200, and replaces the stored hash; the old token's hash is
// gone. It works for an expired token too.
func TestIssueMachineTokenReplacesTheToken(test *testing.T) {
	api := newMachineAPI(test)
	registered := api.register(test, `{"address": "nas.example.com", "displayName": "NAS", "platform": "docker"}`)

	api.current = api.current.Add(time.Hour)
	if _, machines := api.list(test); machines[0].State != "tokenExpired" {
		test.Fatalf("state %s an hour after registration, want tokenExpired", machines[0].State)
	}
	reissued := api.checkCredentials(test, api.post("/api/v1/machines/"+registered.MachineID+"/token", `{"platform": "docker"}`), http.StatusOK)
	if reissued.MachineID != registered.MachineID || reissued.Token == registered.Token {
		test.Errorf("reissued machine %q, want %q with a new token", reissued.MachineID, registered.MachineID)
	}

	var storedHash []byte
	scanError := api.mainDatabase.QueryRowContext(context.Background(),
		"SELECT token_hash FROM machines WHERE id = ?", registered.MachineID).Scan(&storedHash)
	if scanError != nil {
		test.Fatal(scanError)
	}
	if hex.EncodeToString(storedHash) != tokenHashText(test, reissued.Token) {
		test.Error("the stored hash isn't the SHA-256 of the new token's raw bytes")
	}
	_, machines := api.list(test)
	if machines[0].State != "awaitingEnrollment" || machines[0].TokenExpiresAt != reissued.TokenExpiresAt {
		test.Errorf("listed %+v, want awaitingEnrollment with the new expiry", machines[0])
	}
}

// tokenHashText is the hex SHA-256 of a token's raw bytes.
func tokenHashText(test *testing.T, token string) string {
	test.Helper()
	rawToken, decodeError := hex.DecodeString(token)
	if decodeError != nil {
		test.Fatal(decodeError)
	}
	digest := sha256.Sum256(rawToken)
	return hex.EncodeToString(digest[:])
}

// AC-5: a token for an ID no machine has is a 404 problem.
func TestIssueMachineTokenForAnUnknownIDIsA404Problem(test *testing.T) {
	api := newMachineAPI(test)
	api.register(test, `{"address": "nas.example.com", "displayName": "NAS", "platform": "docker"}`)
	for _, unknownID := range []string{strings.Repeat("a", 26), "nas", "..%2F..%2Fversion", "%27%20OR%201=1"} {
		response := api.post("/api/v1/machines/"+unknownID+"/token", `{"platform": "docker"}`)
		if detail := checkProblem(test, response, http.StatusNotFound); detail != "No machine has this ID." {
			test.Errorf("ID %q: detail %q", unknownID, detail)
		}
	}
	if records := api.auditRecords(test); len(records) != 1 {
		test.Errorf("%d audit entries, want only the registration's", len(records))
	}
}

// AC-6: the list has each machine's display name, address, state, last seen
// and the agent's reported details, ordered by display name, and never a
// token or a token's hash.
func TestListMachines(test *testing.T) {
	api := newMachineAPI(test)
	if body, _ := api.list(test); strings.TrimSpace(body) != `{"machines":[],"nextChipColor":"aqua"}` {
		test.Errorf("empty list is %s, want no machines and the first chip color next", body)
	}

	raspberry := api.register(test, `{"address": "10.0.0.5", "displayName": "pi", "platform": "docker"}`)
	nas := api.register(test, `{"address": "nas.example.com", "displayName": "NAS", "platform": "docker"}`)
	reissued := api.checkCredentials(test, api.post("/api/v1/machines/"+nas.MachineID+"/token", `{"platform": "docker"}`), http.StatusOK)
	lastSeen := api.current.Add(-time.Minute).UnixMilli()
	_, updateError := api.mainDatabase.ExecContext(context.Background(), `
		UPDATE machines SET last_seen_at = ?, agent_version = 'v0.1.0', agent_os = 'linux', agent_os_version = '13',
			agent_os_id = 'debian', agent_architecture = 'arm64', agent_hostname = 'pi', agent_hardware_model = 'Raspberry Pi 5',
			agent_cpu_model = 'Cortex-A76', agent_cpu_core_count = 4
		WHERE id = ?`, lastSeen, raspberry.MachineID)
	if updateError != nil {
		test.Fatal(updateError)
	}

	body, machines := api.list(test)
	if len(machines) != 2 || machines[0].ID != nas.MachineID || machines[1].ID != raspberry.MachineID {
		test.Fatalf("listed %+v, want NAS then pi", machines)
	}
	if machines[0].LastSeenAt != nil || machines[0].Agent != nil {
		test.Errorf("a machine whose agent never connected lists last seen %v, agent %v", machines[0].LastSeenAt, machines[0].Agent)
	}
	if machines[1].LastSeenAt == nil || *machines[1].LastSeenAt != lastSeen || machines[1].Agent == nil {
		test.Fatalf("listed %+v, want last seen %d and an agent report", machines[1], lastSeen)
	}
	// AC-2 of m1/host-screens: the icon follows the agent's report over the
	// platform.
	if machines[0].Icon != "linuxServer" || machines[1].Icon != "raspberryPi" {
		test.Errorf("icons %q and %q, want linuxServer and raspberryPi", machines[0].Icon, machines[1].Icon)
	}
	wantAgent := `{"architecture":"arm64","cpuCoreCount":4,"cpuModel":"Cortex-A76","hardwareModel":"Raspberry Pi 5",` +
		`"hostname":"pi","os":"linux","osId":"debian","osVersion":"13","version":"v0.1.0"}`
	if gotAgent := string(*machines[1].Agent); gotAgent != wantAgent {
		test.Errorf("agent %s, want %s", gotAgent, wantAgent)
	}

	for _, issued := range []credentials{raspberry, nas, reissued} {
		if strings.Contains(body, issued.Token) || strings.Contains(strings.ToLower(body), tokenHashText(test, issued.Token)) {
			test.Errorf("the list holds a token or its hash: %s", body)
		}
	}
	if strings.Contains(strings.ToLower(body), "hash") || strings.Contains(body, `"token"`) {
		test.Errorf("the list has a token or hash member: %s", body)
	}
}

// AC-3 of m1/metrics-collection: the list shows a machine's clock offset,
// absent until it is measured, and always whether the clock is flagged.
func TestListMachinesShowsTheClockOffset(test *testing.T) {
	api := newMachineAPI(test)
	registered := api.register(test, `{"address": "pi.example.com", "displayName": "pi", "platform": "docker"}`)
	body, machines := api.list(test)
	if machines[0].ClockOffset != nil || !strings.Contains(body, `"clockSkewed":false`) {
		test.Errorf("listed %s, want no offset and clockSkewed false before one is measured", body)
	}
	_, updateError := api.mainDatabase.ExecContext(context.Background(),
		"UPDATE machines SET clock_offset_milliseconds = -90000 WHERE id = ?", registered.MachineID)
	if updateError != nil {
		test.Fatal(updateError)
	}
	_, machines = api.list(test)
	if machines[0].ClockOffset == nil || *machines[0].ClockOffset != -90_000 || !machines[0].ClockSkewed {
		test.Errorf("listed %+v, want an offset of -90000 and clockSkewed true", machines[0])
	}
}

// AC-7 of m1/metrics-store: the list shows, per machine and by reason, how
// many batches were rejected and samples dropped, and when last. A machine
// without any has empty lists, never null.
func TestListMachinesShowsTheMetricCounts(test *testing.T) {
	api := newMachineAPI(test)
	flawedMachine := api.register(test, `{"address": "flawed.example.com", "displayName": "flawed", "platform": "docker"}`)
	api.register(test, `{"address": "sound.example.com", "displayName": "sound", "platform": "docker"}`)
	api.metricCounts = map[string]machines.MetricCounts{flawedMachine.MachineID: {
		RejectedBatches: map[machines.MetricRejectionReason]machines.MetricCount{
			machines.RejectionTooManySamples:                                {Count: 1, LastAt: time.UnixMilli(1_797_552_001_000)},
			machines.RejectionEmptyBatch:                                    {Count: 12, LastAt: time.UnixMilli(1_797_552_002_000)},
			machines.MetricRejectionReason(agentprotocol.SampleNameInvalid): {Count: 3, LastAt: time.UnixMilli(1_797_552_003_000)},
		},
		DroppedSamples: map[machines.MetricDropReason]machines.MetricCount{
			machines.DropTooOld:   {Count: 80, LastAt: time.UnixMilli(1_797_552_004_000)},
			machines.DropRepeated: {Count: 5_000_000_000, LastAt: time.UnixMilli(1_797_552_005_000)},
		},
	}}

	body, _ := api.list(test)
	var response struct {
		Machines []struct {
			DisplayName     string          `json:"displayName"`
			RejectedBatches json.RawMessage `json:"rejectedBatches"`
			DroppedSamples  json.RawMessage `json:"droppedSamples"`
		} `json:"machines"`
	}
	if decodeError := json.Unmarshal([]byte(body), &response); decodeError != nil {
		test.Fatal(decodeError)
	}
	wantedMachines := []struct{ name, rejectedBatches, droppedSamples string }{
		{
			"flawed",
			`[{"count":12,"lastAt":1797552002000,"reason":"emptyBatch"},{"count":3,"lastAt":1797552003000,"reason":"nameInvalid"},` +
				`{"count":1,"lastAt":1797552001000,"reason":"tooManySamples"}]`,
			`[{"count":5000000000,"lastAt":1797552005000,"reason":"repeated"},{"count":80,"lastAt":1797552004000,"reason":"tooOld"}]`,
		},
		{"sound", `[]`, `[]`},
	}
	if len(response.Machines) != len(wantedMachines) {
		test.Fatalf("%d machines listed, want %d", len(response.Machines), len(wantedMachines))
	}
	for machineIndex, want := range wantedMachines {
		machine := response.Machines[machineIndex]
		if machine.DisplayName != want.name || string(machine.RejectedBatches) != want.rejectedBatches || string(machine.DroppedSamples) != want.droppedSamples {
			test.Errorf("machine %s lists rejected batches %s and dropped samples %s, want %s with %s and %s",
				machine.DisplayName, machine.RejectedBatches, machine.DroppedSamples, want.name, want.rejectedBatches, want.droppedSamples)
		}
	}
}

// AC-7 of m1/metrics-store: every reason the hub can count is one the API
// declares.
func TestEveryMetricReasonIsDeclared(test *testing.T) {
	for _, reason := range []MetricRejectionReason{
		MetricRejectionReason(machines.RejectionEmptyBatch), MetricRejectionReason(machines.RejectionTooManySamples),
		MetricRejectionReason(agentprotocol.SampleNamespaceTooLong), MetricRejectionReason(agentprotocol.SampleNamespaceInvalid),
		MetricRejectionReason(agentprotocol.SampleNameTooLong), MetricRejectionReason(agentprotocol.SampleNameInvalid),
		MetricRejectionReason(agentprotocol.SampleTooManyLabels), MetricRejectionReason(agentprotocol.SampleLabelNameTooLong),
		MetricRejectionReason(agentprotocol.SampleLabelNameInvalid), MetricRejectionReason(agentprotocol.SampleLabelValueEmpty),
		MetricRejectionReason(agentprotocol.SampleLabelValueTooLong),
		MetricRejectionReason(agentprotocol.SampleLabelValueForbiddenCharacter), MetricRejectionReason(agentprotocol.SampleValueNotFinite),
	} {
		if !reason.Valid() {
			test.Errorf("the API doesn't declare the rejection reason %q", reason)
		}
	}
	for _, reason := range []machines.MetricDropReason{
		machines.DropTooOld, machines.DropTooFarAhead, machines.DropOverSeriesLimit, machines.DropRepeated, machines.DropTooFrequent,
	} {
		if !MetricDropReason(reason).Valid() {
			test.Errorf("the API doesn't declare the drop reason %q", reason)
		}
	}
}

// AC-6: details the agent couldn't report are left out, not sent empty.
func TestListMachinesOmitsUnreportedAgentDetails(test *testing.T) {
	api := newMachineAPI(test)
	registered := api.register(test, `{"address": "vm.example.com", "displayName": "VM", "platform": "docker"}`)
	_, updateError := api.mainDatabase.ExecContext(context.Background(), `
		UPDATE machines SET agent_version = 'v0.1.0', agent_os = 'windows', agent_architecture = 'amd64', agent_hostname = 'vm'
		WHERE id = ?`, registered.MachineID)
	if updateError != nil {
		test.Fatal(updateError)
	}
	_, machines := api.list(test)
	wantAgent := `{"architecture":"amd64","hostname":"vm","os":"windows","version":"v0.1.0"}`
	if machines[0].Agent == nil || string(*machines[0].Agent) != wantAgent {
		test.Errorf("agent %v, want %s", machines[0].Agent, wantAgent)
	}
}

// AC-7: registration and token issue are audited with the connection's
// remote address as the source IP, whatever forwarding headers claim, and
// the entries never hold a token. Refused requests write none.
func TestMachineOperationsAreAuditedWithTheRemoteAddress(test *testing.T) {
	api := newMachineAPI(test)
	send := func(path, body, remoteAddress string) credentials {
		request := newRequest(http.MethodPost, path, strings.NewReader(body))
		request.RemoteAddr = remoteAddress
		request.Header.Set("X-Forwarded-For", "203.0.113.99")
		request.Header.Set("Forwarded", "for=203.0.113.99")
		request.Header.Set("X-Real-IP", "203.0.113.99")
		response, _ := serve(api.operations, request)
		var issued credentials
		if decodeError := json.Unmarshal(response.Body.Bytes(), &issued); decodeError != nil || issued.Token == "" {
			test.Fatalf("status %d, body %s", response.Code, response.Body.String())
		}
		return issued
	}
	registered := send("/api/v1/machines", `{"address": "nas.example.com", "displayName": "NAS", "platform": "docker"}`, "192.0.2.44:51000")
	reissued := send("/api/v1/machines/"+registered.MachineID+"/token", `{"platform": "docker"}`, "[::ffff:192.0.2.45]:51001")
	api.post("/api/v1/machines", `{"address": "nas.example.com", "displayName": "NAS", "platform": "docker"}`)
	api.post("/api/v1/machines", `{"address": "", "displayName": "NAS", "platform": "docker"}`)

	records := api.auditRecords(test)
	if len(records) != 2 {
		test.Fatalf("%d audit entries, want 2: %+v", len(records), records)
	}
	wanted := []struct{ action, sourceIP string }{{"machine.registered", "192.0.2.44"}, {"machine.token_issued", "192.0.2.45"}}
	for recordIndex, want := range wanted {
		record := records[recordIndex]
		if record.Action != want.action || !isByFixtureUser(record.Entry, want.sourceIP) ||
			record.TargetType != "machine" || record.TargetID != registered.MachineID || record.TargetName != "NAS" ||
			record.Result != audit.ResultSuccess {
			test.Errorf("entry %d is %+v, want %s on the machine from %s by the request's user", recordIndex, record, want.action, want.sourceIP)
		}
	}
	encoded, encodeError := json.Marshal(records)
	if encodeError != nil {
		test.Fatal(encodeError)
	}
	for _, issued := range []credentials{registered, reissued} {
		if strings.Contains(string(encoded), issued.Token) || strings.Contains(strings.ToLower(string(encoded)), tokenHashText(test, issued.Token)) {
			test.Error("the audit log holds a token or its hash")
		}
	}
}

// AC-4, AC-5: nothing the hub logs while registering a machine or issuing a
// token holds the token.
func TestMachineOperationsNeverLogTheToken(test *testing.T) {
	api := newMachineAPI(test)
	request := newRequest(http.MethodPost, "/api/v1/machines", strings.NewReader(`{"address": "nas.example.com", "displayName": "NAS", "platform": "docker"}`))
	response, registerLogs := serve(api.operations, request)
	registered := api.checkCredentials(test, response, http.StatusCreated)
	tokenResponse, tokenLogs := serve(api.operations, newRequest(http.MethodPost, "/api/v1/machines/"+registered.MachineID+"/token", strings.NewReader(`{"platform": "docker"}`)))
	reissued := api.checkCredentials(test, tokenResponse, http.StatusOK)

	logs := registerLogs + tokenLogs
	if strings.Contains(logs, registered.Token) || strings.Contains(logs, reissued.Token) {
		test.Errorf("the logs hold a token:\n%s", logs)
	}
}
