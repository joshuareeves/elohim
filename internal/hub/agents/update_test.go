package agents

import (
	"bytes"
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"elohim/internal/hub/audit"
	"elohim/internal/hub/machines"
	"elohim/internal/shared/agenthandshake"
	"elohim/internal/shared/agentprotocol"
)

// Tests for spec m1/agent-update, ACs 3, 4 and 11: telling an agent to
// update, and the update's outcome.

const heartbeatMethod = agentprotocol.Agent_Heartbeat_FullMethodName
const startUpdateMethod = agentprotocol.Agent_StartUpdate_FullMethodName

// updatableAgent is a machine with a fake agent that reports its version and
// can be told to update.
type updatableAgent struct {
	reachableMachine
	hub *testHub
	// version is the version in its reports, v0.2.0 until the test sets it.
	version atomic.Pointer[string]
	// requests holds each StartUpdate the agent got.
	requests chan *agentprotocol.StartUpdateRequest
	// stop stops the agent, which leaves its port free.
	stop func()
}

// startUpdateAnswer is how a fake agent answers StartUpdate.
type startUpdateAnswer func(ctx context.Context) (*agentprotocol.StartUpdateResponse, error)

func acceptUpdate(context.Context) (*agentprotocol.StartUpdateResponse, error) {
	return &agentprotocol.StartUpdateResponse{}, nil
}

// reportVersionOn has fake report the version that agentVersion holds.
func reportVersionOn(fake *fakeAgent, agentVersion *atomic.Pointer[string]) {
	fake.report = func() (*agentprotocol.GetConnectionReportResponse, error) {
		return &agentprotocol.GetConnectionReportResponse{ConnectionReport: &agentprotocol.ConnectionReport{
			AgentVersion: *agentVersion.Load(), Os: "linux", Architecture: "amd64", Hostname: "test-machine",
		}}, nil
	}
}

// serveUpdatable serves an enrolled agent that has no update and answers
// StartUpdate with answer, and waits until its machine is up.
func (hub *testHub) serveUpdatable(test *testing.T, answer startUpdateAnswer) *updatableAgent {
	test.Helper()
	agent := &updatableAgent{reachableMachine: hub.leaveEnrolled(test), hub: hub, requests: make(chan *agentprotocol.StartUpdateRequest, 10)}
	agent.setVersion("v0.2.0")
	reportVersionOn(agent.fake, &agent.version)
	agent.reportUpdate(agentprotocol.UpdateState_UPDATE_STATE_NONE, "", 0)
	agent.fake.startUpdate = func(ctx context.Context, request *agentprotocol.StartUpdateRequest) (*agentprotocol.StartUpdateResponse, error) {
		agent.requests <- request
		return answer(ctx)
	}
	agent.stop = serveFakeAgent(test, agent.fake, agent.listener)
	agent.awaitUp(test)
	return agent
}

func (agent *updatableAgent) setVersion(agentVersion string) {
	agent.version.Store(&agentVersion)
}

// reportUpdate sets what the agent's heartbeats say of its update.
func (agent *updatableAgent) reportUpdate(state agentprotocol.UpdateState, updateID string, failure agentprotocol.UpdateFailure) {
	agent.fake.updateStatus.Store(&agentprotocol.UpdateStatus{State: state, UpdateId: updateID, Failure: failure})
}

// awaitUp waits until the machine is up on a connection to the agent as it
// serves now.
func (agent *updatableAgent) awaitUp(test *testing.T) {
	test.Helper()
	agent.hub.eventually(test, "the machine is up", func() bool {
		return agent.fake.callCount(heartbeatMethod) > 0 && agent.hub.dialer.Connections()[agent.id].Status == machines.ConnectionUp
	})
}

// serveAgain stops the agent and serves it again on its port, as after a
// restart, and waits until the machine is up.
func (agent *updatableAgent) serveAgain(test *testing.T) {
	test.Helper()
	agent.stop()
	agent.hub.eventually(test, "the machine is down", func() bool {
		return agent.hub.dialer.Connections()[agent.id].Status == machines.ConnectionNone
	})
	listener, _ := listenOn(test, agent.port)
	agent.stop = serveFakeAgent(test, agent.fake, listener)
	agent.awaitUp(test)
}

