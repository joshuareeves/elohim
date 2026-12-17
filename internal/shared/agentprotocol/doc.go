// Package agentprotocol is the hub ↔ agent protocol (ARCHITECTURE.md §7,
// spec m1/agent-enrollment): the gRPC service generated from
// api/proto/elohim/agent/v1 (the *.pb.go files, written by task generate),
// the TLS policy both sides must use (§9.6), and the size limits on what
// travels over the connection.
//
// The hub is the gRPC client and the agent the server. Every agent-facing
// tls.Config comes from HubTLSConfig or AgentTLSConfig, so none can leave
// out the TLS policy. The size limits are options the caller must pass:
// HubDialOptions to every agent-facing grpc.NewClient, and
// AgentServerOptions to every agent-facing grpc.NewServer.
package agentprotocol
