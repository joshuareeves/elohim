package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"testing"
	"time"

	"elohim/internal/agent"
	"elohim/internal/hub/restore"
	"elohim/internal/shared/loopbacktest"
)

// Tests for spec m2/backup, AC 14: what the hub says after a restore, with real agents. AC numbers refer to
// it.

// restoredHost is a host whose agent the test can stop and install again.
type restoredHost struct {
	machineID string
	port      int
	// stateDirectory is the agent's, once it's installed.
	stateDirectory string
	// stopAgent is nil while no agent was started.
	stopAgent func()
}

// addHost registers a host in the running hub.
func addHost(test *testing.T, hub runningHub) (*restoredHost, enrollmentCredentials) {
	test.Helper()
	_, portText, splitError := net.SplitHostPort(loopbacktest.ReserveAddress(test, "127.0.0.1"))
	port, parseError := strconv.Atoi(portText)
	if splitError != nil || parseError != nil {
		test.Fatal(splitError, parseError)
	}
	credentials := registerMachine(test, hub.address, port)
	return &restoredHost{machineID: credentials.MachineID, port: port}, credentials
}

// install runs the enroll command on the host, starts the agent in the place of the one before, and waits
// until the host is up.
func (host *restoredHost) install(test *testing.T, hub runningHub, credentials enrollmentCredentials) {
	test.Helper()
	if host.stopAgent != nil {
		host.stopAgent()
	}
	host.stateDirectory = enrollAgent(test, credentials)
	host.startAgent(test)
	waitUntilEnrolled(test, host.stateDirectory, hub.logs)
	host.waitUntil(test, hub, machineAnswer{State: "up"})
}

// startAgent starts the agent that is installed on the host.
func (host *restoredHost) startAgent(test *testing.T) {
	test.Helper()
	listener, listenError := (&net.ListenConfig{}).Listen(context.Background(), "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(host.port)))
	if listenError != nil {
		test.Fatal(listenError)
	}
	quietLogger := slog.New(slog.DiscardHandler)
	host.stopAgent = serveAgent(test, listener, host.stateDirectory, agent.NewMetricBuffer(time.Now, quietLogger),
		agent.NewUpdater(agent.PackagingNative, nil, nil, quietLogger), newModuleHost(test, nil))
}

// issueToken gives the host a new token.
func (host *restoredHost) issueToken(test *testing.T, hub runningHub) enrollmentCredentials {
	test.Helper()
	return requestCredentials(test, fmt.Sprintf("https://%s/api/v1/machines/%s/token", hub.address, host.machineID), `{"platform": "docker"}`, http.StatusOK)
}

// machineAnswer is what the notice needs of a machine in the API's answer.
type machineAnswer struct {
	State                 string
	IsAwaitedSinceRestore bool
	HealthCause           struct{ Code string }
}

// waitUntil waits until the hub answers this about the host. Without a cause in want, any will do.
func (host *restoredHost) waitUntil(test *testing.T, hub runningHub, want machineAnswer) {
	test.Helper()
	var answer machineAnswer
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		_, body := get(test, fmt.Sprintf("https://%s/api/v1/machines/%s", hub.address, host.machineID))
		answer = machineAnswer{}
		if decodeError := json.Unmarshal([]byte(body), &answer); decodeError != nil {
			test.Fatal(decodeError)
		}
		if want.HealthCause.Code == "" {
			answer.HealthCause.Code = ""
		}
		if answer == want {
			return
		}
	}
	test.Fatalf("the host is %+v, want %+v; hub logs:\n%s", answer, want, hub.logs.String())
}

// because returns want with the cause of the host's health.
func because(code string, want machineAnswer) machineAnswer {
	want.HealthCause.Code = code
	return want
}

// noticeAnswer is the API's answer about the notice.
type noticeAnswer struct {
	Current *struct {
		ID       string
		Restored struct {
			DataFrom       time.Time
			IsReplacedData bool
		}
	}
}

func readNotice(test *testing.T, hub runningHub) noticeAnswer {
	test.Helper()
	var answer noticeAnswer
	status, body := get(test, fmt.Sprintf("https://%s/api/v1/restore-notice", hub.address))
	if decodeError := json.Unmarshal([]byte(body), &answer); status != http.StatusOK || decodeError != nil {
		test.Fatalf("the notice is %d %s (%v)", status, body, decodeError)
	}
	return answer
}

// dismissNotice dismisses the notice about the restore with this ID.
func dismissNotice(test *testing.T, hub runningHub, restoreID string) {
	test.Helper()
	request, requestError := http.NewRequestWithContext(context.Background(), http.MethodDelete,
		fmt.Sprintf("https://%s/api/v1/restore-notice/%s", hub.address, restoreID), http.NoBody)
	if requestError != nil {
		test.Fatal(requestError)
	}
	setSession(request)
	if status, _, body := sendRequest(test, request); status != http.StatusNoContent {
		test.Fatalf("dismissing the notice answers %d %s", status, body)
	}
}

