package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"time"

	"github.com/hashicorp/go-hclog"
	goplugin "github.com/hashicorp/go-plugin"
	"github.com/hashicorp/go-plugin/runner"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"elohim/sdk"
	"elohim/sdk/internal/moduleprotocol"
)

// ErrVersionMismatch is Start's error for a module that speaks no version of
// the module protocol this SDK does (ProtocolVersion). Such a module can
// never work with this agent, so starting it again is pointless. The error's
// text names both sides' versions and the module.
var ErrVersionMismatch = errors.New("the module speaks no module protocol version this agent supports")

// ErrProcessNotStarted is Start's error when the module's process couldn't
// be started at all: no such program, one the system refuses to run, or no
// socket folder, or one in which Start can't make its own. Any other failure of
// Start came after the process had started, in the handshake.
var ErrProcessNotStarted = errors.New("the module's process couldn't be started")

// defaultStartTimeout is the longest Start waits for a module's handshake:
// go-plugin's own default.
const defaultStartTimeout = time.Minute

// killTimeout is how long Kill lets go-plugin end a module before it ends
// the process itself. go-plugin first asks the module to stop, with no
// deadline, so a module that never answers would hold Kill for good; its own
// wait for the process to exit after that is 2 seconds.
const killTimeout = 5 * time.Second

// Options says which module program Start runs, and where.
type Options struct {
	// ModuleID names the module in Start's errors and in log lines.
	ModuleID string
	// Program is the path of the module's executable.
	Program string
	// Arguments are the program's command-line arguments, without its name.
	Arguments []string
	// SocketFolder is an existing folder that only the agent can write to.
	// Start makes a folder in it for the module's Unix socket, which Kill
	// removes. Required everywhere, though Windows uses loopback TCP instead.
	SocketFolder string
	// Logger gets each line the module's process writes to its standard
	// error, as a field, cut to 1 KiB. Required.
	Logger *slog.Logger
}

// Client is a module running in a process of its own, which Start launched.
// It's the module's sdk.Module, safe for concurrent use as sdk.Module
// requires; Kill ends it.
//
// What crossing the process boundary adds to each call: an answer over the
// size limits gets sdk.ErrTooLarge, as does a config or input over its
// limit. Of the module's errors, context.DeadlineExceeded,
// context.Canceled, sdk.ErrTooLarge and sdk.ErrUnknownCapability arrive as
// themselves, for errors.Is; any other, and a failed connection (such as a
// process that has exited), arrives as an error of its text only, cut to
// 1 KiB. Answers are otherwise the module's, unchecked, and an empty list in
// one arrives as nil.
type Client struct {
	pluginClient *goplugin.Client
	process      *moduleProcess
	module       moduleprotocol.ModuleClient
}

var _ sdk.Module = (*Client)(nil)

