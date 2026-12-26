package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"elohim/internal/shared/agentprotocol"
	"elohim/internal/shared/release"
	"elohim/internal/shared/release/releasetest"
)

// Tests for spec m1/agent-update; AC numbers refer to it.

const testReleaseFilesURL = "https://releases.example.com/elohim"
const testAgentImageRepository = "registry.example.com:5000/elohim-agent"

// idleUpdater returns an updater for tests that start no update: it refuses
// every one.
func idleUpdater() *Updater {
	return NewUpdater(PackagingNative, nil, nil, discardLogger())
}

// updateSource makes the requests of a hub whose releases are signed by a
// key of the test.
type updateSource struct {
	signer releasetest.Signer
}

// request returns the request for update updateID to the release
// releaseVersion, with both addresses.
func (source updateSource) request(test *testing.T, updateID, releaseVersion string) *agentprotocol.StartUpdateRequest {
	test.Helper()
	manifest := releasetest.Manifest(test, releaseVersion)
	return &agentprotocol.StartUpdateRequest{
		UpdateId: updateID, Manifest: manifest, ManifestSignature: source.signer.Sign(manifest),
		ReleaseFilesUrl: testReleaseFilesURL, AgentImageRepository: testAgentImageRepository,
	}
}

// newUpdater returns an updater for linux/arm64 that trusts the source, and
// its log.
func (source updateSource) newUpdater(test *testing.T, packaging Packaging, install InstallUpdate) (*Updater, *synchronizedBuffer) {
	test.Helper()
	logOutput := &synchronizedBuffer{}
	updater := NewUpdater(packaging, []release.TrustedKey{source.signer.TrustedKey(test)}, install, slog.New(slog.NewJSONHandler(logOutput, nil)))
	updater.operatingSystem, updater.architecture = "linux", "arm64"
	return updater, logOutput
}

// newUpdateServer returns an enrolled agent's server with updater.
func newUpdateServer(test *testing.T, hub testHub, updater *Updater) *Server {
	test.Helper()
	server, serverError := NewServer(enrolledState(test, hub.pin), test.TempDir(), testMachineDetails(), neverLimited(),
		NewMetricBuffer(time.Now, discardLogger()), updater, noModules(test), func() {}, time.Now, updater.logger)
	if serverError != nil {
		test.Fatal(serverError)
	}
	return server
}

// startUpdateCall calls StartUpdate and returns the refusal.
func startUpdateCall(test *testing.T, client agentprotocol.AgentClient, request *agentprotocol.StartUpdateRequest) agentprotocol.UpdateFailure {
	test.Helper()
	timeoutContext, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	response, callError := client.StartUpdate(timeoutContext, request)
	if callError != nil {
		test.Fatal(callError)
	}
	return response.GetRefusal()
}

// reportedStatus returns the update status in a heartbeat's answer.
func reportedStatus(test *testing.T, client agentprotocol.AgentClient) *agentprotocol.UpdateStatus {
	test.Helper()
	timeoutContext, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	response, callError := client.Heartbeat(timeoutContext, &agentprotocol.HeartbeatRequest{})
	if callError != nil {
		test.Fatal(callError)
	}
	return response.GetUpdateStatus()
}

func noUpdate() *agentprotocol.UpdateStatus {
	return &agentprotocol.UpdateStatus{State: agentprotocol.UpdateState_UPDATE_STATE_NONE}
}

func runningUpdate(updateID string) *agentprotocol.UpdateStatus {
	return &agentprotocol.UpdateStatus{State: agentprotocol.UpdateState_UPDATE_STATE_RUNNING, UpdateId: updateID}
}

func failedUpdate(updateID string, failure agentprotocol.UpdateFailure) *agentprotocol.UpdateStatus {
	return &agentprotocol.UpdateStatus{State: agentprotocol.UpdateState_UPDATE_STATE_FAILED, UpdateId: updateID, Failure: failure}
}

