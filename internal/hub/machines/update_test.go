package machines

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"elohim/internal/hub/audit"
	"elohim/internal/shared/agentprotocol"
)

// Tests for spec m1/agent-update; AC numbers refer to it.

// sentOrders are the updates a fakeDialer was told to send.
type sentOrders struct {
	mutex     sync.Mutex // guards byMachine
	byMachine map[string][]UpdateOrder
}

func (orders *sentOrders) add(machineID string, order UpdateOrder) {
	orders.mutex.Lock()
	defer orders.mutex.Unlock()
	if orders.byMachine == nil {
		orders.byMachine = map[string][]UpdateOrder{}
	}
	orders.byMachine[machineID] = append(orders.byMachine[machineID], order)
}

func (orders *sentOrders) of(machineID string) []UpdateOrder {
	orders.mutex.Lock()
	defer orders.mutex.Unlock()
	return slices.Clone(orders.byMachine[machineID])
}

func testOffer(releaseVersion string) *UpdateOffer {
	return &UpdateOffer{
		Version: releaseVersion, Manifest: []byte("manifest"), ManifestSignature: []byte("signature"),
		ReleaseFilesURL: "https://example.com/releases", AgentImageRepository: "ghcr.io/owner/elohim-agent",
	}
}

// registerUp registers a machine that is up with an agent of agentVersion.
func (registry testRegistry) registerUp(test *testing.T, displayName, agentVersion string) string {
	test.Helper()
	machineID := registry.mustRegister(test, displayName, 7475, displayName).MachineID
	registry.presentCurrentCertificate(test, machineID)
	registry.dialer.connections[machineID] = ConnectionUp
	registry.reportVersion(test, machineID, agentVersion)
	return machineID
}

// reportVersion stores a report of agentVersion for the machine.
func (registry testRegistry) reportVersion(test *testing.T, machineID, agentVersion string) {
	test.Helper()
	registry.execute(test, "UPDATE machines SET agent_version = ?, agent_os = 'linux', agent_architecture = 'amd64', agent_hostname = 'host' WHERE id = ?",
		agentVersion, machineID)
}

// updateOf returns the machine's update state with releaseVersion as the hub's
// release.
func (registry testRegistry) updateOf(test *testing.T, machineID, releaseVersion string) *UpdateStatus {
	test.Helper()
	listed, listError := registry.List(context.Background(), releaseVersion)
	if listError != nil {
		test.Fatal(listError)
	}
	for _, machine := range listed {
		if machine.ID == machineID {
			return machine.Update
		}
	}
	test.Fatalf("machine %s isn't listed", machineID)
	return nil
}

// updateRecords returns the audit entries about updates, oldest first.
func (registry testRegistry) updateRecords(test *testing.T) []audit.Record {
	test.Helper()
	var about []audit.Record
	for _, record := range registry.auditRecords(test) {
		if strings.HasPrefix(record.Action, "machine.update_") {
			about = append(about, record)
		}
	}
	return about
}

// mustRequest requests an update to releaseVersion and returns its order.
func (registry testRegistry) mustRequest(test *testing.T, machineID, releaseVersion string) UpdateOrder {
	test.Helper()
	if requestError := registry.RequestUpdate(context.Background(), machineID, testOffer(releaseVersion), testCaller); requestError != nil {
		test.Fatal(requestError)
	}
	orders := registry.dialer.orders.of(machineID)
	return orders[len(orders)-1]
}

