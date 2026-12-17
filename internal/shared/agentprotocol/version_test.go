package agentprotocol_test

import (
	"fmt"
	"testing"

	"elohim/internal/shared/agentprotocol"
	"elohim/internal/shared/version"
)

// The protocol's major version is version.AgentProtocolMajor: the service
// name, which carries the proto package's version, can't disagree with what
// the release manifest records.
func TestServiceNameCarriesTheAgentProtocolMajor(test *testing.T) {
	want := fmt.Sprintf("elohim.agent.v%d.Agent", version.AgentProtocolMajor)
	if name := agentprotocol.Agent_ServiceDesc.ServiceName; name != want {
		test.Errorf("service name = %s, want %s", name, want)
	}
}