// AC-4: the agent takes a release signed by a trusted key, whatever its
// version, and picks the artifact for its packaging, operating system and
// architecture. The installer gets that with the two addresses in their
// stored form. Until it ends, the heartbeats say that the update runs.
func TestStartUpdateInstallsTheArtifactOfTheAgent(test *testing.T) {
	source := updateSource{signer: releasetest.NewSigner(test)}
	hub := newTestHub(test)
	program := release.Artifact{
		Component: release.ComponentAgent, Kind: release.KindBinary, OS: "linux", Architecture: "arm64",
		FileName: "elohim-agent-linux-arm64", SHA256: strings.Repeat("b", 64), AgentProtocolMajor: 1,
	}
	image := release.Artifact{
		Component: release.ComponentAgent, Kind: release.KindImage, Digest: fmt.Sprintf("sha256:%s", strings.Repeat("d", 64)), AgentProtocolMajor: 1,
	}
	for name, testCase := range map[string]struct {
		packaging      Packaging
		releaseVersion string
		artifact       release.Artifact
	}{
		"native, the oldest release":  {PackagingNative, "0.0.1", program},
		"container, a future release": {PackagingContainer, "99.0.0-rc.1", image},
	} {
		test.Run(name, func(test *testing.T) {
			installed := make(chan Update, 1)
			updater, _ := source.newUpdater(test, testCase.packaging, func(ctx context.Context, update Update) error {
				installed <- update
				<-ctx.Done()
				return ctx.Err()
			})
			running := serveUntilTestEnds(test, newUpdateServer(test, hub, updater))
			client := dialAgent(test, running.address, hubTLSConfig(test, hub.presented(), nil))
			if got := reportedStatus(test, client); !proto.Equal(got, noUpdate()) {
				test.Errorf("before any update the agent reports %v, want none", got)
			}

			request := source.request(test, "update1", testCase.releaseVersion)
			request.ReleaseFilesUrl = fmt.Sprintf("%s/", testReleaseFilesURL)
			// As they are: an entry that isn't a server matches nothing later.
			request.ReleaseRedirectServers = []string{"assets.example.com", "not a server"}
			if refusal := startUpdateCall(test, client, request); refusal != agentprotocol.UpdateFailure_UPDATE_FAILURE_UNSPECIFIED {
				test.Fatalf("the update was refused: %v", refusal)
			}
			want := Update{
				ID: "update1", Version: testCase.releaseVersion, Artifact: testCase.artifact,
				ReleaseFilesURL: testReleaseFilesURL, AgentImageRepository: testAgentImageRepository,
				ReleaseRedirectServers: request.ReleaseRedirectServers,
			}
			if got := <-installed; !reflect.DeepEqual(got, want) {
				test.Errorf("the installer got %+v, want %+v", got, want)
			}
			if got := reportedStatus(test, client); !proto.Equal(got, runningUpdate("update1")) {
				test.Errorf("during the update the agent reports %v, want it running", got)
			}
		})
	}
}

