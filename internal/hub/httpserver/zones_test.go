package httpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// Tests for spec m1/settings-screens, AC-1.

const (
	zonesPath         = "/api/v1/zones"
	unknownZoneID     = "aaaaaaaaaaaaaaaaaaaaaaaaaa"
	unknownZoneDetail = "No zone has this ID."
	takenNameDetail   = "A zone with this name already exists."
)

var zoneIDForm = regexp.MustCompile(`^[a-z2-7]{26}$`)

func zonePath(zoneID string) string { return fmt.Sprintf("%s/%s", zonesPath, zoneID) }

// send serves a request from 192.0.2.44; body may be empty.
func (api *machineAPI) send(method, path, body string) *httptest.ResponseRecorder {
	request := newRequest(method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.RemoteAddr = "192.0.2.44:51000"
	response, _ := serve(api.operations, request)
	return response
}

// jsonFields decodes a response with this status that is a JSON object.
func jsonFields(test *testing.T, response *httptest.ResponseRecorder, wantStatus int) map[string]any {
	test.Helper()
	if response.Code != wantStatus || response.Header().Get("Content-Type") != "application/json" {
		test.Fatalf("status %d, Content-Type %q, want %d application/json (body %s)",
			response.Code, response.Header().Get("Content-Type"), wantStatus, response.Body.String())
	}
	var fields map[string]any
	if decodeError := json.Unmarshal(response.Body.Bytes(), &fields); decodeError != nil {
		test.Fatal(decodeError)
	}
	return fields
}

// createZone returns the ID of a new zone. It ends the test unless the hub
// answers 201.
func (api *machineAPI) createZone(test *testing.T, body string) string {
	test.Helper()
	zoneID, isText := jsonFields(test, api.send(http.MethodPost, zonesPath, body), http.StatusCreated)["id"].(string)
	if !isText {
		test.Fatal("the new zone has no ID")
	}
	return zoneID
}

// registerIn returns the ID of a new Linux machine in the zone, called name and at
// name.example.
func (api *machineAPI) registerIn(test *testing.T, name, zoneID string) string {
	test.Helper()
	body := fmt.Sprintf(`{"address": "%s.example", "displayName": "%s", "platform": "linux", "zoneId": "%s"}`, name, name, zoneID)
	return api.register(test, body).MachineID
}

// checkUnknownZone asserts the 400 problem for a machine's zone that doesn't
// exist.
func checkUnknownZone(test *testing.T, response *httptest.ResponseRecorder) {
	test.Helper()
	checkProblem(test, response, http.StatusBadRequest)
	var problem Problem
	if decodeError := json.Unmarshal(response.Body.Bytes(), &problem); decodeError != nil {
		test.Fatal(decodeError)
	}
	want := []FieldError{{Pointer: "/zoneId", Detail: unknownZoneDetail}}
	if problem.Errors == nil || !reflect.DeepEqual(*problem.Errors, want) {
		test.Errorf("the problem's errors are %v, want %v", problem.Errors, want)
	}
}

// AC-1: zones are created, read, listed, changed and deleted, and every answer
// with a zone has its ID, name, exposed flag and how many machines are in it.
func TestZonesAreManaged(test *testing.T) {
	api := newMachineAPI(test)
	if body := api.send(http.MethodGet, zonesPath, "").Body.String(); strings.TrimSpace(body) != `{"zones":[]}` {
		test.Errorf("without zones the list is %s, want it empty", body)
	}
	createdZone := jsonFields(test, api.send(http.MethodPost, zonesPath, `{"name": "Perimeter", "exposed": true}`), http.StatusCreated)
	zoneID, _ := createdZone["id"].(string)
	if !zoneIDForm.MatchString(zoneID) {
		test.Errorf("the new zone's ID %q isn't a lower-cased rand.Text", zoneID)
	}
	wantZone := map[string]any{"id": zoneID, "name": "Perimeter", "exposed": true, "machineCount": 0.0}
	if !reflect.DeepEqual(createdZone, wantZone) {
		test.Errorf("POST answers %v, want %v", createdZone, wantZone)
	}
	otherZone := jsonFields(test, api.send(http.MethodPost, zonesPath, `{"name": "attic"}`), http.StatusCreated)
	if otherZone["exposed"] != false {
		test.Errorf("a zone created without exposed is %v, want it not exposed", otherZone)
	}
	api.registerIn(test, "web", zoneID)
	api.registerIn(test, "mail", zoneID)
	wantZone["machineCount"] = 2.0

	for _, step := range []struct {
		body, wantName string
		wantExposed    bool
	}{
		{`{}`, "Perimeter", true},
		{`{"exposed": false}`, "Perimeter", false},
		{`{"name": "DMZ"}`, "DMZ", false},
		{`{"name": "dmz", "exposed": true}`, "dmz", true},
	} {
		wantZone["name"], wantZone["exposed"] = step.wantName, step.wantExposed
		if changedZone := jsonFields(test, api.send(http.MethodPatch, zonePath(zoneID), step.body), http.StatusOK); !reflect.DeepEqual(changedZone, wantZone) {
			test.Errorf("PATCH with %s answers %v, want %v", step.body, changedZone, wantZone)
		}
		if readZone := jsonFields(test, api.send(http.MethodGet, zonePath(zoneID), ""), http.StatusOK); !reflect.DeepEqual(readZone, wantZone) {
			test.Errorf("after %s GET answers %v, want %v", step.body, readZone, wantZone)
		}
	}
	listedZones := jsonFields(test, api.send(http.MethodGet, zonesPath, ""), http.StatusOK)
	if want := map[string]any{"zones": []any{otherZone, wantZone}}; !reflect.DeepEqual(listedZones, want) {
		test.Errorf("listed %v, want %v", listedZones, want)
	}

	response := api.send(http.MethodDelete, zonePath(zoneID), "")
	if response.Code != http.StatusNoContent || response.Body.Len() != 0 {
		test.Errorf("DELETE answers %d with %q, want 204 without a body", response.Code, response.Body.String())
	}
	listedZones = jsonFields(test, api.send(http.MethodGet, zonesPath, ""), http.StatusOK)
	if want := map[string]any{"zones": []any{otherZone}}; !reflect.DeepEqual(listedZones, want) {
		test.Errorf("after the delete %v are listed, want %v", listedZones, want)
	}
	for _, record := range api.auditRecords(test) {
		if strings.HasPrefix(record.Action, "zone.") && record.SourceIP != "192.0.2.44" {
			test.Errorf("audited %+v, want the caller's address 192.0.2.44", record)
		}
	}
}

// AC-1: a zone that doesn't exist, or is gone already, is a 404 problem of every
// operation on one zone, whatever its ID looks like.
func TestAnUnknownZoneIsA404Problem(test *testing.T) {
	api := newMachineAPI(test)
	deletedID := api.createZone(test, `{"name": "DMZ"}`)
	api.send(http.MethodDelete, zonePath(deletedID), "")
	for _, zoneID := range []string{deletedID, unknownZoneID, "DMZ", "..%2F..%2Fversion", "%27%20OR%201=1"} {
		for _, response := range []*httptest.ResponseRecorder{
			api.send(http.MethodGet, zonePath(zoneID), ""), api.send(http.MethodPatch, zonePath(zoneID), `{"name": "Lab"}`),
			api.send(http.MethodDelete, zonePath(zoneID), ""),
		} {
			if detail := checkProblem(test, response, http.StatusNotFound); detail != unknownZoneDetail {
				test.Errorf("ID %q: detail %q, want %q", zoneID, detail, unknownZoneDetail)
			}
		}
	}
}

// AC-1: a body with anything wrong is a 400 problem that points at the wrong
// fields, null included, and is said before a 404 or a 409. Nothing is stored.
func TestInvalidZonesAreRefused(test *testing.T) {
	api := newMachineAPI(test)
	zoneID := api.createZone(test, `{"name": "DMZ", "exposed": true}`)
	const createOnly, changeOnly = "creates only", "changes only"
	for _, testCase := range []struct{ body, wantPointers, onlyRequest string }{
		{`{}`, "/name", createOnly},
		{`{"exposed": true}`, "/name", createOnly},
		{`{"name": ""}`, "/name", ""},
		{`{"name": null}`, "/name", ""},
		{`{"name": 5}`, "/name", ""},
		{`{"name": " Lab"}`, "/name", ""},
		{`{"name": "Lab\u202e"}`, "/name", ""},
		{`{"name": "` + strings.Repeat("n", 65) + `"}`, "/name", ""},
		{`{"name": "Lab", "exposed": null}`, "/exposed", ""},
		{`{"name": "Lab", "exposed": "true"}`, "/exposed", ""},
		{`{"name": "Lab", "exposed": 1}`, "/exposed", ""},
		{`{"name": "Lab", "id": "x", "machineCount": 3}`, "/id /machineCount", ""},
		{`{"name": 5, "exposed": null, "a/b": 1}`, "/name /exposed /a~1b", ""},
		// The name is another's: what is invalid is said first.
		{`{"name": "dmz", "exposed": null}`, "/exposed", ""},
		// A wrong type doesn't hide a wrong name.
		{`{"name": "", "exposed": null}`, "/exposed /name", changeOnly},
		{`{"name": "Lab", "name": "Attic"}`, "", ""},
		{`[]`, "", ""},
		{`null`, "", ""},
		{`not JSON`, "", ""},
		{``, "", ""},
		{"{\"name\": \"Lab\xff\"}", "", ""},
	} {
		var responses []*httptest.ResponseRecorder
		if testCase.onlyRequest != changeOnly {
			responses = append(responses, api.send(http.MethodPost, zonesPath, testCase.body))
		}
		if testCase.onlyRequest != createOnly {
			responses = append(responses, api.send(http.MethodPatch, zonePath(zoneID), testCase.body),
				api.send(http.MethodPatch, zonePath(unknownZoneID), testCase.body))
		}
		for _, response := range responses {
			checkProblem(test, response, http.StatusBadRequest)
			if pointers := problemPointers(test, response); pointers != testCase.wantPointers {
				test.Errorf("%s: the errors point at %q, want %q", testCase.body, pointers, testCase.wantPointers)
			}
		}
	}
	listedZones := jsonFields(test, api.send(http.MethodGet, zonesPath, ""), http.StatusOK)
	wantZones := map[string]any{"zones": []any{map[string]any{"id": zoneID, "name": "DMZ", "exposed": true, "machineCount": 0.0}}}
	if !reflect.DeepEqual(listedZones, wantZones) || len(api.auditRecords(test)) != 1 {
		test.Errorf("after refused requests %v are listed, want %v, and one audit entry", listedZones, wantZones)
	}
}

// AC-1: a name that another zone has, in whatever case, is a plain 409 problem,
// for a new zone and for a renamed one, and changes nothing.
func TestADuplicateZoneNameIsA409Problem(test *testing.T) {
	api := newMachineAPI(test)
	api.createZone(test, `{"name": "Büro"}`)
	secondZoneID := api.createZone(test, `{"name": "Lab"}`)
	for _, response := range []*httptest.ResponseRecorder{
		api.send(http.MethodPost, zonesPath, `{"name": "BÜRO"}`),
		api.send(http.MethodPatch, zonePath(secondZoneID), `{"name": "büro", "exposed": true}`),
	} {
		if detail := checkProblem(test, response, http.StatusConflict); detail != takenNameDetail {
			test.Errorf("detail %q, want %q", detail, takenNameDetail)
		}
		if fields := map[string]any{}; json.Unmarshal(response.Body.Bytes(), &fields) != nil || len(fields) != 4 {
			test.Errorf("the problem is %s, want only type, title, status and detail", response.Body.String())
		}
	}
	if secondZone := jsonFields(test, api.send(http.MethodGet, zonePath(secondZoneID), ""), http.StatusOK); secondZone["name"] != "Lab" || secondZone["exposed"] != false {
		test.Errorf("after the conflict the zone is %v, want it as it was", secondZone)
	}
}

// AC-1: a machine's zone is set at registration and by PATCH, where null and at
// registration also a missing zoneId mean none. The machine's entry, alone and
// in the list, has zoneId and beside it the zone's name and exposed flag as they
// are now, and neither without a zone.
func TestAMachineHasAZone(test *testing.T) {
	api := newMachineAPI(test)
	zoneID := api.createZone(test, `{"name": "DMZ", "exposed": true}`)
	machineInZoneID := api.registerIn(test, "web", zoneID)
	machineWithoutZoneID := api.register(test, `{"address": "a.example", "displayName": "a", "platform": "linux"}`).MachineID
	machineWithNullZoneID := api.register(test, `{"address": "b.example", "displayName": "b", "platform": "linux", "zoneId": null}`).MachineID

	checkZone := func(when, machineID string, machine map[string]any, wantZone map[string]any) {
		test.Helper()
		shownID, hasID := machine["zoneId"]
		shownZone, hasZone := machine["zone"]
		if wantZone == nil && !hasID && !hasZone {
			return
		}
		if wantZone == nil || shownID != zoneID || !reflect.DeepEqual(shownZone, any(wantZone)) {
			test.Errorf("%s: machine %s has zoneId %v and zone %v, want %v", when, machineID, shownID, shownZone, wantZone)
		}
	}
	checkZone("registered in it", machineInZoneID, api.get(test, machineInZoneID), map[string]any{"name": "DMZ", "exposed": true})
	checkZone("registered without", machineWithoutZoneID, api.get(test, machineWithoutZoneID), nil)
	checkZone("registered with null", machineWithNullZoneID, api.get(test, machineWithNullZoneID), nil)

	assignZoneBody, clearZoneBody := fmt.Sprintf(`{"zoneId": "%s"}`, zoneID), `{"zoneId": null}`
	checkZone("assigned", machineWithoutZoneID, machineFields(test, api.patch(machineWithoutZoneID, assignZoneBody)), map[string]any{"name": "DMZ", "exposed": true})
	checkZone("renamed", machineWithoutZoneID, machineFields(test, api.patch(machineWithoutZoneID, `{"displayName": "c"}`)), map[string]any{"name": "DMZ", "exposed": true})
	checkZone("unassigned", machineInZoneID, machineFields(test, api.patch(machineInZoneID, clearZoneBody)), nil)
	checkZone("assigned again", machineInZoneID, machineFields(test, api.patch(machineInZoneID, assignZoneBody)), map[string]any{"name": "DMZ", "exposed": true})

	// It refers to the zone by ID, so it shows what becomes of the zone.
	jsonFields(test, api.send(http.MethodPatch, zonePath(zoneID), `{"name": "Perimeter", "exposed": false}`), http.StatusOK)
	listMachinesByID := func() map[string]any {
		machinesByID := map[string]any{}
		entries, _ := jsonFields(test, api.send(http.MethodGet, "/api/v1/machines", ""), http.StatusOK)["machines"].([]any)
		for _, entry := range entries {
			machine, _ := entry.(map[string]any)
			machinesByID[fmt.Sprint(machine["id"])] = machine
		}
		return machinesByID
	}
	for machineID, machine := range listMachinesByID() {
		wantZone := map[string]any{"name": "Perimeter", "exposed": false}
		if machineID == machineWithNullZoneID {
			wantZone = nil
		}
		checkZone("after the zone changed", machineID, machine.(map[string]any), wantZone)
	}
	if response := api.send(http.MethodDelete, zonePath(zoneID), ""); response.Code != http.StatusNoContent {
		test.Fatalf("deleting a zone with two machines in it answers %d, want 204", response.Code)
	}
	machinesAfterDelete := listMachinesByID()
	if len(machinesAfterDelete) != 3 {
		test.Errorf("%d machines are listed after the zone was deleted, want all 3", len(machinesAfterDelete))
	}
	for machineID, machine := range machinesAfterDelete {
		checkZone("after the zone was deleted", machineID, machine.(map[string]any), nil)
	}
}

// AC-1: a zone that doesn't exist is a 400 at /zoneId, before a conflict of the
// address. A value that is neither a string nor null is named with the other
// wrong fields. Neither changes anything.
func TestAMachinesInvalidZoneIsRefused(test *testing.T) {
	api := newMachineAPI(test)
	zoneID := api.createZone(test, `{"name": "DMZ"}`)
	machineID := api.registerIn(test, "web", zoneID)
	api.registerIn(test, "mail", zoneID)
	machineBefore := api.get(test, machineID)
	for _, unknownID := range []string{unknownZoneID, "", "DMZ", strings.ToUpper(zoneID), "' OR 1=1 --"} {
		// The address is the other machine's, too.
		checkUnknownZone(test, api.patch(machineID, fmt.Sprintf(`{"address": "mail.example", "zoneId": "%s"}`, unknownID)))
		checkUnknownZone(test, api.post("/api/v1/machines",
			fmt.Sprintf(`{"address": "mail.example", "displayName": "c", "platform": "linux", "zoneId": "%s"}`, unknownID)))
	}
	for _, wrongType := range []string{`5`, `true`, `{}`, `["` + zoneID + `"]`} {
		for _, response := range []*httptest.ResponseRecorder{
			api.patch(machineID, `{"port": "x", "zoneId": `+wrongType+`}`),
			api.post("/api/v1/machines", `{"address": "c.example", "port": "x", "displayName": "c", "platform": "linux", "zoneId": `+wrongType+`}`),
		} {
			checkProblem(test, response, http.StatusBadRequest)
			if pointers := problemPointers(test, response); pointers != "/port /zoneId" {
				test.Errorf("zoneId %s: the errors point at %q, want /port /zoneId", wrongType, pointers)
			}
		}
	}
	if machineAfter := api.get(test, machineID); !reflect.DeepEqual(machineAfter, machineBefore) || len(api.auditRecords(test)) != 3 {
		test.Errorf("after refused requests the machine is %v, want %v, and only the 3 audit entries from before", machineAfter, machineBefore)
	}
}

// atOnce runs both requests at the same time and returns their responses.
func atOnce(sendFirst, sendSecond func() *httptest.ResponseRecorder) (firstResponse, secondResponse *httptest.ResponseRecorder) {
	var requests sync.WaitGroup
	start := make(chan struct{})
	requests.Go(func() {
		<-start
		firstResponse = sendFirst()
	})
	requests.Go(func() {
		<-start
		secondResponse = sendSecond()
	})
	close(start)
	requests.Wait()
	return firstResponse, secondResponse
}

// raceRounds is how often a test of two requests at once tries them: which one
// comes first differs from round to round.
const raceRounds = 25

// AC-1: a zone that is deleted while a machine is assigned to it or registered
// in it: the delete always goes through, the other request succeeds or says that
// there is no such zone, and the machine has no zone afterwards.
func TestAZoneIsDeletedWhileAMachineGetsIt(test *testing.T) {
	api := newMachineAPI(test)
	machineID := api.register(test, `{"address": "nas.example", "displayName": "NAS", "platform": "linux"}`).MachineID
	for round := range raceRounds {
		for name, assign := range map[string]func(zoneID string) *httptest.ResponseRecorder{
			"assigned": func(zoneID string) *httptest.ResponseRecorder {
				return api.patch(machineID, fmt.Sprintf(`{"zoneId": "%s"}`, zoneID))
			},
			"registered": func(zoneID string) *httptest.ResponseRecorder {
				return api.post("/api/v1/machines",
					fmt.Sprintf(`{"address": "host%d.example", "displayName": "host", "platform": "linux", "zoneId": "%s"}`, round, zoneID))
			},
			"registered with a color": func(zoneID string) *httptest.ResponseRecorder {
				return api.post("/api/v1/machines",
					fmt.Sprintf(`{"address": "teal%d.example", "displayName": "host", "platform": "linux", "chipColor": "teal", "zoneId": "%s"}`, round, zoneID))
			},
		} {
			zoneID := api.createZone(test, `{"name": "DMZ"}`)
			assignResponse, deleteResponse := atOnce(
				func() *httptest.ResponseRecorder { return assign(zoneID) },
				func() *httptest.ResponseRecorder { return api.send(http.MethodDelete, zonePath(zoneID), "") },
			)
			if deleteResponse.Code != http.StatusNoContent {
				test.Errorf("%s: the delete answers %d %s, want 204", name, deleteResponse.Code, deleteResponse.Body.String())
			}
			if assignResponse.Code != http.StatusOK && assignResponse.Code != http.StatusCreated {
				checkUnknownZone(test, assignResponse)
			}
		}
	}
	if body, _ := api.list(test); strings.Contains(body, "zone") {
		test.Errorf("after every zone was deleted the machines are %s, want none with a zone", body)
	}
}

// deleteZoneSlowly deletes a zone as the hub does, and commits only once
// sendMeanwhile has run for a while, which has to wait for it if it writes. It
// returns the response of sendMeanwhile.
func (api *machineAPI) deleteZoneSlowly(test *testing.T, zoneID string, sendMeanwhile func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	test.Helper()
	transaction, beginError := api.mainDatabase.BeginTx(context.Background(), nil)
	if beginError != nil {
		test.Fatal(beginError)
	}
	defer func() {
		// After the commit there is nothing to roll back, which isn't a failure.
		_ = transaction.Rollback()
	}()
	for _, statement := range []string{"UPDATE machines SET zone_id = NULL WHERE zone_id = ?", "DELETE FROM zones WHERE id = ?"} {
		if _, deleteError := transaction.ExecContext(context.Background(), statement, zoneID); deleteError != nil {
			test.Fatal(deleteError)
		}
	}
	responses := make(chan *httptest.ResponseRecorder, 1)
	go func() { responses <- sendMeanwhile() }()
	// Long enough for a request that wrongly read the zone before it had the
	// write lock to have done so. A correct one passes however long this is.
	time.Sleep(50 * time.Millisecond)
	commitError := transaction.Commit()
	// Before the test can fail, or the request would still be served while the
	// databases are closed.
	response := <-responses
	if commitError != nil {
		test.Fatal(commitError)
	}
	return response
}

// AC-1: the zone is looked up once the request has the write lock: one that is
// being deleted just then is a 400 at /zoneId, never a 500.
func TestAZoneIsLookedUpWithTheWriteLock(test *testing.T) {
	api := newMachineAPI(test)
	machineID := api.register(test, `{"address": "nas.example", "displayName": "NAS", "platform": "linux"}`).MachineID
	for name, assign := range map[string]func(zoneID string) *httptest.ResponseRecorder{
		"PATCH": func(zoneID string) *httptest.ResponseRecorder {
			return api.patch(machineID, fmt.Sprintf(`{"zoneId": "%s"}`, zoneID))
		},
		"POST": func(zoneID string) *httptest.ResponseRecorder {
			return api.post("/api/v1/machines", fmt.Sprintf(`{"address": "a.example", "displayName": "a", "platform": "linux", "zoneId": "%s"}`, zoneID))
		},
		// With a color it doesn't have to read those in use.
		"POST with a color": func(zoneID string) *httptest.ResponseRecorder {
			return api.post("/api/v1/machines",
				fmt.Sprintf(`{"address": "b.example", "displayName": "b", "platform": "linux", "chipColor": "teal", "zoneId": "%s"}`, zoneID))
		},
	} {
		test.Run(name, func(test *testing.T) {
			zoneID := api.createZone(test, `{"name": "DMZ"}`)
			checkUnknownZone(test, api.deleteZoneSlowly(test, zoneID, func() *httptest.ResponseRecorder { return assign(zoneID) }))
		})
	}
}

// AC-1: of two zones that get the same name at once, created, renamed or one of
// each, one gets it and the other is a 409. A zone that is renamed, or deleted,
// while it's deleted is changed or a 404.
func TestZonesChangeAtOnce(test *testing.T) {
	api := newMachineAPI(test)
	firstID, secondID := api.createZone(test, `{"name": "first"}`), api.createZone(test, `{"name": "second"}`)
	create := func(name string) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder {
			return api.send(http.MethodPost, zonesPath, fmt.Sprintf(`{"name": "%s"}`, name))
		}
	}
	rename := func(zoneID, name string) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder {
			return api.send(http.MethodPatch, zonePath(zoneID), fmt.Sprintf(`{"name": "%s"}`, name))
		}
	}
	remove := func(zoneID string) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder { return api.send(http.MethodDelete, zonePath(zoneID), "") }
	}
	for round := range raceRounds {
		for name, pair := range map[string][2]func() *httptest.ResponseRecorder{
			"created":             {create(fmt.Sprintf("Created %d", round)), create(fmt.Sprintf("CREATED %d", round))},
			"renamed":             {rename(firstID, fmt.Sprintf("Renamed %d", round)), rename(secondID, fmt.Sprintf("RENAMED %d", round))},
			"created and renamed": {create(fmt.Sprintf("Mixed %d", round)), rename(secondID, fmt.Sprintf("MIXED %d", round))},
		} {
			firstResponse, secondResponse := atOnce(pair[0], pair[1])
			refusedResponse := firstResponse
			if firstResponse.Code < http.StatusBadRequest {
				refusedResponse = secondResponse
			}
			if firstResponse.Code >= http.StatusBadRequest && secondResponse.Code >= http.StatusBadRequest {
				test.Errorf("%s: both are refused, with %d and %d", name, firstResponse.Code, secondResponse.Code)
			}
			if detail := checkProblem(test, refusedResponse, http.StatusConflict); detail != takenNameDetail {
				test.Errorf("%s: detail %q, want %q", name, detail, takenNameDetail)
			}
		}

		renamedAndDeletedID := api.createZone(test, fmt.Sprintf(`{"name": "Gone %d"}`, round))
		renameResponse, deleteResponse := atOnce(rename(renamedAndDeletedID, fmt.Sprintf("Going %d", round)), remove(renamedAndDeletedID))
		if deleteResponse.Code != http.StatusNoContent {
			test.Errorf("a delete beside a rename answers %d %s, want 204", deleteResponse.Code, deleteResponse.Body.String())
		}
		if renameResponse.Code != http.StatusOK {
			checkProblem(test, renameResponse, http.StatusNotFound)
		}
		deletedTwiceID := api.createZone(test, fmt.Sprintf(`{"name": "Twice %d"}`, round))
		firstDeleteResponse, secondDeleteResponse := atOnce(remove(deletedTwiceID), remove(deletedTwiceID))
		if firstDeleteResponse.Code+secondDeleteResponse.Code != http.StatusNoContent+http.StatusNotFound {
			test.Errorf("two deletes at once answer %d and %d, want 204 and 404", firstDeleteResponse.Code, secondDeleteResponse.Code)
		}
	}
}