// Start launches options.Program as a module through go-plugin's handshake,
// with the protocol version negotiated, and returns its client once the
// module listens. It gives the process no environment of the agent's, only
// go-plugin's variables, since the agent's may hold its secrets. It waits
// for the handshake for at most a minute, and until ctx ends: then it ends
// the process and returns ctx's error. It makes no call to the module. Call
// Kill when done with the module, also after a call fails. On Linux the
// process is also ended if the agent's ends without Kill.
//
// A module that speaks no protocol version this SDK does gets an error that
// wraps ErrVersionMismatch, and one whose process couldn't be started an
// error that wraps ErrProcessNotStarted. Any other failure (a process that
// exits or writes something other than a handshake) is an error whose text
// may quote the module, cut to 1 KiB.
func Start(ctx context.Context, options Options) (*Client, error) {
	if options.SocketFolder == "" {
		return nil, fmt.Errorf("starting module %q: %w: no socket folder given", options.ModuleID, ErrProcessNotStarted)
	}
	if ctxError := ctx.Err(); ctxError != nil {
		return nil, fmt.Errorf("starting module %q: %w", options.ModuleID, ctxError)
	}
	// The process outlives ctx, which bounds only the start: Kill ends it.
	//nolint:gosec // G204: the program and its arguments are the agent's own choice, run without a shell.
	command := exec.CommandContext(context.WithoutCancel(ctx), options.Program, options.Arguments...)
	endWithTheAgent(command)
	process := newModuleProcess(command)
	pluginClient := goplugin.NewClient(&goplugin.ClientConfig{
		HandshakeConfig:  handshake,
		VersionedPlugins: map[int]goplugin.PluginSet{ProtocolVersion: {pluginName: &modulePlugin{}}},
		RunnerFunc: func(_ hclog.Logger, prepared *exec.Cmd, _ string) (runner.Runner, error) {
			// prepared holds only the environment go-plugin gives the
			// module: SkipHostEnv leaves out the agent's own.
			command.Env = prepared.Env
			return process, process.connectPipes()
		},
		SkipHostEnv:      true,
		AutoMTLS:         true,
		AllowedProtocols: []goplugin.Protocol{goplugin.ProtocolGRPC},
		UnixSocketConfig: &goplugin.UnixSocketConfig{TempDir: options.SocketFolder},
		StartTimeout:     defaultStartTimeout,
		GRPCDialOptions: []grpc.DialOption{
			grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(maximumResponseSize)),
			grpc.WithMaxHeaderListSize(maximumHeaderListSize),
			grpc.WithChainStreamInterceptor(refuseBrokerStream),
		},
		// go-plugin's own log is off: its messages quote the module's
		// output in their text. The module's standard error is logged
		// line by line, as a field.
		Logger: hclog.NewNullLogger(),
		Stderr: newStandardErrorLog(options.Logger, options.ModuleID, time.Now),
	})
	// go-plugin waits for the handshake holding a lock its Kill needs, so an
	// ended ctx ends that wait by ending the process.
	stopWatching := context.AfterFunc(ctx, process.abort)
	protocol, connectError := pluginClient.Client()
	if !stopWatching() {
		pluginClient.Kill()
		return nil, fmt.Errorf("starting module %q: %w", options.ModuleID, ctx.Err())
	}
	if connectError != nil {
		pluginClient.Kill()
		if version, named := process.protocolVersion(); named && version != ProtocolVersion {
			return nil, fmt.Errorf("module %q: %w: %s", options.ModuleID, ErrVersionMismatch, boundedText(connectError.Error()))
		}
		if !process.hasStarted() {
			return nil, fmt.Errorf("starting module %q: %w: %w", options.ModuleID, ErrProcessNotStarted, boundedError(connectError))
		}
		return nil, fmt.Errorf("starting module %q: %w", options.ModuleID, boundedError(connectError))
	}
	dispensed, dispenseError := protocol.Dispense(pluginName)
	if dispenseError != nil {
		pluginClient.Kill()
		return nil, fmt.Errorf("starting module %q: %w", options.ModuleID, dispenseError)
	}
	return &Client{pluginClient: pluginClient, process: process, module: dispensed.(moduleprotocol.ModuleClient)}, nil // modulePlugin.GRPCClient's type
}

// brokerStreamMethod is the stream of go-plugin's broker, which go-plugin's
// client opens by itself and the agent refuses: it never uses the broker,
// through which a module could have the agent keep a goroutine and a map
// entry for every connection it offers. The other stream go-plugin opens,
// stdio, stays: it drains what a module writes to os.Stdout and os.Stderr
// after Serve, without which those writes would block once a pipe is full.
// Its messages are bounded like every other (maximumResponseSize) and
// discarded.
const brokerStreamMethod = "/plugin.GRPCBroker/StartStream"

// refuseBrokerStream fails the opening of the broker's stream with
// UNIMPLEMENTED, which go-plugin takes for a module without a broker, and
// opens any other stream.
func refuseBrokerStream(
	ctx context.Context, description *grpc.StreamDesc, connection *grpc.ClientConn, method string, streamer grpc.Streamer, options ...grpc.CallOption,
) (grpc.ClientStream, error) {
	if method == brokerStreamMethod {
		return nil, status.Error(codes.Unimplemented, "the agent doesn't use go-plugin's broker")
	}
	return streamer(ctx, description, connection, method, options...)
}

// Kill ends the module's process: it asks the module to stop, ends the
// process after 2 seconds if it hasn't, or after 5 if the module doesn't
// answer the request, and returns once it has exited, its socket folder
// removed. Calls in flight fail. Safe to call more than once.
//
// A process the module started itself isn't ended: a known limit. If it
// holds the module's output open, Kill stops reading that a second after the
// module's process has ended, and returns.
func (client *Client) Kill() {
	forcedKill := time.AfterFunc(killTimeout, client.process.abort)
	defer forcedKill.Stop()
	client.pluginClient.Kill()
}

// Command is the module's process, started. Read it only: go-plugin waits for
// it, and Kill ends it.
func (client *Client) Command() *exec.Cmd {
	return client.process.command
}

// Exited is closed once the module's process has ended, whether it exited by
// itself or Kill ended it, and whatever processes it left behind. A caller
// whose call or event stream failed can wait on it, for a while, to tell a
// process that ended from a module that failed.
func (client *Client) Exited() <-chan struct{} {
	return client.process.exited
}