// AC-3, AC-11: a request is recorded, audited and given to the dialer with
// what the agent needs, for an agent that is older or newer than the release
// or of no release at all. The machine then lists as updating since now.
func TestRequestUpdateRecordsTheUpdate(test *testing.T) {
	for _, agentVersion := range []string{"v0.2.0", "v0.4.0", "dev"} {
		registry := newTestRegistry(test)
		machineID := registry.registerUp(test, "nas", agentVersion)
		if got, want := registry.updateOf(test, machineID, "0.3.0"), (UpdateStatus{State: UpdateAvailable, TargetVersion: "0.3.0"}); got == nil || *got != want {
			test.Errorf("%s: before the request the update is %+v, want %+v", agentVersion, got, want)
		}

		order := registry.mustRequest(test, machineID, "0.3.0")
		if !reflect.DeepEqual(order.Offer, *testOffer("0.3.0")) || !order.RequestedAt.Equal(registry.clock.now()) || !idPattern.MatchString(order.ID) {
			test.Errorf("%s: the dialer got %+v, want the offer, the time and an ID", agentVersion, order)
		}
		want := UpdateStatus{State: UpdateRunning, TargetVersion: "0.3.0", RequestedAt: registry.clock.now()}
		if got := registry.updateOf(test, machineID, "0.3.0"); got == nil || got.State != want.State || got.TargetVersion != want.TargetVersion ||
			!got.RequestedAt.Equal(want.RequestedAt) || got.Failure != "" {
			test.Errorf("%s: after the request the update is %+v, want %+v", agentVersion, got, want)
		}
		records := registry.updateRecords(test)
		wantDetails := map[string]any{"updateId": order.ID, "targetVersion": "0.3.0"}
		if len(records) != 1 || records[0].Action != "machine.update_requested" || records[0].ActorType != audit.ActorUser ||
			records[0].Result != audit.ResultSuccess || records[0].ActorID != testCaller.UserID || records[0].SessionID != testCaller.SessionID || records[0].SourceIP != testSourceIP || records[0].TargetID != machineID ||
			records[0].TargetName != "nas" || !reflect.DeepEqual(records[0].Details, wantDetails) {
			test.Errorf("%s: audited %+v, want one request with %v", agentVersion, records, wantDetails)
		}
	}
}

// AC-3: a request that can't be met is refused with its cause, which is
// audited as a failure. Nothing is recorded and no agent is told.
func TestRequestUpdateRefusals(test *testing.T) {
	const machineName = "nas"
	withConnection := func(status ConnectionStatus) func(test *testing.T, registry testRegistry, machineID string) {
		return func(_ *testing.T, registry testRegistry, machineID string) {
			registry.dialer.connections[machineID] = status
		}
	}
	withVersion := func(agentVersion string) func(test *testing.T, registry testRegistry, machineID string) {
		return func(test *testing.T, registry testRegistry, machineID string) {
			registry.reportVersion(test, machineID, agentVersion)
		}
	}
	cases := map[string]struct {
		prepare func(test *testing.T, registry testRegistry, machineID string)
		offer   *UpdateOffer
		want    UpdateRefusal
	}{
		"no verified release":  {prepare: withVersion("v0.2.0"), offer: nil, want: RefusalNoVerifiedRelease},
		"not connected":        {prepare: withConnection(ConnectionNone), offer: testOffer("0.3.0"), want: RefusalNotUp},
		"no heartbeat yet":     {prepare: withConnection(ConnectionEstablished), offer: testOffer("0.3.0"), want: RefusalNotUp},
		"certificate rejected": {prepare: withConnection(ConnectionCertificateRejected), offer: testOffer("0.3.0"), want: RefusalNotUp},
		"certificate expired":  {prepare: withConnection(ConnectionCertificateExpired), offer: testOffer("0.3.0"), want: RefusalNotUp},
		"incompatible":         {prepare: withConnection(ConnectionIncompatible), offer: testOffer("0.3.0"), want: RefusalNotUp},
		"no report": {
			prepare: func(test *testing.T, registry testRegistry, machineID string) {
				registry.execute(test, "UPDATE machines SET agent_version = NULL WHERE id = ?", machineID)
			},
			offer: testOffer("0.3.0"), want: RefusalVersionUnknown,
		},
		"on the release already": {prepare: withVersion("v0.3.0"), offer: testOffer("0.3.0"), want: RefusalAlreadyOnRelease},
	}
	for name, testCase := range cases {
		test.Run(name, func(test *testing.T) {
			registry := newTestRegistry(test)
			machineID := registry.registerUp(test, machineName, "v0.2.0")
			testCase.prepare(test, registry, machineID)

			requestError := registry.RequestUpdate(context.Background(), machineID, testCase.offer, testCaller)
			refused, isRefused := errors.AsType[*UpdateRefusedError](requestError)
			if !isRefused || refused.Refusal != testCase.want {
				test.Fatalf("RequestUpdate returned %v, want the refusal %s", requestError, testCase.want)
			}
			records := registry.updateRecords(test)
			wantDetails := map[string]any{"cause": string(testCase.want)}
			if len(records) != 1 || records[0].Action != "machine.update_requested" || records[0].Result != audit.ResultFailure ||
				records[0].TargetID != machineID || records[0].TargetName != machineName || !reflect.DeepEqual(records[0].Details, wantDetails) {
				test.Errorf("audited %+v, want one failed request with %v", records, wantDetails)
			}
			var updateID sql.NullString
			scanError := registry.mainDatabase.QueryRowContext(context.Background(), "SELECT update_id FROM machines WHERE id = ?", machineID).Scan(&updateID)
			if scanError != nil || updateID.Valid {
				test.Errorf("an update is stored: %v, error %v", updateID, scanError)
			}
			if orders := registry.dialer.orders.of(machineID); len(orders) != 0 {
				test.Errorf("the dialer got %+v, want nothing", orders)
			}
		})
	}
}

