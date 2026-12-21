package agents

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"elohim/internal/hub/machines"
	"elohim/internal/shared/agentprotocol"
)

// startUpdateCallTimeout is how long the agent has to accept or refuse an
// update.
const startUpdateCallTimeout = 10 * time.Second

// activeUpdate is an update that the machine's agent was told about and that
// has no outcome yet.
type activeUpdate struct {
	id string
	// targetVersion is the release's version without a "v".
	targetVersion string
	requestedAt   time.Time
}

// updateMemory is what a machine's goroutine remembers about the machine's
// update.
type updateMemory struct {
	// isLoaded says that active was read from the machine's row, which is
	// where an update is kept that an earlier run of the hub requested.
	isLoaded bool
	// active is the update whose outcome is awaited, or nil. One that is
	// still being delivered isn't here: what the agent says meanwhile may be
	// from before it was told.
	active *activeUpdate
}

// updateAnswer is what came of telling the agent to update.
type updateAnswer struct {
	update activeUpdate
	// failure is why the update doesn't start, or UpdateFailureNone if the
	// agent accepted it.
	failure machines.UpdateFailure
}

// updateMailbox holds a machine's order until the machine's goroutine takes
// it. Make one with newUpdateMailbox.
type updateMailbox struct {
	// orderSignal tells the goroutine that there may be an order to take. It
	// holds one signal at most, so sending never blocks.
	orderSignal chan struct{}

	mutex sync.Mutex // guards order
	// order is the last one put that wasn't taken, or nil.
	order *machines.UpdateOrder
}

func newUpdateMailbox() *updateMailbox {
	return &updateMailbox{orderSignal: make(chan struct{}, 1)}
}

// put leaves order for the machine's goroutine, in place of one that nobody
// took.
func (mailbox *updateMailbox) put(order machines.UpdateOrder) {
	mailbox.mutex.Lock()
	mailbox.order = &order
	mailbox.mutex.Unlock()
	select {
	case mailbox.orderSignal <- struct{}{}:
	default:
		// A signal is already waiting, and whoever gets it takes this order.
	}
}

// take returns the order and removes it. There is none after a signal whose
// order was taken with the signal before it.
func (mailbox *updateMailbox) take() (order machines.UpdateOrder, found bool) {
	mailbox.mutex.Lock()
	defer mailbox.mutex.Unlock()
	if mailbox.order == nil {
		return machines.UpdateOrder{}, false
	}
	order = *mailbox.order
	mailbox.order = nil
	return order, true
}

// updateMailboxOf returns the machine's mailbox, the same one each time.
func (dialer *Dialer) updateMailboxOf(machineID string) *updateMailbox {
	dialer.mutex.Lock()
	defer dialer.mutex.Unlock()
	mailbox, found := dialer.updateMailboxes[machineID]
	if !found {
		mailbox = newUpdateMailbox()
		dialer.updateMailboxes[machineID] = mailbox
	}
	return mailbox
}

// SendUpdate has the machine's goroutine tell the agent to update, on the
// connection it holds or the one it's about to make. If there is neither, the
// update fails as not delivered. An order that nobody took is replaced: its
// update has ended, as the registry records no other before that. The registry
// calls it after recording the update.
func (dialer *Dialer) SendUpdate(machineID string, order machines.UpdateOrder) {
	dialer.updateMailboxOf(machineID).put(order)
}

// loadActiveUpdate returns the machine's update that has no outcome yet, or
// nil.
func loadActiveUpdate(ctx context.Context, mainDatabase *sql.DB, machineID string) (*activeUpdate, error) {
	var update activeUpdate
	var requestedAt int64
	scanError := mainDatabase.QueryRowContext(ctx, `
		SELECT update_id, update_target_version, update_requested_at
		FROM machines WHERE id = ? AND update_id IS NOT NULL AND update_ended_at IS NULL`, machineID).
		Scan(&update.id, &update.targetVersion, &requestedAt)
	if errors.Is(scanError, sql.ErrNoRows) {
		return nil, nil
	}
	if scanError != nil {
		return nil, fmt.Errorf("reading the update of machine %s: %w", machineID, scanError)
	}
	update.requestedAt = time.UnixMilli(requestedAt)
	return &update, nil
}