// AC-4: whatever is wrong with the request, or with the agent for it, is
// refused at once with a code of its own. Nothing is installed, the reported
// state stays as it was, and the log says what was wrong.
func TestStartUpdateRefusals(test *testing.T) {
	source := updateSource{signer: releasetest.NewSigner(test)}
	otherSource := updateSource{signer: releasetest.NewSigner(test)}
	unsignedManifest := []byte(`{"formatVersion": 1}`)
	for name, testCase := range map[string]struct {
		packaging Packaging
		// change makes the request or the updater the one to refuse.
		change func(request *agentprotocol.StartUpdateRequest, updater *Updater)
		want   agentprotocol.UpdateFailure
	}{
		"a manifest changed after signing": {
			change: func(request *agentprotocol.StartUpdateRequest, _ *Updater) {
				request.Manifest = bytes.Replace(request.Manifest, []byte("0.3.0"), []byte("0.3.1"), 1)
			},
			want: agentprotocol.UpdateFailure_UPDATE_FAILURE_SIGNATURE_INVALID,
		},
		"another key's signature": {
			change: func(request *agentprotocol.StartUpdateRequest, _ *Updater) {
				request.ManifestSignature = otherSource.signer.Sign(request.Manifest)
			},
			want: agentprotocol.UpdateFailure_UPDATE_FAILURE_SIGNATURE_INVALID,
		},
		"no signature": {
			change: func(request *agentprotocol.StartUpdateRequest, _ *Updater) { request.ManifestSignature = nil },
			want:   agentprotocol.UpdateFailure_UPDATE_FAILURE_SIGNATURE_INVALID,
		},
		"no trusted key in this build": {
			change: func(_ *agentprotocol.StartUpdateRequest, updater *Updater) { updater.trustedKeys = nil },
			want:   agentprotocol.UpdateFailure_UPDATE_FAILURE_SIGNATURE_INVALID,
		},
		"a signed manifest that doesn't parse": {
			change: func(request *agentprotocol.StartUpdateRequest, _ *Updater) {
				request.Manifest, request.ManifestSignature = unsignedManifest, source.signer.Sign(unsignedManifest)
			},
			want: agentprotocol.UpdateFailure_UPDATE_FAILURE_MANIFEST_INVALID,
		},
		"no program for the operating system": {
			change: func(_ *agentprotocol.StartUpdateRequest, updater *Updater) { updater.operatingSystem = "freebsd" },
			want:   agentprotocol.UpdateFailure_UPDATE_FAILURE_NO_MATCHING_ARTIFACT,
		},
		"no program for the architecture": {
			change: func(_ *agentprotocol.StartUpdateRequest, updater *Updater) { updater.architecture = "riscv64" },
			want:   agentprotocol.UpdateFailure_UPDATE_FAILURE_NO_MATCHING_ARTIFACT,
		},
		"native without a release files URL": {
			change: func(request *agentprotocol.StartUpdateRequest, _ *Updater) { request.ReleaseFilesUrl = "" },
			want:   agentprotocol.UpdateFailure_UPDATE_FAILURE_RELEASE_FILES_URL_MISSING,
		},
		"container without an image repository": {
			packaging: PackagingContainer,
			change:    func(request *agentprotocol.StartUpdateRequest, _ *Updater) { request.AgentImageRepository = "" },
			want:      agentprotocol.UpdateFailure_UPDATE_FAILURE_AGENT_IMAGE_REPOSITORY_MISSING,
		},
		"a release files URL without TLS": {
			change: func(request *agentprotocol.StartUpdateRequest, _ *Updater) {
				request.ReleaseFilesUrl = "http://releases.example.com"
			},
			want: agentprotocol.UpdateFailure_UPDATE_FAILURE_RELEASE_FILES_URL_INVALID,
		},
		"an image repository with a tag": {
			packaging: PackagingContainer,
			change: func(request *agentprotocol.StartUpdateRequest, _ *Updater) {
				request.AgentImageRepository = "registry.example.com/elohim-agent:latest"
			},
			want: agentprotocol.UpdateFailure_UPDATE_FAILURE_AGENT_IMAGE_REPOSITORY_INVALID,
		},
		// The address that an agent's packaging doesn't need is checked too.
		"native with an image repository with a tag": {
			change: func(request *agentprotocol.StartUpdateRequest, _ *Updater) {
				request.AgentImageRepository = "registry.example.com/elohim-agent:latest"
			},
			want: agentprotocol.UpdateFailure_UPDATE_FAILURE_AGENT_IMAGE_REPOSITORY_INVALID,
		},
		"container with a release files URL without TLS": {
			packaging: PackagingContainer,
			change: func(request *agentprotocol.StartUpdateRequest, _ *Updater) {
				request.ReleaseFilesUrl = "http://releases.example.com"
			},
			want: agentprotocol.UpdateFailure_UPDATE_FAILURE_RELEASE_FILES_URL_INVALID,
		},
		"an agent that is stopping": {
			change: func(_ *agentprotocol.StartUpdateRequest, updater *Updater) { updater.cancel() },
			want:   agentprotocol.UpdateFailure_UPDATE_FAILURE_AGENT_STOPPED,
		},
		"an agent without an installer": {
			change: func(_ *agentprotocol.StartUpdateRequest, updater *Updater) { updater.install = nil },
			want:   agentprotocol.UpdateFailure_UPDATE_FAILURE_PACKAGING_UNSUPPORTED,
		},
	} {
		test.Run(name, func(test *testing.T) {
			updater, logOutput := source.newUpdater(test, testCase.packaging, func(context.Context, Update) error {
				test.Error("a refused update was installed")
				return nil
			})
			server := newUpdateServer(test, newTestHub(test), updater)
			request := source.request(test, "update1", "0.3.0")
			testCase.change(request, updater)

			response, callError := server.StartUpdate(context.Background(), request)
			updater.wait()
			if callError != nil || response.GetRefusal() != testCase.want {
				test.Fatalf("the answer is %v, error %v; want the refusal %v", response, callError, testCase.want)
			}
			if got := updater.currentStatus(); !proto.Equal(got, noUpdate()) {
				test.Errorf("after the refusal the agent reports %v, want none", got)
			}
			if logged := logOutput.String(); !strings.Contains(logged, testCase.want.String()) || !strings.Contains(logged, `"update":"update1"`) {
				test.Errorf("the refusal isn't in the log with its code and the update's ID: %s", logged)
			}
		})
	}
}