// testUpdateOffer is the hub's release in these tests.
func testUpdateOffer() *machines.UpdateOffer {
	return &machines.UpdateOffer{
		Version: testRelease, Manifest: []byte("the manifest"), ManifestSignature: []byte("the signature"),
		ReleaseFilesURL: "https://example.com/releases", AgentImageRepository: "ghcr.io/owner/elohim-agent",
		ReleaseRedirectServers: []string{"assets.example.com", "mirror.example.com:8443"},
	}
}

// requestUpdate requests an update of the machine and returns its ID.
func (hub *testHub) requestUpdate(test *testing.T, machineID string, offer *machines.UpdateOffer) string {
	test.Helper()
	if requestError := hub.registry.RequestUpdate(context.Background(), machineID, offer, testSourceIP); requestError != nil {
		test.Fatal(requestError)
	}
	requested := hub.auditRecords(test, "machine.update_requested")
	return requested[len(requested)-1].Details["updateId"].(string)
}

// awaitAnswerTaken waits until the hub has taken the agent's answer to the
// update: the next heartbeat judges the update.
func (hub *testHub) awaitAnswerTaken(test *testing.T, machineID, updateID string) {
	test.Helper()
	hub.eventually(test, "the hub took the agent's answer", func() bool {
		return hub.loggedWith(machineID, "took the agent's answer to the update", updateID)
	})
}

// requestAccepted requests an update that the agent accepts, and waits until
// the hub has taken its answer. The agent then reports the update as running.
func (agent *updatableAgent) requestAccepted(test *testing.T) (updateID string) {
	test.Helper()
	updateID = agent.hub.requestUpdate(test, agent.id, testUpdateOffer())
	agent.hub.awaitAnswerTaken(test, agent.id, updateID)
	agent.reportUpdate(agentprotocol.UpdateState_UPDATE_STATE_RUNNING, updateID, 0)
	return updateID
}

// outcomes returns the audit entries of updates' outcomes: those that
// succeeded and then those that failed.
func (hub *testHub) outcomes(test *testing.T) []audit.Record {
	test.Helper()
	return append(hub.auditRecords(test, "machine.update_succeeded"), hub.auditRecords(test, "machine.update_failed")...)
}

// wantUpdating checks that the machine lists as updating and that no outcome
// was recorded.
func (hub *testHub) wantUpdating(test *testing.T, machineID, when string) {
	test.Helper()
	if update := hub.listed(test, machineID).Update; update == nil || update.State != machines.UpdateRunning {
		test.Errorf("%s the update is %+v, want it going on", when, update)
	}
	if outcomes := hub.outcomes(test); len(outcomes) != 0 {
		test.Errorf("%s the outcomes %+v are audited, want none", when, outcomes)
	}
}

// isFailureRecorded reports whether an update's failure is audited and the
// machine lists with it. The audit entry comes first, except that an update
// lists as failed from the end of its 10 minutes.
func (hub *testHub) isFailureRecorded(test *testing.T, machineID string) bool {
	test.Helper()
	update := hub.listed(test, machineID).Update
	return len(hub.outcomes(test)) > 0 && update != nil && update.State == machines.UpdateFailed
}

// awaitFailure waits until the update's failure is recorded, and checks its
// one audit entry and what the list says.
func (hub *testHub) awaitFailure(test *testing.T, machineID, updateID string, want machines.UpdateFailure) {
	test.Helper()
	hub.eventually(test, "the update's failure is recorded", func() bool { return hub.isFailureRecorded(test, machineID) })
	outcomes := hub.outcomes(test)
	wantDetails := map[string]any{"updateId": updateID, "targetVersion": testRelease, "reason": string(want)}
	if len(outcomes) != 1 || outcomes[0].Action != "machine.update_failed" || outcomes[0].TargetID != machineID ||
		!reflect.DeepEqual(outcomes[0].Details, wantDetails) {
		test.Errorf("audited the outcomes %+v, want one failure with %v", outcomes, wantDetails)
	}
	if update := hub.listed(test, machineID).Update; update == nil || update.State != machines.UpdateFailed || update.Failure != want {
		test.Errorf("the update is %+v, want it failed with %s", update, want)
	}
}