// prepareUpdate readies memory for an attempt to reach the machine: it reads
// an update that an earlier run of the hub left, the first time, and ends one
// that has had its time. The machine need not be reached for that.
func (dialer *Dialer) prepareUpdate(ctx context.Context, machineID string, memory *updateMemory, logger *slog.Logger) {
	if !memory.isLoaded {
		active, loadError := loadActiveUpdate(ctx, dialer.mainDatabase, machineID)
		if loadError != nil {
			if ctx.Err() == nil {
				logger.Error("reading the machine's update failed", "error", loadError)
			}
			return
		}
		memory.active, memory.isLoaded = active, true
	}
	if memory.active != nil && machines.IsUpdateOverdue(memory.active.requestedAt, dialer.now()) {
		dialer.endUpdate(ctx, machineID, memory, machines.UpdateTimedOut, logger)
	}
}

// refuseUndeliverable ends an update whose order came while the hub has no
// connection to the machine's agent.
func (dialer *Dialer) refuseUndeliverable(
	ctx context.Context, machineID string, order machines.UpdateOrder, memory *updateMemory, logger *slog.Logger,
) {
	memory.active = &activeUpdate{id: order.ID, targetVersion: order.Offer.Version, requestedAt: order.RequestedAt}
	dialer.endUpdate(ctx, machineID, memory, machines.UpdateNotDelivered, logger)
}

// endUpdate records the outcome of the active update and forgets it. If that
// fails the update stays active, and is judged again later.
func (dialer *Dialer) endUpdate(
	ctx context.Context, machineID string, memory *updateMemory, failure machines.UpdateFailure, logger *slog.Logger,
) {
	update := memory.active
	endError := machines.EndUpdate(ctx, dialer.mainDatabase, dialer.auditLog, machineID, update.id, failure, dialer.now())
	if endError != nil {
		if ctx.Err() == nil {
			logger.Error("recording the outcome of the update failed", "update", update.id, "error", endError)
		}
		return
	}
	memory.active = nil
	if failure == machines.UpdateFailureNone {
		logger.Info("the agent was updated", "update", update.id, "version", update.targetVersion)
		return
	}
	logger.Warn("updating the agent failed", "update", update.id, "version", update.targetVersion, "reason", string(failure))
}

// deliverUpdates tells the agent on a held connection about each order that
// comes, beside the connection's heartbeats, and sends what came of it to
// answers, which it closes at its end. It ends once stopSignal is closed or
// ctx is cancelled, after the answer to an order it has already taken: so the
// hub closing a connection over its certificate doesn't lose the answer.
func (dialer *Dialer) deliverUpdates(
	ctx context.Context, client agentprotocol.AgentClient, mailbox *updateMailbox, stopSignal <-chan struct{},
	answers chan<- updateAnswer, logger *slog.Logger,
) {
	defer close(answers)
	for {
		select {
		case <-ctx.Done():
			return
		case <-stopSignal:
			return
		case <-mailbox.orderSignal:
			order, found := mailbox.take()
			if !found {
				continue
			}
			answers <- updateAnswer{
				update:  activeUpdate{id: order.ID, targetVersion: order.Offer.Version, requestedAt: order.RequestedAt},
				failure: dialer.startUpdate(ctx, client, order, logger),
			}
		}
	}
}

