package machines

import (
	"context"
	"strings"
	"time"

	"elohim/internal/hub/live"
)

// comparisonInterval is how often PublishChanges looks for changes, and so how
// long one takes to reach an open page. A machine that changes more often has
// one event for each interval.
const comparisonInterval = 2 * time.Second

// comparedMachine is what PublishChanges compares of a machine from one look to
// the next. It's compared with ==, so a value that didn't change has to be equal
// by that too.
type comparedMachine struct {
	displayName string
	address     string
	port        int
	chipColor   ChipColor
	icon        Icon
	// zone is the zero value for a machine in none.
	zone Zone
	// health is the one that the connection gives the machine: a meter past a
	// mark can make Machine.Health worse.
	health Health
	// conditionCodes are those of its conditions, in order and separated by
	// spaces. None is a meter's.
	conditionCodes string
	// tokenState changes by the passing of time too, and on a machine that is
	// up with a new token no condition shows it.
	tokenState TokenState
	// update is the zero value when there is nothing to say. Its RequestedAt is
	// equal by == from one look to the next only because it's made anew each
	// time from the stored milliseconds: for a time.Time that kept a monotonic
	// clock reading or another time zone, == can tell equal moments apart.
	update UpdateStatus
}

// PublishChanges publishes on the live channel which machines changed, until
// ctx ends: run it in a goroutine of its own, and wait for it before closing
// the channel. releaseVersion returns what List takes by that name, as it is
// when it's called.
//
// It compares the machines every comparisonInterval rather than follow each
// change, because a condition can also begin by the passing of time, as when a
// token runs out, and so can the token's state. Each machine that changed, was added or was removed gets one
// live.MachineState event, and all of them together one live.Fleet event. What
// it compares is in comparedMachine: not the values of meters or their
// conditions, so it never reads the metrics. A health that comes from a meter
// reaches open pages when they refetch, which they do every 15 seconds.
//
// The first look has nothing to compare with, so every machine counts as added:
// a page that read the machines before it may have missed a change. When the
// machines can't be read it keeps what it knew, so what changed meanwhile is
// published once they can, and logs the failure once.
func (registry *Registry) PublishChanges(ctx context.Context, publisher live.Publisher, releaseVersion func() string) {
	ticker := time.NewTicker(comparisonInterval)
	defer ticker.Stop()
	var known map[string]comparedMachine
	wasFailing := false
	for {
		current, readError := registry.readCompared(ctx, releaseVersion())
		if ctx.Err() != nil {
			// Also if it could read them: a hub that stops drops its connections,
			// and its hosts aren't down for that.
			return
		}
		if readError == nil {
			registry.publishChanged(publisher, changedMachineIDs(known, current))
			known = current
		}
		registry.logComparisonChange(wasFailing, readError)
		wasFailing = readError != nil
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// logComparisonChange logs when reading the machines to compare starts to fail,
// and when it works again. readError is how the last read ended.
func (registry *Registry) logComparisonChange(wasFailing bool, readError error) {
	switch {
	case readError != nil && !wasFailing:
		registry.logger.Error("can't look for changed hosts; until it works again open pages aren't told of any", "error", readError)
	case readError == nil && wasFailing:
		registry.logger.Info("looking for changed hosts works again")
	}
}

// readCompared returns every machine as PublishChanges compares it, by its ID.
func (registry *Registry) readCompared(ctx context.Context, releaseVersion string) (map[string]comparedMachine, error) {
	selected, storedFacts, now, readError := registry.readFacts(ctx, selectMachines)
	if readError != nil {
		return nil, readError
	}
	compared := make(map[string]comparedMachine, len(selected))
	for machineIndex, machine := range selected {
		stored := storedFacts[machineIndex]
		// Without meters in the facts, none of the conditions is theirs, and the
		// health is the connection's.
		health, _, conditions := healthOf(stored, releaseVersion, now)
		codes := make([]string, 0, len(conditions))
		for _, condition := range conditions {
			codes = append(codes, string(condition.Code))
		}
		entry := comparedMachine{
			displayName: machine.DisplayName, address: machine.Address, port: machine.Port, chipColor: machine.ChipColor, icon: machine.Icon,
			health: health, conditionCodes: strings.Join(codes, " "), tokenState: machine.TokenState,
		}
		if machine.Zone != nil {
			entry.zone = *machine.Zone
		}
		if update := updateStatusOf(stored.lastUpdate, stored.agentVersion, releaseVersion, now); update != nil {
			entry.update = *update
		}
		compared[machine.ID] = entry
	}
	return compared, nil
}

// changedMachineIDs returns the machines that are in only one of known and
// current, or differ between them.
func changedMachineIDs(known, current map[string]comparedMachine) []string {
	var changed []string
	for machineID, machine := range current {
		// With ==, also for the time in it: see comparedMachine.update.
		if knownMachine, wasKnown := known[machineID]; !wasKnown || knownMachine != machine {
			changed = append(changed, machineID)
		}
	}
	for machineID := range known {
		if _, isRegistered := current[machineID]; !isRegistered {
			changed = append(changed, machineID)
		}
	}
	return changed
}

// publishChanged publishes that these machines changed, and nothing if there
// are none.
func (registry *Registry) publishChanged(publisher live.Publisher, machineIDs []string) {
	if len(machineIDs) == 0 {
		return
	}
	topics := make([]live.Topic, 0, len(machineIDs)+1)
	for _, machineID := range machineIDs {
		topics = append(topics, live.Topic{Kind: live.MachineState, MachineID: machineID})
	}
	topics = append(topics, live.Topic{Kind: live.Fleet})
	for _, topic := range topics {
		if publishError := publisher.Publish(topic, live.ChangeData{}); publishError != nil {
			registry.logger.Error("publishing which hosts changed failed; open pages show it when they refetch", "error", publishError)
			return
		}
	}
}