// AC-11: how an update ends, by what the agent's report and heartbeats say
// and by the hub's clock. The rows are those of the spec's table.
func TestUpdateOutcome(test *testing.T) {
	requestedAt := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	const inTime, overdue = 10*time.Minute - time.Millisecond, 10 * time.Minute
	agentStatus := func(state agentprotocol.UpdateState, updateID string) *agentprotocol.UpdateStatus {
		return &agentprotocol.UpdateStatus{State: state, UpdateId: updateID}
	}
	const none, running, failed = agentprotocol.UpdateState_UPDATE_STATE_NONE, agentprotocol.UpdateState_UPDATE_STATE_RUNNING,
		agentprotocol.UpdateState_UPDATE_STATE_FAILED
	hashMismatch := &agentprotocol.UpdateStatus{State: failed, UpdateId: "this", Failure: agentprotocol.UpdateFailure_UPDATE_FAILURE_HASH_MISMATCH}
	unknownFailure := &agentprotocol.UpdateStatus{State: failed, UpdateId: "this", Failure: 9999}
	for name, testCase := range map[string]struct {
		agentVersion string
		agentStatus  *agentprotocol.UpdateStatus
		elapsed      time.Duration
		wantEnded    bool
		wantFailure  machines.UpdateFailure
	}{
		"on the target version":                     {"v0.3.0", nil, inTime, true, ""},
		"on the target version, whatever it says":   {"v0.3.0", hashMismatch, inTime, true, ""},
		"this update failed":                        {"v0.2.0", hashMismatch, inTime, true, "hashMismatch"},
		"this update failed, unknown code":          {"v0.2.0", unknownFailure, inTime, true, "other"},
		"this update failed without a code":         {"v0.2.0", agentStatus(failed, "this"), inTime, true, "other"},
		"this update failed, no report":             {"", hashMismatch, inTime, true, "hashMismatch"},
		"no update, another version":                {"v0.2.0", agentStatus(none, ""), inTime, true, "interrupted"},
		"no update, a version that is no release":   {"dev", agentStatus(none, ""), inTime, true, "interrupted"},
		"no update, version unknown":                {"", agentStatus(none, ""), inTime, false, ""},
		"another update failed":                     {"v0.2.0", agentStatus(failed, "other"), inTime, true, "interrupted"},
		"another update runs":                       {"v0.2.0", agentStatus(running, "other"), inTime, true, "interrupted"},
		"this update runs":                          {"v0.2.0", agentStatus(running, "this"), inTime, false, ""},
		"nothing reported":                          {"v0.2.0", nil, inTime, false, ""},
		"a status without a state":                  {"v0.2.0", agentStatus(0, "this"), inTime, false, ""},
		"a state the hub doesn't know":              {"v0.2.0", agentStatus(99, "this"), inTime, false, ""},
		"this update runs after 10 minutes":         {"v0.2.0", agentStatus(running, "this"), overdue, true, "timeout"},
		"nothing reported after 10 minutes":         {"v0.2.0", nil, overdue, true, "timeout"},
		"on the target version after 10 minutes":    {"v0.3.0", nil, overdue, true, ""},
		"the version unknown after 10 minutes":      {"", nil, overdue, true, "timeout"},
		"a text that only resembles the target one": {"0.3.0", agentStatus(running, "this"), inTime, false, ""},
	} {
		update := activeUpdate{id: "this", targetVersion: "0.3.0", requestedAt: requestedAt}
		hasEnded, failure := update.outcome(testCase.agentVersion, testCase.agentStatus, requestedAt.Add(testCase.elapsed))
		if hasEnded != testCase.wantEnded || failure != testCase.wantFailure {
			test.Errorf("%s: ended %t with %q, want %t with %q", name, hasEnded, failure, testCase.wantEnded, testCase.wantFailure)
		}
	}
}