// Describe calls the module's Describe. The answer is unchecked apart from
// its size (see Client): check it with sdk/schema CheckDescription.
func (client *Client) Describe(ctx context.Context) (sdk.Description, error) {
	answer, callError := client.module.Describe(ctx, &moduleprotocol.DescribeRequest{})
	if callError != nil {
		return sdk.Description{}, errorOf(callError)
	}
	// None stays nil, as a module in process would most likely give it.
	var capabilities []sdk.Capability
	if len(answer.GetCapabilities()) > 0 {
		capabilities = make([]sdk.Capability, 0, len(answer.GetCapabilities()))
	}
	for _, capability := range answer.GetCapabilities() {
		capabilities = append(capabilities, sdk.Capability{
			Name:         capability.GetName(),
			InputSchema:  capability.GetInputSchema(),
			OutputSchema: capability.GetOutputSchema(),
			ReadOnly:     capability.GetReadOnly(),
		})
	}
	return sdk.Description{
		ID:           answer.GetId(),
		Title:        answer.GetTitle(),
		Version:      answer.GetVersion(),
		ConfigSchema: answer.GetConfigSchema(),
		Capabilities: capabilities,
		Events:       answer.GetEventNames(),
		Panels:       answer.GetPanels(),
	}, nil
}

// Detect calls the module's Detect. The answer is unchecked (see Client):
// Reason is any text the module sent.
func (client *Client) Detect(ctx context.Context) (sdk.Availability, error) {
	answer, callError := client.module.Detect(ctx, &moduleprotocol.DetectRequest{})
	if callError != nil {
		return sdk.Availability{}, errorOf(callError)
	}
	return sdk.Availability{Available: answer.GetAvailable(), Reason: answer.GetReason()}, nil
}

// Configure calls the module's Configure. A config over
// sdk.MaximumConfigSize gets sdk.ErrTooLarge; other errors as Client says.
func (client *Client) Configure(ctx context.Context, config json.RawMessage) error {
	_, callError := client.module.Configure(ctx, &moduleprotocol.ConfigureRequest{Config: config})
	return errorOf(callError)
}

// Collect calls the module's Collect. The samples are unchecked (see
// Client); none is nil.
func (client *Client) Collect(ctx context.Context) ([]sdk.Sample, error) {
	answer, callError := client.module.Collect(ctx, &moduleprotocol.CollectRequest{})
	if callError != nil {
		return nil, errorOf(callError)
	}
	// None stays nil, as a module in process would most likely give it.
	var samples []sdk.Sample
	if len(answer.GetSamples()) > 0 {
		samples = make([]sdk.Sample, 0, len(answer.GetSamples()))
	}
	for _, sample := range answer.GetSamples() {
		samples = append(samples, sdk.Sample{Name: sample.GetName(), Labels: sample.GetLabels(), Value: sample.GetValue()})
	}
	return samples, nil
}

// Execute calls the module's Execute. An input over sdk.MaximumInputSize, or
// an output over sdk.MaximumOutputSize, gets sdk.ErrTooLarge; the output is
// otherwise the module's, unchecked against its schema.
func (client *Client) Execute(ctx context.Context, capability string, input json.RawMessage) (json.RawMessage, error) {
	answer, callError := client.module.Execute(ctx, &moduleprotocol.ExecuteRequest{Capability: capability, Input: input})
	if callError != nil {
		return nil, errorOf(callError)
	}
	if len(answer.GetOutput()) > sdk.MaximumOutputSize {
		return nil, fmt.Errorf("the output is %d bytes: %w", len(answer.GetOutput()), sdk.ErrTooLarge)
	}
	return answer.GetOutput(), nil
}

// Events opens the module's event stream and calls emit with each event, in
// order, from this goroutine. It returns nil when ctx is cancelled or the
// module's Events returns nil, and an error when the module's Events fails
// or the stream breaks, such as when the process exits. The events are the
// module's, unchecked.
func (client *Client) Events(ctx context.Context, emit func(sdk.Event)) error {
	stream, openError := client.module.StreamEvents(ctx, &moduleprotocol.StreamEventsRequest{})
	if openError != nil {
		return errorOf(openError)
	}
	for {
		event, receiveError := stream.Recv()
		if errors.Is(receiveError, io.EOF) {
			return nil
		}
		if receiveError != nil {
			if ctx.Err() != nil {
				return nil
			}
			return errorOf(receiveError)
		}
		emit(sdk.Event{Name: event.GetName(), Summary: event.GetSummary()})
	}
}

// boundedError returns failure as it is if its text is within
// maximumErrorTextSize, and otherwise an error of its text cut to that.
func boundedError(failure error) error {
	if text := failure.Error(); len(text) > maximumErrorTextSize {
		return errors.New(boundedText(text))
	}
	return failure
}
