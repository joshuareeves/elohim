package agents_test

import (
	"testing"

	"elohim/internal/hub/agents"
	"elohim/internal/hub/httpserver"
	"elohim/internal/shared/agentprotocol"
)

// Spec m1/module-sdk, AC-8, settled: every failure that an agent can report has
// a name on the hub, and each name is a stateReason of the API. A failure
// without a name would be shown as other, and a name that the API doesn't have
// would break its contract.
func TestEveryModuleFailureIsAStateReasonOfTheAPI(test *testing.T) {
	failures := []agents.ModuleFailure{agents.ModuleFailureOther}
	for number, code := range agentprotocol.ModuleFailure_name {
		protocolFailure := agentprotocol.ModuleFailure(number)
		if protocolFailure == agentprotocol.ModuleFailure_MODULE_FAILURE_UNSPECIFIED {
			continue
		}
		failure, isNamed := agents.ModuleFailureNames[protocolFailure]
		if !isNamed {
			test.Errorf("the hub has no name for %s", code)
			continue
		}
		failures = append(failures, failure)
	}
	for _, failure := range failures {
		if !httpserver.MachineModuleStateReason(failure).Valid() {
			test.Errorf("the API has no stateReason %q", failure)
		}
	}
}