// AC-4: an update ID outside the protocol's form fails the call, and isn't
// logged.
func TestStartUpdateRefusesAMalformedID(test *testing.T) {
	source := updateSource{signer: releasetest.NewSigner(test)}
	updater, logOutput := source.newUpdater(test, PackagingNative, func(context.Context, Update) error { return nil })
	server := newUpdateServer(test, newTestHub(test), updater)
	for _, malformedID := range []string{"", "Update", "a-b", "a\nb", strings.Repeat("a", 65)} {
		_, callError := server.StartUpdate(context.Background(), source.request(test, malformedID, "0.3.0"))
		if status.Code(callError) != codes.InvalidArgument {
			test.Errorf("ID %q: error %v, want InvalidArgument", malformedID, callError)
		}
	}
	if logged := logOutput.String(); logged != "" {
		test.Errorf("a malformed ID was logged: %s", logged)
	}
}

// AC-4, AC-5, AC-8: the agent that the run command starts has an installer for
// either packaging, so it checks what it is asked to install, and trusts only
// the keys compiled into it.
func TestRunChecksUpdatesInEitherPackaging(test *testing.T) {
	source := updateSource{signer: releasetest.NewSigner(test)}
	hub := newTestHub(test)
	for _, packaging := range []Packaging{PackagingNative, PackagingContainer} {
		stateDirectory := test.TempDir()
		if saveError := SaveState(stateDirectory, enrolledState(test, hub.pin)); saveError != nil {
			test.Fatal(saveError)
		}
		address := startRunWith(test, RunConfig{
			StateDirectory: stateDirectory, ListenAddress: "127.0.0.1:0", HostRoot: test.TempDir(), Packaging: packaging,
			DockerSocketPath: filepath.Join(stateDirectory, "no-docker.sock"),
		}, &synchronizedBuffer{})
		client := dialAgent(test, address, hubTLSConfig(test, hub.presented(), nil))
		// This build trusts only the release key, not the test's, so the request gets no
		// further than that.
		if refusal := startUpdateCall(test, client, source.request(test, "update1", "0.3.0")); refusal != agentprotocol.UpdateFailure_UPDATE_FAILURE_SIGNATURE_INVALID {
			test.Errorf("packaging %d: the answer is %v, want the signature refused", packaging, refusal)
		}
		if got := reportedStatus(test, client); !proto.Equal(got, noUpdate()) {
			test.Errorf("packaging %d: the agent reports %v, want no update", packaging, got)
		}
	}
}

