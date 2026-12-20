package machines

import (
	"strings"

	"elohim/internal/shared/agentprotocol"
)

// UpdateFailure is the fixed code of why an update failed, with the values of
// the API's UpdateFailureReason. It is either one of the hub's own, below, or
// the name of one the agent reported (AgentUpdateFailure).
type UpdateFailure string

const (
	// UpdateFailureNone is an update that succeeded.
	UpdateFailureNone UpdateFailure = ""
	// UpdateUnsupported means the agent doesn't serve the request to update,
	// so it was built before there was one.
	UpdateUnsupported UpdateFailure = "unsupported"
	// UpdateNotDelivered means the request couldn't be sent to the agent, or
	// its answer didn't arrive.
	UpdateNotDelivered UpdateFailure = "notDelivered"
	// UpdateManifestTooLarge means the release's manifest doesn't fit into a
	// message of the agent protocol, so nothing was sent.
	UpdateManifestTooLarge UpdateFailure = "manifestTooLarge"
	// UpdateInterrupted means the agent no longer has the update and isn't on
	// its version either. It was restarted or replaced.
	UpdateInterrupted UpdateFailure = "interrupted"
	// UpdateTimedOut means the agent wasn't on the target version within
	// UpdateTimeout.
	UpdateTimedOut UpdateFailure = "timeout"
	// UpdateFailureOther is a code that this hub doesn't know.
	UpdateFailureOther UpdateFailure = "other"
)

// agentFailurePrefix is what the protocol's names of the agent's codes start
// with.
const agentFailurePrefix = "UPDATE_FAILURE_"

// AgentUpdateFailure returns the code for one that an agent reported: the
// protocol's name of it in the API's spelling, so
// UPDATE_FAILURE_HASH_MISMATCH is "hashMismatch". The protocol is the one
// list of them. A number the hub doesn't know is UpdateFailureOther, and so is
// 0, which an agent that failed never sends.
func AgentUpdateFailure(code agentprotocol.UpdateFailure) UpdateFailure {
	name, isKnown := agentprotocol.UpdateFailure_name[int32(code)]
	if !isKnown || code == agentprotocol.UpdateFailure_UPDATE_FAILURE_UNSPECIFIED {
		return UpdateFailureOther
	}
	words := strings.Split(strings.ToLower(strings.TrimPrefix(name, agentFailurePrefix)), "_")
	var spelled strings.Builder
	spelled.WriteString(words[0])
	for _, word := range words[1:] {
		spelled.WriteString(strings.ToUpper(word[:1]))
		spelled.WriteString(word[1:])
	}
	return UpdateFailure(spelled.String())
}

// updateFailures are all the codes there are: the hub's own and, by their
// names, the agent's. It's built once and never changed.
var updateFailures = func() map[UpdateFailure]struct{} {
	failures := map[UpdateFailure]struct{}{
		UpdateUnsupported: {}, UpdateNotDelivered: {}, UpdateManifestTooLarge: {}, UpdateInterrupted: {}, UpdateTimedOut: {},
		UpdateFailureOther: {},
	}
	for number := range agentprotocol.UpdateFailure_name {
		if code := agentprotocol.UpdateFailure(number); code != agentprotocol.UpdateFailure_UPDATE_FAILURE_UNSPECIFIED {
			failures[AgentUpdateFailure(code)] = struct{}{}
		}
	}
	return failures
}()

// UpdateFailures returns every code there is, in no order.
func UpdateFailures() []UpdateFailure {
	failures := make([]UpdateFailure, 0, len(updateFailures))
	for failure := range updateFailures {
		failures = append(failures, failure)
	}
	return failures
}