// startUpdate tells the agent to update, once, and returns why it doesn't, or
// UpdateFailureNone if it accepted.
func (dialer *Dialer) startUpdate(
	ctx context.Context, client agentprotocol.AgentClient, order machines.UpdateOrder, logger *slog.Logger,
) machines.UpdateFailure {
	request := &agentprotocol.StartUpdateRequest{
		UpdateId: order.ID, Manifest: order.Offer.Manifest, ManifestSignature: order.Offer.ManifestSignature,
		ReleaseFilesUrl: order.Offer.ReleaseFilesURL, AgentImageRepository: order.Offer.AgentImageRepository,
		ReleaseRedirectServers: order.Offer.ReleaseRedirectServers,
	}
	if proto.Size(request) > agentprotocol.MaximumMessageBytes {
		return machines.UpdateManifestTooLarge
	}
	callContext, cancelCall := context.WithTimeout(ctx, startUpdateCallTimeout)
	defer cancelCall()
	response, callError := client.StartUpdate(callContext, request)
	if callError != nil {
		code := status.Code(callError)
		if ctx.Err() == nil {
			// Only the status code: the status text is the agent's.
			logger.Warn("telling the agent to update failed", "update", order.ID, "code", code.String())
		}
		if code == codes.PermissionDenied || code == codes.Unimplemented {
			return machines.UpdateUnsupported
		}
		return machines.UpdateNotDelivered
	}
	if response.GetRefusal() != agentprotocol.UpdateFailure_UPDATE_FAILURE_UNSPECIFIED {
		return machines.AgentUpdateFailure(response.GetRefusal())
	}
	logger.Info("the agent accepted the update", "update", order.ID, "version", order.Offer.Version)
	return machines.UpdateFailureNone
}

// takeAnswer makes the delivered update the active one, or records that it
// failed. The next heartbeat's answer judges an active one. The answer comes in
// beside the heartbeats, so the debug line says from which heartbeat on.
func (dialer *Dialer) takeAnswer(ctx context.Context, machineID string, answer updateAnswer, memory *updateMemory, logger *slog.Logger) {
	memory.active = &answer.update
	if answer.failure != machines.UpdateFailureNone {
		dialer.endUpdate(ctx, machineID, memory, answer.failure, logger)
	}
	logger.Debug("took the agent's answer to the update", "update", answer.update.id)
}

// judgeUpdate ends the active update if what the hub now knows decides it.
// agentVersion is the version in the report the agent gave on this connection,
// or "" if it gave none that was accepted, and agentStatus what its last
// heartbeat's answer said of its update, or nil if it said nothing.
func (dialer *Dialer) judgeUpdate(
	ctx context.Context, machineID, agentVersion string, agentStatus *agentprotocol.UpdateStatus, memory *updateMemory, logger *slog.Logger,
) {
	if memory.active == nil {
		return
	}
	if hasEnded, failure := memory.active.outcome(agentVersion, agentStatus, dialer.now()); hasEnded {
		dialer.endUpdate(ctx, machineID, memory, failure, logger)
	}
}

// outcome decides whether the update has ended at now, and why if it failed
// (spec m1/agent-update, "How an update ends"). See judgeUpdate for the
// parameters.
func (update activeUpdate) outcome(
	agentVersion string, agentStatus *agentprotocol.UpdateStatus, now time.Time,
) (hasEnded bool, failure machines.UpdateFailure) {
	if machines.RunsRelease(agentVersion, update.targetVersion) {
		return true, machines.UpdateFailureNone
	}
	if machines.IsUpdateOverdue(update.requestedAt, now) {
		return true, machines.UpdateTimedOut
	}
	// A state of another update says the same as none: the agent doesn't know
	// this one.
	isThisUpdate := agentStatus.GetUpdateId() == update.id
	switch agentStatus.GetState() {
	case agentprotocol.UpdateState_UPDATE_STATE_FAILED:
		if isThisUpdate {
			return true, machines.AgentUpdateFailure(agentStatus.GetFailure())
		}
	case agentprotocol.UpdateState_UPDATE_STATE_RUNNING:
		if isThisUpdate {
			return false, machines.UpdateFailureNone
		}
	case agentprotocol.UpdateState_UPDATE_STATE_NONE:
	default:
		// Not reported, by an agent built before there were updates or with a
		// state this hub doesn't know.
		return false, machines.UpdateFailureNone
	}
	// Without a report the agent may already be the new version.
	if agentVersion == "" {
		return false, machines.UpdateFailureNone
	}
	return true, machines.UpdateInterrupted
}