// AC-4, AC-11, AC-13: the agent is told once, at once, with the manifest and
// its signature byte for byte, both addresses, the redirect servers and the
// update's ID. The update goes
// on while its heartbeats say so, and fails with the code they then give.
func TestTheAgentIsToldToUpdate(test *testing.T) {
	hub := startTestHub(test)
	agent := hub.serveUpdatable(test, acceptUpdate)
	offer := testUpdateOffer()
	updateID := agent.requestAccepted(test)
	request := <-agent.requests
	if request.GetUpdateId() != updateID || !bytes.Equal(request.GetManifest(), offer.Manifest) ||
		!bytes.Equal(request.GetManifestSignature(), offer.ManifestSignature) || request.GetReleaseFilesUrl() != offer.ReleaseFilesURL ||
		request.GetAgentImageRepository() != offer.AgentImageRepository ||
		!slices.Equal(request.GetReleaseRedirectServers(), offer.ReleaseRedirectServers) {
		test.Errorf("the agent was sent %v, want update %s with %+v", request, updateID, offer)
	}
	for range 2 {
		hub.heartbeats.tick(test)
	}
	// The second tick was taken after the first one's heartbeat was judged.
	hub.wantUpdating(test, agent.id, "while the agent says it runs")

	agent.reportUpdate(agentprotocol.UpdateState_UPDATE_STATE_FAILED, updateID, agentprotocol.UpdateFailure_UPDATE_FAILURE_HASH_MISMATCH)
	hub.heartbeats.tick(test)
	hub.awaitFailure(test, agent.id, updateID, "hashMismatch")
	hub.heartbeats.tick(test)
	hub.heartbeats.tick(test)
	if outcomes := hub.outcomes(test); len(outcomes) != 1 {
		test.Errorf("%d outcomes are audited after the agent repeated its failure, want one", len(outcomes))
	}
	if calls := agent.fake.callCount(startUpdateMethod); calls != 1 {
		test.Errorf("the agent was told %d times, want once", calls)
	}
	if state := hub.state(test, agent.id); state != machines.StateUp {
		test.Errorf("the machine is %s, want it still up", state)
	}
}

// AC-4, AC-11: an agent that refuses, can't be updated or fails the call fails
// the update at once, with the agent's code or one of the hub's. It's told
// once, and none of its text reaches the log or the audit log.
func TestAnUpdateThatDoesNotStart(test *testing.T) {
	refuseWith := func(refusal agentprotocol.UpdateFailure) startUpdateAnswer {
		return func(context.Context) (*agentprotocol.StartUpdateResponse, error) {
			return &agentprotocol.StartUpdateResponse{Refusal: refusal}, nil
		}
	}
	failWith := func(code codes.Code) startUpdateAnswer {
		return func(context.Context) (*agentprotocol.StartUpdateResponse, error) {
			return nil, status.Error(code, reportSecret)
		}
	}
	for name, testCase := range map[string]struct {
		answer startUpdateAnswer
		want   machines.UpdateFailure
	}{
		"refused":                      {refuseWith(agentprotocol.UpdateFailure_UPDATE_FAILURE_SIGNATURE_INVALID), "signatureInvalid"},
		"refused with an unknown code": {refuseWith(9999), machines.UpdateFailureOther},
		"not served":                   {failWith(codes.Unimplemented), machines.UpdateUnsupported},
		"not allowed":                  {failWith(codes.PermissionDenied), machines.UpdateUnsupported},
		"the call fails":               {failWith(codes.Internal), machines.UpdateNotDelivered},
	} {
		test.Run(name, func(test *testing.T) {
			hub := startTestHub(test)
			agent := hub.serveUpdatable(test, testCase.answer)
			updateID := hub.requestUpdate(test, agent.id, testUpdateOffer())
			// No heartbeat is needed for it.
			hub.awaitFailure(test, agent.id, updateID, testCase.want)
			hub.heartbeats.tick(test)
			hub.heartbeats.tick(test)
			if calls := agent.fake.callCount(startUpdateMethod); calls != 1 {
				test.Errorf("the agent was told %d times, want once", calls)
			}
			if strings.Contains(hub.logs.String(), reportSecret) || strings.Contains(hub.wholeAuditLog(test), reportSecret) {
				test.Error("text of the agent's is in the log or the audit log")
			}
		})
	}
}

// AC-4 (settled: size): a manifest that doesn't fit into a message fails the
// update before anything is sent.
func TestAManifestThatDoesNotFitIsNotSent(test *testing.T) {
	hub := startTestHub(test)
	agent := hub.serveUpdatable(test, acceptUpdate)
	offer := testUpdateOffer()
	offer.Manifest = make([]byte, agentprotocol.MaximumMessageBytes)
	updateID := hub.requestUpdate(test, agent.id, offer)
	hub.awaitFailure(test, agent.id, updateID, machines.UpdateManifestTooLarge)
	if calls := agent.fake.callCount(startUpdateMethod); calls != 0 {
		test.Errorf("the agent was told %d times, want nothing sent", calls)
	}
}

