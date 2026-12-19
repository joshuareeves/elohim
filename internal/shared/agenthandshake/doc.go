// Package agenthandshake is the version handshake between the hub and an
// agent (ARCHITECTURE.md §7, spec m1/agent-update): the gRPC service
// generated from api/proto/elohim/agent/handshake (the *.pb.go files, written
// by task generate), which tells the hub the major version of the agent
// protocol the agent speaks.
//
// It is a package of its own because it belongs to no version of the
// protocol: every version's package (agentprotocol is version 1) is used
// beside this one. The options that package agentprotocol gives for an
// agent-facing connection cover the calls made with this one too.
package agenthandshake