// AC-14: the whole way of a restore. An agent that got its certificate after the backup is refused, and the
// host says why, also once the notice is dismissed. A host that was waiting for its agent then needs a new
// token too, after each restore. One that is down is awaited until it answers. With a new token and its
// command a host is up, and is in no part of the notice any more. Dismissing the notice ends it until the
// next restore, also of the replaced data, whose time is that of the restore before. After that one, the
// certificate from in between is the one that is refused.
func TestTheHubAfterRestoresWithRealAgents(test *testing.T) {
	config := backupConfig(test)
	hub := startHubWithConfig(test, config)
	stopHub := func() {
		test.Helper()
		if stopError := hub.stop(); stopError != nil {
			test.Fatal(stopError)
		}
	}
	if notice := readNotice(test, hub); notice.Current != nil {
		test.Errorf("without a restore the notice is %+v", notice.Current)
	}
	reinstalled, credentials := addHost(test, hub)
	reinstalled.install(test, hub, credentials)
	kept, credentials := addHost(test, hub)
	kept.install(test, hub, credentials)
	waiting, _ := addHost(test, hub)
	unattended, _ := addHost(test, hub)
	stopHub()
	backedUp := backUp(test, config)

	hub = startHubWithConfig(test, config)
	reinstalled.install(test, hub, reinstalled.issueToken(test, hub))
	added, _ := addHost(test, hub)
	stopHub()
	kept.stopAgent()
	restoredAfter := time.Now()
	backedUp.restoreInto(test, config, restore.Order{})

	hub = startHubWithConfig(test, config)
	first := readNotice(test, hub).Current
	if first == nil || first.Restored.IsReplacedData || first.Restored.DataFrom.UnixMilli() != backedUp.backup.Manifest.CreatedAt.UnixMilli() {
		test.Fatalf("the notice is %+v, want one with the time of the backup, %v", first, backedUp.backup.Manifest.CreatedAt)
	}
	refusedSinceRestore := because("certificateNewerThanRestore", machineAnswer{State: "certificateRejected", IsAwaitedSinceRestore: true})
	withoutUsableToken := because("tokenExpired", machineAnswer{State: "tokenExpired", IsAwaitedSinceRestore: true})
	// With this the notice doesn't name a host that never had an agent.
	waitingWithNewToken := because("waitingForAgent", machineAnswer{State: "awaitingEnrollment", IsAwaitedSinceRestore: true})
	reinstalled.waitUntil(test, hub, refusedSinceRestore)
	kept.waitUntil(test, hub, because("down", machineAnswer{State: "down", IsAwaitedSinceRestore: true}))
	waiting.waitUntil(test, hub, withoutUsableToken)
	if status, body := get(test, fmt.Sprintf("https://%s/api/v1/machines/%s", hub.address, added.machineID)); status != http.StatusNotFound {
		test.Errorf("the host that was added after the backup is %d %s, want none", status, body)
	}

	unattended.waitUntil(test, hub, withoutUsableToken)
	unattended.issueToken(test, hub)
	unattended.waitUntil(test, hub, waitingWithNewToken)

	reinstalled.install(test, hub, reinstalled.issueToken(test, hub))
	waiting.install(test, hub, waiting.issueToken(test, hub))
	kept.startAgent(test)
	kept.waitUntil(test, hub, machineAnswer{State: "up"})

	dismissNotice(test, hub, first.ID)
	if notice := readNotice(test, hub); notice.Current != nil {
		test.Errorf("after the dismissal the notice is %+v", notice.Current)
	}
	stopHub()
	swapError := swapIn(test, config, restore.Order{}, func(data *restore.HubData) (*restore.Source, error) {
		return data.ReplacedSource(context.Background(), openKey(test, config.MasterKeyFile))
	})
	if swapError != nil {
		test.Fatal(swapError)
	}

	hub = startHubWithConfig(test, config)
	second := readNotice(test, hub).Current
	if second == nil || !second.Restored.IsReplacedData || second.Restored.DataFrom.Before(restoredAfter.Truncate(time.Second)) || second.ID == first.ID {
		test.Fatalf("the notice is %+v, want another one than %+v, with the time of that restore", second, first)
	}
	reinstalled.waitUntil(test, hub, refusedSinceRestore)
	kept.waitUntil(test, hub, machineAnswer{State: "up"})
	waiting.waitUntil(test, hub, withoutUsableToken)
	// The hub asks at its address again, and finds the agent that it has forgotten.
	waiting.issueToken(test, hub)
	waiting.waitUntil(test, hub, refusedSinceRestore)
	unattended.waitUntil(test, hub, withoutUsableToken)
	unattended.issueToken(test, hub)
	unattended.waitUntil(test, hub, waitingWithNewToken)
	dismissNotice(test, hub, second.ID)
	stopHub()

	// Without the notice, the refused host still says why, also to a hub that has to find it out again.
	hub = startHubWithConfig(test, config)
	if notice := readNotice(test, hub); notice.Current != nil {
		test.Errorf("after a restart the dismissed notice is %+v", notice.Current)
	}
	reinstalled.waitUntil(test, hub, refusedSinceRestore)
	stopHub()

	// The restored database says that its notice was dismissed: this is a new one all the same.
	backUp(test, config).restoreInto(test, config, restore.Order{})
	hub = startHubWithConfig(test, config)
	if third := readNotice(test, hub).Current; third == nil || third.ID == second.ID {
		test.Errorf("after a restore of a backup with a dismissed notice, the notice is %+v, want another one than %+v", third, second)
	}
	// It ended the token that the host got since the restore before.
	unattended.waitUntil(test, hub, withoutUsableToken)
	stopHub()
}
