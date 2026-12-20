package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"runtime"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"elohim/internal/shared/agentprotocol"
	"elohim/internal/shared/distribution"
	"elohim/internal/shared/release"
)

// updateTimeLimit is how long an update may take from StartUpdate until the
// agent is replaced. The hub gives up after 10 minutes: until then the new
// version still has to start and connect.
const updateTimeLimit = 5 * time.Minute

// updateIDPattern is the form of an update's ID: it goes into the log and
// into what an installer leaves on the machine.
var updateIDPattern = regexp.MustCompile("^[a-z0-9]{1,64}$")

// Update is an update that the agent has checked: the release is signed by a
// key the agent trusts, and every field keeps to its rules.
type Update struct {
	// ID is the hub's name for the update: 1 to 64 characters from a-z and
	// 0-9.
	ID string
	// Version is the release's version without a "v", e.g. "0.3.0". It is for
	// the address of the release's files, not for comparing: the agent takes
	// any signed release.
	Version string
	// Artifact is the release's build for this agent: for a native agent the
	// program for its operating system and architecture, with a file name and
	// a hash, and for one in a container the agent's image, with a digest.
	Artifact release.Artifact
	// ReleaseFilesURL has no trailing slash. It is empty only for an agent in
	// a container, when the hub has none.
	ReleaseFilesURL string
	// ReleaseRedirectServers is the servers, besides that of
	// ReleaseFilesURL, that a redirect of a download is followed to, as the
	// hub sent them: an entry that breaks the rules matches nothing
	// (distribution.RedirectPolicy).
	ReleaseRedirectServers []string
	// AgentImageRepository is empty only for a native agent, when the hub has
	// none.
	AgentImageRepository string
}

// InstallUpdate replaces this agent with the one in update: it fetches the
// artifact, checks it against its hash or digest, and puts it in the agent's
// place. Each packaging has its own.
//
// It returns nil once the agent is replaced, which means that this process is
// about to end, and otherwise an error after which everything is as it was
// before, best an *UpdateError. It must give up and return soon after ctx
// ends, which it does when the update takes too long or the agent stops, and
// its error then wraps what ended it. Only once something else has begun to
// replace the agent may it go on waiting for that, for a few minutes, or return
// nil when the agent stops.
type InstallUpdate func(ctx context.Context, update Update) error

// UpdateError is why an update was refused or failed. The hub is told only
// Failure; Cause goes into the agent's log. Cause is never nil: whoever makes
// an UpdateError sets it.
type UpdateError struct {
	Failure agentprotocol.UpdateFailure
	Cause   error
}

func (updateError *UpdateError) Error() string {
	return updateError.Cause.Error()
}

func (updateError *UpdateError) Unwrap() error {
	return updateError.Cause
}

// Updater checks the updates that the hub asks for, runs one at a time in the
// background, and knows the state of the last one. Make one with NewUpdater
// and give it to NewServer, which stops it.
type Updater struct {
	packaging Packaging
	// operatingSystem and architecture are what this agent was built for, as
	// GOOS and GOARCH values.
	operatingSystem string
	architecture    string
	trustedKeys     []release.TrustedKey
	// install is nil only for an agent that refuses every update.
	install InstallUpdate
	logger  *slog.Logger

	// worker is the goroutine of the running update.
	worker sync.WaitGroup

	mutex sync.Mutex // guards status, cancelRunning and isStopped
	// status is the state of the last update that was started. It is
	// replaced, never changed, so the heartbeats can send it without the lock.
	status *agentprotocol.UpdateStatus
	// cancelRunning ends the last update that was started; it does nothing
	// when there is none.
	cancelRunning context.CancelFunc
	// isStopped says that the agent is stopping and starts no more updates.
	isStopped bool
}

// NewUpdater returns the updater of an agent with packaging. It trusts the
// releases signed by trustedKeys: pass release.EmbeddedTrustedKeys outside
// tests. install is what replaces the agent; with nil every update is refused.
func NewUpdater(packaging Packaging, trustedKeys []release.TrustedKey, install InstallUpdate, logger *slog.Logger) *Updater {
	return &Updater{
		packaging: packaging, operatingSystem: runtime.GOOS, architecture: runtime.GOARCH, trustedKeys: trustedKeys, install: install,
		logger: logger, status: &agentprotocol.UpdateStatus{State: agentprotocol.UpdateState_UPDATE_STATE_NONE}, cancelRunning: func() {},
	}
}

// StartUpdate checks the update that the hub asks for and starts it in the
// background, or answers why it doesn't. The heartbeats then carry its state.
// The end of this call or of the hub's connection doesn't end the update.
func (server *Server) StartUpdate(ctx context.Context, request *agentprotocol.StartUpdateRequest) (*agentprotocol.StartUpdateResponse, error) {
	updateID := request.GetUpdateId()
	if !updateIDPattern.MatchString(updateID) {
		return nil, status.Error(codes.InvalidArgument, "the update ID is malformed")
	}
	if refusal := server.updater.start(ctx, request); refusal != nil {
		server.logger.Warn("refused the hub's update", "update", updateID, "reason", refusal.Failure.String(), "error", refusal.Cause)
		return &agentprotocol.StartUpdateResponse{Refusal: refusal.Failure}, nil
	}
	return &agentprotocol.StartUpdateResponse{}, nil
}

