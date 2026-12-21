// Package plugin runs a module in a process of its own (ARCHITECTURE.md §8,
// spec m1/module-sdk): the module protocol (api/proto/elohim/module/v1) over
// hashicorp/go-plugin, both ways. A module's program calls Serve with the
// module's constructor; the agent calls Start, which launches that program
// and returns a Client, an sdk.Module whose every call crosses to the
// module's process. Neither side can tell the module from one that runs in
// the agent's process, apart from what a process boundary adds: the size
// limits are applied on receipt, and errors other than the ones the protocol
// names arrive as text.
//
// The connection is a Unix socket in a folder the agent gives, or loopback
// TCP on Windows, with go-plugin's mutual TLS on every platform: only the
// agent that started a module can talk to it. go-plugin's TLS 1.2 floor
// applies here; security.md's TLS 1.3 rule is for hub ↔ agent connections.
package plugin

import (
	"context"

	goplugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"

	"elohim/sdk"
	"elohim/sdk/internal/moduleprotocol"
)

// ProtocolVersion is the module protocol's version this SDK speaks: the
// major version of api/proto/elohim/module/v1, which go-plugin's handshake
// negotiates when a module starts. A module and an agent work together if
// they share one version, whatever their builds.
const ProtocolVersion = 1

// The magic cookie go-plugin's handshake checks: the agent puts it in a
// module process's environment, and Serve refuses to run without it. It isn't
// a secret or a security measure, only a check against starting a module's
// program by hand, which then says it's a plugin and exits.
const (
	CookieKey   = "ELOHIM_MODULE_PLUGIN"
	CookieValue = "elohim-module"
)

// pluginName is the one plugin each module process serves, in go-plugin's
// terms.
const pluginName = "module"

// framingAllowance is what the Protobuf encoding adds to the payloads of one
// message: a few bytes per field, so 16 KiB covers even a Describe answer of
// 64 capabilities and 64 event names. The size limits themselves are checked
// on the fields.
const framingAllowance = 16 << 10

// The largest message each side receives. gRPC refuses a larger one with
// RESOURCE_EXHAUSTED, which both sides read as sdk.ErrTooLarge.
const (
	// maximumRequestSize bounds what a module receives: a config or an
	// Execute input.
	maximumRequestSize = max(sdk.MaximumConfigSize, sdk.MaximumInputSize+sdk.MaximumNameSize) + framingAllowance
	// maximumResponseSize bounds what the agent receives: a Describe answer
	// or an Execute output, the largest of a module's answers. A Collect
	// answer or an event must fit in it too.
	maximumResponseSize = max(sdk.MaximumDescriptionSize, sdk.MaximumOutputSize) + framingAllowance
	// maximumHeaderListSize bounds the headers of an answer the agent
	// receives, the status's text among them: maximumErrorTextSize bytes,
	// up to 3 times that once percent-encoded, and 4 KiB for the rest.
	maximumHeaderListSize = 3*maximumErrorTextSize + 4<<10
)

// handshake is go-plugin's handshake for every module. The protocol version
// is in the version sets, which negotiate it.
var handshake = goplugin.HandshakeConfig{MagicCookieKey: CookieKey, MagicCookieValue: CookieValue}

// modulePlugin is the module protocol as a go-plugin plugin: in a module's
// process it serves the module constructor makes, and in the agent it makes
// the client.
type modulePlugin struct {
	// go-plugin's older net/rpc transport is never offered.
	goplugin.NetRPCUnsupportedPlugin
	// constructor is the module served; nil in the agent.
	constructor sdk.Constructor
}

// GRPCServer serves a new instance of the module on server. go-plugin calls
// it once, as the module's process starts.
func (plugin *modulePlugin) GRPCServer(_ *goplugin.GRPCBroker, server *grpc.Server) error {
	moduleprotocol.RegisterModuleServer(server, &moduleServer{module: plugin.constructor()})
	return nil
}

// GRPCClient returns the module protocol's client on connection, once the
// handshake is done.
func (plugin *modulePlugin) GRPCClient(_ context.Context, _ *goplugin.GRPCBroker, connection *grpc.ClientConn) (any, error) {
	return moduleprotocol.NewModuleClient(connection), nil
}