// AC-11 (settled: not judged while StartUpdate is in flight): an agent that
// hasn't answered yet says it has no update, which isn't the update's end. An
// agent that says so after it accepted has lost it.
func TestAnUpdateIsNotJudgedBeforeTheAgentAnswered(test *testing.T) {
	hub := startTestHub(test)
	releaseAnswer := make(chan struct{})
	agent := hub.serveUpdatable(test, func(ctx context.Context) (*agentprotocol.StartUpdateResponse, error) {
		select {
		case <-releaseAnswer:
		case <-ctx.Done():
		}
		return &agentprotocol.StartUpdateResponse{}, nil
	})
	updateID := hub.requestUpdate(test, agent.id, testUpdateOffer())
	<-agent.requests
	for range 3 {
		hub.heartbeats.tick(test)
	}
	hub.wantUpdating(test, agent.id, "while the request is in flight")

	close(releaseAnswer)
	hub.awaitAnswerTaken(test, agent.id, updateID)
	hub.heartbeats.tick(test)
	hub.awaitFailure(test, agent.id, updateID, machines.UpdateInterrupted)
}

// AC-11: the update succeeded once the agent has reconnected and reports the
// target version. The machine then has nothing to update.
func TestTheUpdateSucceedsWhenTheAgentReportsTheTargetVersion(test *testing.T) {
	hub := startTestHub(test)
	agent := hub.serveUpdatable(test, acceptUpdate)
	updateID := agent.requestAccepted(test)
	agent.reportUpdate(agentprotocol.UpdateState_UPDATE_STATE_NONE, "", 0)
	agent.setVersion("v0.3.0")
	agent.serveAgain(test)
	// The audit entry alone comes before the list shows it.
	hub.eventually(test, "the update's outcome is recorded and the machine has nothing to update", func() bool {
		return len(hub.outcomes(test)) > 0 && hub.listed(test, agent.id).Update == nil
	})
	outcomes := hub.outcomes(test)
	wantDetails := map[string]any{"updateId": updateID, "targetVersion": testRelease}
	if len(outcomes) != 1 || outcomes[0].Action != "machine.update_succeeded" || outcomes[0].Result != audit.ResultSuccess ||
		!reflect.DeepEqual(outcomes[0].Details, wantDetails) {
		test.Errorf("audited the outcomes %+v, want one success with %v", outcomes, wantDetails)
	}
}

// AC-11: an agent that comes back on its old version without the update was
// restarted or replaced; one that comes back with the update's failure, as
// after a container's update that was undone, says why it failed.
func TestTheAgentComesBackOnItsOldVersion(test *testing.T) {
	for name, testCase := range map[string]struct {
		state   agentprotocol.UpdateState
		failure agentprotocol.UpdateFailure
		want    machines.UpdateFailure
	}{
		"without the update": {agentprotocol.UpdateState_UPDATE_STATE_NONE, 0, machines.UpdateInterrupted},
		"with its failure": {
			agentprotocol.UpdateState_UPDATE_STATE_FAILED, agentprotocol.UpdateFailure_UPDATE_FAILURE_CONTAINER_START_FAILED, "containerStartFailed",
		},
	} {
		test.Run(name, func(test *testing.T) {
			hub := startTestHub(test)
			agent := hub.serveUpdatable(test, acceptUpdate)
			updateID := agent.requestAccepted(test)
			agent.reportUpdate(testCase.state, updateID, testCase.failure)
			agent.serveAgain(test)
			hub.awaitFailure(test, agent.id, updateID, testCase.want)
		})
	}
}

// AC-11: an update has failed 10 minutes after its request, by the hub's
// clock, whether its agent still works on it or is gone.
func TestAnUpdateTimesOut(test *testing.T) {
	for name, isGone := range map[string]bool{"still running": false, "agent gone": true} {
		test.Run(name, func(test *testing.T) {
			hub := startTestHub(test)
			agent := hub.serveUpdatable(test, acceptUpdate)
			updateID := agent.requestAccepted(test)
			if isGone {
				agent.stop()
				hub.eventually(test, "the machine is down", func() bool { return hub.state(test, agent.id) == machines.StateDown })
			}
			hub.clock.advance(10*time.Minute - time.Second)
			if isGone {
				redialsBefore := len(hub.waits.all())
				hub.eventually(test, "the hub redialed", func() bool { return len(hub.waits.all()) > redialsBefore+1 })
			} else {
				hub.heartbeats.tick(test)
				hub.heartbeats.tick(test)
			}
			hub.wantUpdating(test, agent.id, "a second before 10 minutes")

			hub.clock.advance(time.Second)
			if !isGone {
				hub.heartbeats.tick(test)
			}
			hub.awaitFailure(test, agent.id, updateID, machines.UpdateTimedOut)
		})
	}
}