// AC-3: a machine that isn't registered is ErrNotFound, and isn't audited.
func TestRequestUpdateOfAnUnknownMachine(test *testing.T) {
	registry := newTestRegistry(test)
	requestError := registry.RequestUpdate(context.Background(), strings.Repeat("a", 26), testOffer("0.3.0"), testCaller)
	if !errors.Is(requestError, ErrNotFound) {
		test.Errorf("RequestUpdate returned %v, want ErrNotFound", requestError)
	}
	if records := registry.auditRecords(test); len(records) != 0 {
		test.Errorf("audited %+v, want nothing", records)
	}
}

// AC-3: of many requests at once exactly one is recorded; the others are
// refused because an update is in progress.
func TestOneOfManyRequestsAtOnceWins(test *testing.T) {
	const requestCount = 8
	registry := newTestRegistry(test)
	machineID := registry.registerUp(test, "nas", "v0.2.0")
	outcomes := make(chan error, requestCount)
	for range requestCount {
		go func() {
			outcomes <- registry.RequestUpdate(context.Background(), machineID, testOffer("0.3.0"), testCaller)
		}()
	}
	acceptedCount := 0
	for range requestCount {
		outcome := <-outcomes
		if outcome == nil {
			acceptedCount++
			continue
		}
		if refused, isRefused := errors.AsType[*UpdateRefusedError](outcome); !isRefused || refused.Refusal != RefusalUpdateInProgress {
			test.Errorf("a request returned %v, want it refused for the update in progress", outcome)
		}
	}
	if orders := registry.dialer.orders.of(machineID); acceptedCount != 1 || len(orders) != 1 {
		test.Errorf("%d requests were accepted and %d sent, want one", acceptedCount, len(orders))
	}
	if records := registry.updateRecords(test); len(records) != requestCount {
		test.Errorf("%d audit entries, want one per request", len(records))
	}
}

// AC-3, AC-11: an update is in progress for 10 minutes unless it ends sooner.
// A request after that replaces it, and the outcome nobody has recorded yet is
// audited first, once.
func TestRequestUpdateAfterAnUpdateThatTimedOut(test *testing.T) {
	registry := newTestRegistry(test)
	machineID := registry.registerUp(test, "nas", "v0.2.0")
	first := registry.mustRequest(test, machineID, "0.3.0")
	registry.clock.advance(UpdateTimeout - time.Millisecond)
	requestError := registry.RequestUpdate(context.Background(), machineID, testOffer("0.3.0"), testCaller)
	if refused, isRefused := errors.AsType[*UpdateRefusedError](requestError); !isRefused || refused.Refusal != RefusalUpdateInProgress {
		test.Fatalf("just before 10 minutes RequestUpdate returned %v, want it refused for the update in progress", requestError)
	}

	registry.clock.advance(time.Millisecond)
	if got := registry.updateOf(test, machineID, "0.3.0"); got == nil || got.State != UpdateFailed || got.Failure != UpdateTimedOut {
		test.Errorf("after 10 minutes the update is %+v, want it failed for its timeout", got)
	}
	second := registry.mustRequest(test, machineID, "0.3.0")
	if second.ID == first.ID {
		test.Error("the second update has the first one's ID")
	}
	if got := registry.updateOf(test, machineID, "0.3.0"); got == nil || got.State != UpdateRunning || got.Failure != "" {
		test.Errorf("after the second request the update is %+v, want it running", got)
	}
	// The dialer comes too late for the first one.
	registry.mustEnd(test, machineID, first.ID, UpdateTimedOut)
	if got := registry.updateOf(test, machineID, "0.3.0"); got == nil || got.State != UpdateRunning {
		test.Errorf("the first update's outcome changed the second to %+v", got)
	}
	records := registry.updateRecords(test)
	actions := make([]string, 0, len(records))
	for _, record := range records {
		actions = append(actions, record.Action)
	}
	want := []string{"machine.update_requested", "machine.update_requested", "machine.update_failed", "machine.update_requested"}
	if !slices.Equal(actions, want) || !reflect.DeepEqual(records[2].Details, map[string]any{"updateId": first.ID, "targetVersion": "0.3.0", "reason": "timeout"}) {
		test.Errorf("audited %+v, want the first update's timeout before the second request", records)
	}
}