// AC-3, AC-4 (settled: a second update while one runs): the agent refuses it,
// also with the same ID, and the first goes on. Once that has failed another
// can start.
func TestStartUpdateRunsOneUpdateAtATime(test *testing.T) {
	source := updateSource{signer: releasetest.NewSigner(test)}
	hub := newTestHub(test)
	endInstall := make(chan error)
	// Ends every installation still running, also one that should have been
	// refused, so the agent can stop.
	defer close(endInstall)
	updater, _ := source.newUpdater(test, PackagingNative, func(context.Context, Update) error { return <-endInstall })
	running := serveUntilTestEnds(test, newUpdateServer(test, hub, updater))
	client := dialAgent(test, running.address, hubTLSConfig(test, hub.presented(), nil))

	if refusal := startUpdateCall(test, client, source.request(test, "first", "0.3.0")); refusal != agentprotocol.UpdateFailure_UPDATE_FAILURE_UNSPECIFIED {
		test.Fatalf("the first update was refused: %v", refusal)
	}
	for _, updateID := range []string{"second", "first"} {
		if refusal := startUpdateCall(test, client, source.request(test, updateID, "0.3.0")); refusal != agentprotocol.UpdateFailure_UPDATE_FAILURE_ALREADY_UPDATING {
			test.Errorf("update %s beside the first: %v, want it refused", updateID, refusal)
		}
	}
	if got := reportedStatus(test, client); !proto.Equal(got, runningUpdate("first")) {
		test.Errorf("the agent reports %v, want the first update running", got)
	}

	endInstall <- errors.New("the disk is full")
	wantFirst := failedUpdate("first", agentprotocol.UpdateFailure_UPDATE_FAILURE_INTERNAL_ERROR)
	waitUntil(test, "the first update failed", func() bool { return proto.Equal(reportedStatus(test, client), wantFirst) })
	if refusal := startUpdateCall(test, client, source.request(test, "second", "0.3.0")); refusal != agentprotocol.UpdateFailure_UPDATE_FAILURE_UNSPECIFIED {
		test.Errorf("after the first failed, the second was refused: %v", refusal)
	}
}

// AC-4, AC-11 (settled: fixed codes): a failed installation is reported with
// the code of its error, or as an internal error when it has none. What the
// error says goes only into the agent's log.
func TestAFailedInstallationIsReportedByItsCode(test *testing.T) {
	const details = "the distribution point answered: <script>"
	source := updateSource{signer: releasetest.NewSigner(test)}
	for want, installError := range map[agentprotocol.UpdateFailure]error{
		agentprotocol.UpdateFailure_UPDATE_FAILURE_HASH_MISMATCH: fmt.Errorf("installing: %w",
			&UpdateError{Failure: agentprotocol.UpdateFailure_UPDATE_FAILURE_HASH_MISMATCH, Cause: errors.New(details)}),
		agentprotocol.UpdateFailure_UPDATE_FAILURE_INTERNAL_ERROR: errors.New(details),
		// A time limit of the installer's own, not the update's.
		agentprotocol.UpdateFailure_UPDATE_FAILURE_DOWNLOAD_FAILED: &UpdateError{
			Failure: agentprotocol.UpdateFailure_UPDATE_FAILURE_DOWNLOAD_FAILED, Cause: fmt.Errorf("%s: %w", details, context.DeadlineExceeded),
		},
	} {
		updater, logOutput := source.newUpdater(test, PackagingNative, func(context.Context, Update) error { return installError })
		if refusal := updater.start(context.Background(), source.request(test, "update1", "0.3.0")); refusal != nil {
			test.Fatal(refusal)
		}
		updater.wait()
		if got := updater.currentStatus(); !proto.Equal(got, failedUpdate("update1", want)) {
			test.Errorf("the agent reports %v, want the failure %v", got, want)
		}
		if logged := logOutput.String(); !strings.Contains(logged, "the distribution point answered") || !strings.Contains(logged, want.String()) {
			test.Errorf("the log doesn't hold the error and its code %v: %s", want, logged)
		}
	}
}