// AC-11: a failed update is over once the agent runs its target version after
// all: the machine doesn't list as failed any more, not even when the agent is
// put back on the old version. Its outcome stays as it was audited.
func TestAFailedUpdateIsForgottenWhenTheAgentGetsThere(test *testing.T) {
	hub := startTestHub(test)
	agent := hub.serveUpdatable(test, acceptUpdate)
	updateID := agent.requestAccepted(test)
	agent.reportUpdate(agentprotocol.UpdateState_UPDATE_STATE_NONE, "", 0)
	hub.heartbeats.tick(test)
	hub.awaitFailure(test, agent.id, updateID, machines.UpdateInterrupted)

	agent.setVersion("v0.3.0")
	agent.serveAgain(test)
	if update := hub.listed(test, agent.id).Update; update != nil {
		test.Errorf("on the target version the update is %+v, want none", update)
	}
	agent.setVersion("v0.2.0")
	agent.serveAgain(test)
	if update := hub.listed(test, agent.id).Update; update == nil || update.State != machines.UpdateAvailable {
		test.Errorf("back on the old version the update is %+v, want it available", update)
	}
	if outcomes := hub.outcomes(test); len(outcomes) != 1 {
		test.Errorf("%d outcomes are audited, want the one failure", len(outcomes))
	}
}

// AC-11 (settled: stored, not in memory): a restarted hub knows the update it
// was waiting for. It doesn't tell the agent again, and records the outcome.
func TestARestartedHubKnowsTheUpdate(test *testing.T) {
	for name, testCase := range map[string]struct {
		downFor time.Duration
		want    machines.UpdateFailure
	}{
		"in time":          {time.Minute, "downloadFailed"},
		"after 10 minutes": {10 * time.Minute, machines.UpdateTimedOut},
	} {
		test.Run(name, func(test *testing.T) {
			hub := startTestHub(test)
			agent := hub.serveUpdatable(test, acceptUpdate)
			updateID := agent.requestAccepted(test)
			hub.stopDialer()
			hub.wantUpdating(test, agent.id, "with the hub's dialer stopped")
			hub.clock.advance(testCase.downFor)
			agent.reportUpdate(agentprotocol.UpdateState_UPDATE_STATE_FAILED, updateID, agentprotocol.UpdateFailure_UPDATE_FAILURE_DOWNLOAD_FAILED)
			hub.restart(test)
			hub.awaitFailure(test, agent.id, updateID, testCase.want)
			if calls := agent.fake.callCount(startUpdateMethod); calls != 1 {
				test.Errorf("the agent was told %d times, want once", calls)
			}
		})
	}
}