func (registry testRegistry) mustEnd(test *testing.T, machineID, updateID string, failure UpdateFailure) {
	test.Helper()
	endError := EndUpdate(context.Background(), registry.mainDatabase, registry.auditLog, machineID, updateID, failure, registry.clock.now())
	if endError != nil {
		test.Fatal(endError)
	}
}

// AC-11: each update has one outcome, with one audit entry: whatever is
// recorded after the first changes nothing.
func TestAnUpdateEndsOnce(test *testing.T) {
	for failure, wantAction := range map[UpdateFailure]string{UpdateFailureNone: "machine.update_succeeded", UpdateInterrupted: "machine.update_failed"} {
		registry := newTestRegistry(test)
		machineID := registry.registerUp(test, "nas", "v0.2.0")
		order := registry.mustRequest(test, machineID, "0.3.0")
		registry.mustEnd(test, machineID, order.ID, failure)
		registry.mustEnd(test, machineID, order.ID, UpdateTimedOut)
		registry.mustEnd(test, machineID, order.ID, UpdateFailureNone)

		outcomes := registry.updateRecords(test)[1:]
		wantDetails := map[string]any{"updateId": order.ID, "targetVersion": "0.3.0"}
		wantResult := audit.ResultSuccess
		if failure != UpdateFailureNone {
			wantDetails["reason"], wantResult = string(failure), audit.ResultFailure
		}
		if len(outcomes) != 1 || outcomes[0].Action != wantAction || outcomes[0].Result != wantResult || outcomes[0].ActorType != audit.ActorSystem ||
			outcomes[0].TargetID != machineID || outcomes[0].TargetName != "nas" || !reflect.DeepEqual(outcomes[0].Details, wantDetails) {
			test.Errorf("audited the outcomes %+v, want one %s with %v", outcomes, wantAction, wantDetails)
		}
	}
}

// AC-11: what the list shows of a machine's update: updating, else failed,
// else available, else nothing.
func TestUpdateStatusOf(test *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	requestedAt := now.Add(-5 * time.Minute)
	update := func(targetVersion string, hasEnded bool, failure UpdateFailure) storedUpdate {
		return storedUpdate{
			id: sql.NullString{String: "update1", Valid: true}, targetVersion: sql.NullString{String: targetVersion, Valid: true},
			requestedAt: sql.NullInt64{Int64: requestedAt.UnixMilli(), Valid: true},
			endedAt:     sql.NullInt64{Int64: now.UnixMilli(), Valid: hasEnded},
			failure:     sql.NullString{String: string(failure), Valid: failure != ""},
		}
	}
	overdue := update("0.3.0", false, "")
	overdue.requestedAt.Int64 = now.Add(-UpdateTimeout).UnixMilli()
	available := &UpdateStatus{State: UpdateAvailable, TargetVersion: "0.3.0"}
	updating := &UpdateStatus{State: UpdateRunning, TargetVersion: "0.3.0", RequestedAt: time.UnixMilli(requestedAt.UnixMilli())}
	failed := func(failure UpdateFailure) *UpdateStatus {
		return &UpdateStatus{State: UpdateFailed, TargetVersion: "0.3.0", RequestedAt: updating.RequestedAt, Failure: failure}
	}
	timedOut := failed(UpdateTimedOut)
	timedOut.RequestedAt = time.UnixMilli(overdue.requestedAt.Int64)

	for name, testCase := range map[string]struct {
		last                         storedUpdate
		agentVersion, releaseVersion string
		want                         *UpdateStatus
	}{
		"older agent":          {storedUpdate{}, "v0.2.0", "0.3.0", available},
		"newer agent":          {storedUpdate{}, "v0.4.0", "0.3.0", available},
		"agent of no release":  {storedUpdate{}, "dev", "0.3.0", available},
		"agent on the release": {storedUpdate{}, "v0.3.0", "0.3.0", nil},
		"no verified release":  {update("0.3.0", false, ""), "v0.2.0", "", nil},
		"no report":            {update("0.3.0", false, ""), "", "0.3.0", nil},
		"updating":             {update("0.3.0", false, ""), "v0.2.0", "0.3.0", updating},
		"updating when the hub's release changed":       {update("0.3.0", false, ""), "v0.2.0", "0.4.0", updating},
		"updating to a release the agent already runs":  {update("0.3.0", false, ""), "v0.3.0", "0.3.0", nil},
		"past its time, and not recorded yet":           {overdue, "v0.2.0", "0.3.0", timedOut},
		"failed":                                        {update("0.3.0", true, UpdateInterrupted), "v0.2.0", "0.3.0", failed(UpdateInterrupted)},
		"failed with a code this hub doesn't know":      {update("0.3.0", true, "codeOfALaterHub"), "v0.2.0", "0.3.0", failed(UpdateFailureOther)},
		"failed, and then on the target version":        {update("0.3.0", true, UpdateTimedOut), "v0.3.0", "0.3.0", nil},
		"failed, and then the hub's release changed":    {update("0.2.0", true, UpdateTimedOut), "v0.1.0", "0.3.0", available},
		"succeeded, and then put back on the old image": {update("0.3.0", true, ""), "v0.2.0", "0.3.0", available},
	} {
		got := updateStatusOf(testCase.last, testCase.agentVersion, testCase.releaseVersion, now)
		if !reflect.DeepEqual(got, testCase.want) {
			test.Errorf("%s: the update is %+v, want %+v", name, got, testCase.want)
		}
	}
}