// AC-4 (settled: the agent gives up before the hub does): an update that
// hasn't replaced the agent 5 minutes after StartUpdate is ended and failed,
// whatever code the installer's error has.
func TestAnUpdateHasFiveMinutes(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		source := updateSource{signer: releasetest.NewSigner(test)}
		updater, _ := source.newUpdater(test, PackagingNative, func(ctx context.Context, _ Update) error {
			<-ctx.Done()
			return &UpdateError{Failure: agentprotocol.UpdateFailure_UPDATE_FAILURE_DOWNLOAD_FAILED, Cause: fmt.Errorf("downloading: %w", ctx.Err())}
		})
		if refusal := updater.start(context.Background(), source.request(test, "update1", "0.3.0")); refusal != nil {
			test.Fatal(refusal)
		}
		time.Sleep(5*time.Minute - time.Millisecond)
		synctest.Wait()
		if got := updater.currentStatus(); !proto.Equal(got, runningUpdate("update1")) {
			test.Errorf("just before 5 minutes the agent reports %v, want the update running", got)
		}
		time.Sleep(time.Millisecond)
		synctest.Wait()
		if got := updater.currentStatus(); !proto.Equal(got, failedUpdate("update1", agentprotocol.UpdateFailure_UPDATE_FAILURE_TIME_LIMIT)) {
			test.Errorf("after 5 minutes the agent reports %v, want the update failed for its time limit", got)
		}
	})
}

// AC-4 (settled: what ends the background work): a connection that the hub
// closes doesn't end the update, and the next one reports it. Stopping the
// agent's server ends it, and Serve returns only once the installer has.
func TestOnlyStoppingTheAgentEndsTheUpdate(test *testing.T) {
	source := updateSource{signer: releasetest.NewSigner(test)}
	hub := newTestHub(test)
	installEnds := make(chan struct{})
	updater, _ := source.newUpdater(test, PackagingNative, func(ctx context.Context, _ Update) error {
		<-ctx.Done()
		time.Sleep(100 * time.Millisecond) // removing its files takes a moment
		close(installEnds)
		return fmt.Errorf("downloading: %w", ctx.Err())
	})
	listener, listenError := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if listenError != nil {
		test.Fatal(listenError)
	}
	serveContext, stopServing := context.WithCancel(context.Background())
	defer stopServing()
	served := make(chan error, 1)
	server := newUpdateServer(test, hub, updater)
	go func() { served <- server.Serve(serveContext, listener) }()

	firstConnection, dialError := grpc.NewClient(listener.Addr().String(),
		grpc.WithTransportCredentials(credentials.NewTLS(hubTLSConfig(test, hub.presented(), nil))))
	if dialError != nil {
		test.Fatal(dialError)
	}
	if refusal := startUpdateCall(test, agentprotocol.NewAgentClient(firstConnection), source.request(test, "update1", "0.3.0")); refusal != agentprotocol.UpdateFailure_UPDATE_FAILURE_UNSPECIFIED {
		test.Fatalf("the update was refused: %v", refusal)
	}
	if closeError := firstConnection.Close(); closeError != nil {
		test.Fatal(closeError)
	}
	nextClient := dialAgent(test, listener.Addr().String(), hubTLSConfig(test, hub.presented(), nil))
	if got := reportedStatus(test, nextClient); !proto.Equal(got, runningUpdate("update1")) {
		test.Errorf("on the next connection the agent reports %v, want the update running", got)
	}

	stopServing()
	if serveError := <-served; serveError != nil {
		test.Errorf("Serve: %v", serveError)
	}
	select {
	case <-installEnds:
	default:
		test.Error("Serve returned before the installer did")
	}
	if got := updater.currentStatus(); !proto.Equal(got, failedUpdate("update1", agentprotocol.UpdateFailure_UPDATE_FAILURE_AGENT_STOPPED)) {
		test.Errorf("the stopped agent has the status %v, want the update failed because it stopped", got)
	}
}