// AC-4, AC-11 (settled: a connection that went away): an agent that drops
// before it answered wasn't told, as far as the hub knows.
func TestAConnectionThatDropsDuringTheRequest(test *testing.T) {
	hub := startTestHub(test)
	agent := hub.serveUpdatable(test, func(ctx context.Context) (*agentprotocol.StartUpdateResponse, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	updateID := hub.requestUpdate(test, agent.id, testUpdateOffer())
	<-agent.requests
	agent.stop()
	hub.awaitFailure(test, agent.id, updateID, machines.UpdateNotDelivered)
}

// AC-4, AC-11: an update whose machine goes down just as it is requested
// isn't kept for later.
func TestAnOrderWithoutAConnectionIsNotDelivered(test *testing.T) {
	hub := startTestHub(test)
	agent := hub.serveUpdatable(test, acceptUpdate)
	agent.stop()
	hub.eventually(test, "the machine is down", func() bool { return hub.state(test, agent.id) == machines.StateDown })
	// As the registry does when the machine was up a moment ago.
	requestedAt := hub.clock.now()
	hub.execute(test, "UPDATE machines SET update_id = 'update1', update_target_version = ?, update_requested_at = ? WHERE id = ?",
		testRelease, requestedAt.UnixMilli(), agent.id)
	hub.dialer.SendUpdate(agent.id, machines.UpdateOrder{ID: "update1", RequestedAt: requestedAt, Offer: *testUpdateOffer()})
	hub.awaitFailure(test, agent.id, "update1", machines.UpdateNotDelivered)
	if calls := agent.fake.callCount(startUpdateMethod); calls != 0 {
		test.Errorf("the agent was told %d times, want never", calls)
	}
}

// AC-4, AC-11: an order replaces one that nobody took, so an update that has
// ended since isn't started. Each order is taken once, and the signal left
// over from a replaced one brings none.
func TestTheNewestOrderReplacesOneNobodyTook(test *testing.T) {
	dialer := newBubbleDialer(&fakeMetricsStore{}, &lockedBuffer{})
	dialer.SendUpdate("machine1", machines.UpdateOrder{ID: "old"})
	dialer.SendUpdate("machine1", machines.UpdateOrder{ID: "new"})
	dialer.SendUpdate("machine2", machines.UpdateOrder{ID: "another machine's"})
	mailbox := dialer.updateMailboxOf("machine1")
	<-mailbox.orderSignal
	if order, found := mailbox.take(); !found || order.ID != "new" {
		test.Errorf("took the order %+v (found: %t), want the new one", order, found)
	}
	if order, found := mailbox.take(); found {
		test.Errorf("took the order %+v again, want none", order)
	}
	if len(mailbox.orderSignal) != 0 {
		test.Error("a signal is left after the one order was taken")
	}

	// An order put between a signal and its take leaves a signal without one.
	dialer.SendUpdate("machine1", machines.UpdateOrder{ID: "old"})
	<-mailbox.orderSignal
	dialer.SendUpdate("machine1", machines.UpdateOrder{ID: "new"})
	if order, found := mailbox.take(); !found || order.ID != "new" {
		test.Errorf("after a signal for the old one, took the order %+v (found: %t), want the new one", order, found)
	}
	<-mailbox.orderSignal
	if order, found := mailbox.take(); found {
		test.Errorf("the signal left over brought the order %+v, want none", order)
	}
}

// AC-4: orders from several callers at once never block, with nobody taking
// them, and no signal is lost: whoever waits gets the last order.
func TestOrdersFromManyCallersAtOnce(test *testing.T) {
	const callers = 20
	dialer := newBubbleDialer(&fakeMetricsStore{}, &lockedBuffer{})
	mailbox := dialer.updateMailboxOf("machine1")
	lastTaken := make(chan struct{})
	go func() {
		defer close(lastTaken)
		for range mailbox.orderSignal {
			if order, found := mailbox.take(); found && order.ID == "last" {
				return
			}
		}
	}()
	var senders sync.WaitGroup
	for number := range callers {
		senders.Go(func() { dialer.SendUpdate("machine1", machines.UpdateOrder{ID: fmt.Sprintf("order%d", number)}) })
	}
	senders.Wait()
	dialer.SendUpdate("machine1", machines.UpdateOrder{ID: "last"})
	select {
	case <-lastTaken:
	case <-time.After(testTimeout):
		close(mailbox.orderSignal)
		<-lastTaken
		test.Fatal("the last order wasn't taken")
	}
}

// AC-4 (settled: StartUpdate beside the heartbeats): the agent is told while a
// renewal of its certificate is under way. The hub then closes the connection
// for the renewed certificate, which costs the update nothing, not even when
// the agent hasn't answered yet.
func TestARenewalDoesNotHoldUpAnUpdate(test *testing.T) {
	hub := startPatientTestHub(test)
	enrolled, renewer := hub.enrollRenewingAgent(test)
	// The agent reports its version from its next connection on.
	var agentVersion atomic.Pointer[string]
	oldVersion := "v0.2.0"
	agentVersion.Store(&oldVersion)
	renewer.stop()
	reportVersionOn(renewer.fake, &agentVersion)
	toldSignal, releaseAnswer := make(chan struct{}), make(chan struct{})
	renewer.fake.startUpdate = func(_ context.Context, request *agentprotocol.StartUpdateRequest) (*agentprotocol.StartUpdateResponse, error) {
		close(toldSignal)
		<-releaseAnswer
		renewer.fake.updateStatus.Store(&agentprotocol.UpdateStatus{
			State: agentprotocol.UpdateState_UPDATE_STATE_RUNNING, UpdateId: request.GetUpdateId(),
		})
		return &agentprotocol.StartUpdateResponse{}, nil
	}
	renewalBegan, releaseRenewal := make(chan struct{}), make(chan struct{})
	renewer.mutex.Lock()
	renewer.beforeBegin = func() {
		close(renewalBegan)
		<-releaseRenewal
	}
	renewer.mutex.Unlock()
	waitsBefore := hub.certificateWaits.startedCount()
	renewer.serve(test, enrolled.port)
	hub.awaitHeldConnection(test, enrolled.machineID, waitsBefore)

	hub.makeRenewalDue(test, enrolled.machineID)
	<-renewalBegan
	updateID := hub.requestUpdate(test, enrolled.machineID, testUpdateOffer())
	select {
	case <-toldSignal:
	case <-time.After(testTimeout):
		test.Fatal("the agent wasn't told to update during the renewal")
	}
	waitsBefore = hub.certificateWaits.startedCount()
	close(releaseRenewal)
	hub.eventually(test, "the hub is done with the connection because of the renewal", func() bool {
		return hub.loggedWith(enrolled.machineID, "the machine is down", `"cause":"renewed"`)
	})
	close(releaseAnswer)
	hub.awaitHeldConnection(test, enrolled.machineID, waitsBefore)
	if !hub.loggedWith(enrolled.machineID, "the agent accepted the update", updateID) {
		test.Error("the agent's answer was lost")
	}
	hub.heartbeats.tick(test)
	hub.heartbeats.tick(test)
	hub.wantUpdating(test, enrolled.machineID, "on the connection after the renewal")
}

// AC-4 (settled: answers within 10 s): an agent that doesn't answer in 10
// seconds wasn't told, as far as the hub knows.
func TestStartUpdateHasTenSeconds(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		logs := &lockedBuffer{}
		dialer := newBubbleDialer(&fakeMetricsStore{}, logs)
		client := agentprotocol.NewAgentClient(connectInBubble(test, &fakeAgent{
			startUpdate: func(ctx context.Context, _ *agentprotocol.StartUpdateRequest) (*agentprotocol.StartUpdateResponse, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			},
		}))
		startedAt := time.Now()
		failure := dialer.startUpdate(context.Background(), client, machines.UpdateOrder{ID: "update1", Offer: *testUpdateOffer()}, dialer.logger)
		if elapsed := time.Since(startedAt); failure != machines.UpdateNotDelivered || elapsed != 10*time.Second {
			test.Errorf("the request ended with %q after %v, want %q after 10 s", failure, elapsed, machines.UpdateNotDelivered)
		}
	})
}