// start checks request and runs the update in the background, also after ctx
// ends. It returns why the update is refused, or nil once it runs; a refusal
// doesn't change the state of the last update.
func (updater *Updater) start(ctx context.Context, request *agentprotocol.StartUpdateRequest) *UpdateError {
	if updater.install == nil {
		return refuseUpdate(agentprotocol.UpdateFailure_UPDATE_FAILURE_PACKAGING_UNSUPPORTED, "this version can't update an agent installed like this one")
	}
	update, refusal := updater.check(request)
	if refusal != nil {
		return refusal
	}

	updater.mutex.Lock()
	defer updater.mutex.Unlock()
	if updater.isStopped {
		return refuseUpdate(agentprotocol.UpdateFailure_UPDATE_FAILURE_AGENT_STOPPED, "the agent is stopping")
	}
	if updater.status.GetState() == agentprotocol.UpdateState_UPDATE_STATE_RUNNING {
		return refuseUpdate(agentprotocol.UpdateFailure_UPDATE_FAILURE_ALREADY_UPDATING, "another update is still running")
	}
	updateContext, cancelUpdate := context.WithTimeout(context.WithoutCancel(ctx), updateTimeLimit)
	updater.cancelRunning = cancelUpdate
	updater.status = &agentprotocol.UpdateStatus{State: agentprotocol.UpdateState_UPDATE_STATE_RUNNING, UpdateId: update.ID}
	updater.worker.Go(func() {
		defer cancelUpdate()
		updater.run(updateContext, update)
	})
	return nil
}

// refuseUpdate returns the refusal for failure, with explanation for the
// agent's log.
func refuseUpdate(failure agentprotocol.UpdateFailure, explanation string) *UpdateError {
	return &UpdateError{Failure: failure, Cause: errors.New(explanation)}
}

// check returns the update that request describes, or why it is refused: a
// manifest that isn't signed by a trusted key or doesn't parse, an address
// that is missing or breaks its rules, or a release without a build for this
// agent. It never compares the release's version with the agent's or the
// hub's: any signed release is accepted, older ones included.
func (updater *Updater) check(request *agentprotocol.StartUpdateRequest) (Update, *UpdateError) {
	manifest, _, verifyError := release.Verify(request.GetManifest(), request.GetManifestSignature(), updater.trustedKeys)
	switch {
	case errors.Is(verifyError, release.ErrManifestInvalid), errors.Is(verifyError, release.ErrManifestTooLarge):
		return Update{}, &UpdateError{Failure: agentprotocol.UpdateFailure_UPDATE_FAILURE_MANIFEST_INVALID, Cause: verifyError}
	case verifyError != nil:
		return Update{}, &UpdateError{Failure: agentprotocol.UpdateFailure_UPDATE_FAILURE_SIGNATURE_INVALID, Cause: verifyError}
	}

	update := Update{
		ID: request.GetUpdateId(), Version: manifest.Version, AgentImageRepository: request.GetAgentImageRepository(),
		ReleaseRedirectServers: request.GetReleaseRedirectServers(),
	}
	if updater.packaging == PackagingNative && request.GetReleaseFilesUrl() == "" {
		return Update{}, refuseUpdate(agentprotocol.UpdateFailure_UPDATE_FAILURE_RELEASE_FILES_URL_MISSING, "the hub has no release files URL")
	}
	if updater.packaging == PackagingContainer && update.AgentImageRepository == "" {
		return Update{}, refuseUpdate(agentprotocol.UpdateFailure_UPDATE_FAILURE_AGENT_IMAGE_REPOSITORY_MISSING, "the hub has no agent image repository")
	}
	if request.GetReleaseFilesUrl() != "" {
		normalized, isValid := distribution.NormalizeReleaseFilesURL(request.GetReleaseFilesUrl())
		if !isValid {
			return Update{}, refuseUpdate(agentprotocol.UpdateFailure_UPDATE_FAILURE_RELEASE_FILES_URL_INVALID, "the hub's release files URL breaks the rules")
		}
		update.ReleaseFilesURL = normalized
	}
	if update.AgentImageRepository != "" && !distribution.IsAgentImageRepository(update.AgentImageRepository) {
		return Update{}, refuseUpdate(agentprotocol.UpdateFailure_UPDATE_FAILURE_AGENT_IMAGE_REPOSITORY_INVALID, "the hub's agent image repository breaks the rules")
	}

	artifact, found := updater.artifactFor(manifest)
	if !found {
		return Update{}, &UpdateError{
			Failure: agentprotocol.UpdateFailure_UPDATE_FAILURE_NO_MATCHING_ARTIFACT,
			Cause:   fmt.Errorf("release %s has no build for this agent on %s/%s", manifest.Version, updater.operatingSystem, updater.architecture),
		}
	}
	update.Artifact = artifact
	return update, nil
}