// AC-11: the list has an update state whether or not the machine is up, and
// the protocol major of an agent that gave one.
func TestListShowsTheUpdateOfAMachineThatIsDown(test *testing.T) {
	registry := newTestRegistry(test)
	machineID := registry.registerUp(test, "nas", "v0.2.0")
	registry.mustRequest(test, machineID, "0.3.0")
	if major := registry.mustList(test)[0].AgentProtocolMajor; major != nil {
		test.Errorf("before a handshake the protocol major is %d, want none", *major)
	}
	registry.dialer.connections = map[string]ConnectionStatus{}
	registry.execute(test, "UPDATE machines SET agent_protocol_major = 4294967295 WHERE id = ?", machineID)
	if got := registry.updateOf(test, machineID, "0.3.0"); got == nil || got.State != UpdateRunning {
		test.Errorf("the update of a machine that is down is %+v, want it updating", got)
	}
	if major := registry.mustList(test)[0].AgentProtocolMajor; major == nil || *major != 4294967295 {
		test.Errorf("the protocol major is %v, want the stored one", major)
	}
}

// AC-11: an agent's code has the protocol's name in the API's spelling, and
// one that the hub doesn't know is "other". No two codes have one spelling.
func TestAgentUpdateFailure(test *testing.T) {
	for code, want := range map[agentprotocol.UpdateFailure]UpdateFailure{
		agentprotocol.UpdateFailure_UPDATE_FAILURE_SIGNATURE_INVALID:         "signatureInvalid",
		agentprotocol.UpdateFailure_UPDATE_FAILURE_RELEASE_FILES_URL_MISSING: "releaseFilesUrlMissing",
		agentprotocol.UpdateFailure_UPDATE_FAILURE_REDIRECT_REFUSED:          "redirectRefused",
		agentprotocol.UpdateFailure_UPDATE_FAILURE_UNSPECIFIED:               UpdateFailureOther,
		agentprotocol.UpdateFailure(9999):                                    UpdateFailureOther,
		agentprotocol.UpdateFailure(-1):                                      UpdateFailureOther,
	} {
		if got := AgentUpdateFailure(code); got != want {
			test.Errorf("code %d is %q, want %q", code, got, want)
		}
	}
	distinct := map[UpdateFailure]struct{}{}
	for _, failure := range UpdateFailures() {
		distinct[failure] = struct{}{}
	}
	// Six of the hub's own; the protocol's unspecified one is no code.
	if want := 6 + len(agentprotocol.UpdateFailure_name) - 1; len(distinct) != want || len(UpdateFailures()) != want {
		test.Errorf("the codes are %v, want %d different ones", slices.Sorted(maps.Keys(distinct)), want)
	}
}