// AC-11: the list has the protocol major of the version handshake's last
// answer, also that of an incompatible agent. An agent without the handshake
// has none.
func TestTheProtocolMajorIsStoredAtTheHandshake(test *testing.T) {
	hub := startTestHub(test)
	machine := hub.leaveEnrolled(test)
	if major := hub.listed(test, machine.id).AgentProtocolMajor; major == nil || *major != 1 {
		test.Errorf("after the real agent's connection the protocol major is %v, want 1", major)
	}
	var answer versionAnswer
	answer.setVersion(4294967295, "v9.0.0")
	answer.answerOn(machine.fake)
	serveFakeAgent(test, machine.fake, machine.listener)
	for name, testCase := range map[string]struct {
		major uint32
		want  string
	}{"the largest": {4294967295, "4294967295"}, "0": {0, "0"}, "7": {7, "7"}} {
		answer.setVersion(testCase.major, "v9.0.0")
		hub.eventually(test, fmt.Sprintf("the protocol major %s is stored", name), func() bool {
			major := hub.listed(test, machine.id).AgentProtocolMajor
			return major != nil && fmt.Sprint(*major) == testCase.want
		})
	}
	answer.set(func(context.Context) (*agenthandshake.GetProtocolVersionResponse, error) {
		return nil, status.Error(codes.Unimplemented, reportSecret)
	})
	hub.eventually(test, "the protocol major is gone", func() bool { return hub.listed(test, machine.id).AgentProtocolMajor == nil })
}