// artifactFor returns the release's build for this agent: the agent's image
// for one in a container, and otherwise the agent's program for the operating
// system and architecture this one was built for.
func (updater *Updater) artifactFor(manifest release.Manifest) (artifact release.Artifact, found bool) {
	for _, candidate := range manifest.Artifacts {
		if candidate.Component != release.ComponentAgent {
			continue
		}
		if updater.packaging == PackagingContainer {
			if candidate.Kind == release.KindImage {
				return candidate, true
			}
			continue
		}
		if candidate.Kind == release.KindBinary && candidate.OS == updater.operatingSystem && candidate.Architecture == updater.architecture {
			return candidate, true
		}
	}
	return release.Artifact{}, false
}

// run installs update and, if that fails, keeps why for the heartbeats. When
// it succeeds the state stays running until this process ends: an agent that
// was replaced has nothing more to report.
func (updater *Updater) run(ctx context.Context, update Update) {
	updater.logger.Info("updating the agent", "update", update.ID, "version", update.Version)
	installError := updater.install(ctx, update)
	if installError == nil {
		updater.logger.Info("the agent was replaced by the update", "update", update.ID, "version", update.Version)
		return
	}
	failure := updateFailureOf(ctx, installError)
	updater.logger.Error("updating the agent failed", "update", update.ID, "version", update.Version, "reason", failure.String(), "error", installError)
	updater.mutex.Lock()
	defer updater.mutex.Unlock()
	updater.status = &agentprotocol.UpdateStatus{
		State: agentprotocol.UpdateState_UPDATE_STATE_FAILED, UpdateId: update.ID, Failure: failure,
	}
}

// takeUp reports the update updateID, which began before this process did, as
// running until findResult returns why it failed, or nil if it didn't. Until
// then every other update is refused. findResult runs in the background: it
// must return soon after its context ends, which it does when the agent stops,
// and what it returns then isn't reported. Call it before the server serves,
// and before any update is started.
func (updater *Updater) takeUp(ctx context.Context, updateID string, findResult func(ctx context.Context) *UpdateError) {
	resultContext, cancelResult := context.WithCancel(context.WithoutCancel(ctx))
	updater.mutex.Lock()
	defer updater.mutex.Unlock()
	updater.cancelRunning = cancelResult
	updater.status = &agentprotocol.UpdateStatus{State: agentprotocol.UpdateState_UPDATE_STATE_RUNNING, UpdateId: updateID}
	updater.worker.Go(func() {
		defer cancelResult()
		failure := findResult(resultContext)
		if resultContext.Err() != nil {
			return
		}
		result := &agentprotocol.UpdateStatus{State: agentprotocol.UpdateState_UPDATE_STATE_NONE}
		if failure != nil {
			updater.logger.Error("the update failed", "update", updateID, "reason", failure.Failure.String(), "error", failure.Cause)
			result = &agentprotocol.UpdateStatus{State: agentprotocol.UpdateState_UPDATE_STATE_FAILED, UpdateId: updateID, Failure: failure.Failure}
		}
		updater.mutex.Lock()
		defer updater.mutex.Unlock()
		updater.status = result
	})
}

// updateFailureOf returns the code for an installer's error. If the end of
// ctx, the update's context, caused it, the code is what ended it: whatever
// the installer was doing then only failed because of that.
func updateFailureOf(ctx context.Context, installError error) agentprotocol.UpdateFailure {
	if endError := ctx.Err(); endError != nil && errors.Is(installError, endError) {
		if errors.Is(endError, context.DeadlineExceeded) {
			return agentprotocol.UpdateFailure_UPDATE_FAILURE_TIME_LIMIT
		}
		return agentprotocol.UpdateFailure_UPDATE_FAILURE_AGENT_STOPPED
	}
	if updateError, hasCode := errors.AsType[*UpdateError](installError); hasCode {
		return updateError.Failure
	}
	return agentprotocol.UpdateFailure_UPDATE_FAILURE_INTERNAL_ERROR
}

// currentStatus returns the state of the last update, for a heartbeat's
// answer. The caller must not change it.
func (updater *Updater) currentStatus() *agentprotocol.UpdateStatus {
	updater.mutex.Lock()
	defer updater.mutex.Unlock()
	return updater.status
}

// cancel ends the running update, if there is one, and refuses any other from
// now on. It doesn't wait: call wait after it.
func (updater *Updater) cancel() {
	updater.mutex.Lock()
	defer updater.mutex.Unlock()
	updater.isStopped = true
	updater.cancelRunning()
}

// wait returns once the running update has ended. Call it after cancel.
func (updater *Updater) wait() {
	updater.worker.Wait()
}
