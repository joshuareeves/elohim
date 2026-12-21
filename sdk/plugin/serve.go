package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/hashicorp/go-hclog"
	goplugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"

	"elohim/sdk"
	"elohim/sdk/internal/moduleprotocol"
)

// Serve runs a new instance of constructor's module for the agent that
// started this process, and returns when the agent ends the connection. Call
// it from the module program's main, and write nothing to standard output
// before it: the handshake is the first line there. From then on, whatever
// the process writes to os.Stdout or os.Stderr goes to the agent over
// go-plugin's stdio stream, which the agent discards. Logs go to the
// standard error the process started with (keep the *os.File from before
// Serve, as log and slog's default do), whose lines the agent logs.
//
// Run by hand, without the agent's magic cookie (CookieKey), it says it's a
// plugin and exits the process with status 1. It does the same when the
// cookie comes without the agent's certificate, since go-plugin would then
// serve without mutual TLS, open to any local user.
func Serve(constructor sdk.Constructor) {
	if os.Getenv(CookieKey) == CookieValue && os.Getenv(clientCertificateVariable) == "" {
		// Nothing can be done about a failed write to standard error.
		_, _ = fmt.Fprintln(os.Stderr, "This module was started without the agent's certificate, so it would serve without mutual TLS. It doesn't.")
		os.Exit(1)
	}
	goplugin.Serve(&goplugin.ServeConfig{
		HandshakeConfig:  handshake,
		VersionedPlugins: map[int]goplugin.PluginSet{ProtocolVersion: {pluginName: &modulePlugin{constructor: constructor}}},
		GRPCServer: func(options []grpc.ServerOption) *grpc.Server {
			return grpc.NewServer(append(options, grpc.MaxRecvMsgSize(maximumRequestSize))...)
		},
		// go-plugin's own messages, such as why it can't listen on the
		// socket, as JSON lines on standard error for the agent's log.
		Logger: hclog.New(&hclog.LoggerOptions{Output: os.Stderr, Level: hclog.Warn, JSONFormat: true}),
	})
}

// clientCertificateVariable is where go-plugin's AutoMTLS gives a module the
// agent's certificate.
const clientCertificateVariable = "PLUGIN_CLIENT_CERT"

// moduleServer serves one module instance over the module protocol, in the
// module's process. gRPC calls it concurrently, as sdk.Module allows. Each
// method passes the request on and the answer back as they are, apart from
// what the protocol adds: a config or input over its limit is refused before
// the module sees it, and errors become statuses (statusOf), their text cut
// to 1 KiB. What it answers is checked by the agent, not here.
type moduleServer struct {
	moduleprotocol.UnimplementedModuleServer
	module sdk.Module
}

// Describe serves sdk.Module's Describe, unchecked: the agent checks it.
func (server *moduleServer) Describe(ctx context.Context, _ *moduleprotocol.DescribeRequest) (*moduleprotocol.DescribeResponse, error) {
	description, describeError := server.module.Describe(ctx)
	if describeError != nil {
		return nil, statusOf(describeError)
	}
	capabilities := make([]*moduleprotocol.Capability, 0, len(description.Capabilities))
	for _, capability := range description.Capabilities {
		capabilities = append(capabilities, &moduleprotocol.Capability{
			Name:         capability.Name,
			InputSchema:  capability.InputSchema,
			OutputSchema: capability.OutputSchema,
			ReadOnly:     capability.ReadOnly,
		})
	}
	return &moduleprotocol.DescribeResponse{
		Id:           description.ID,
		Title:        description.Title,
		Version:      description.Version,
		ConfigSchema: description.ConfigSchema,
		Capabilities: capabilities,
		EventNames:   description.Events,
		Panels:       description.Panels,
	}, nil
}

// Detect serves sdk.Module's Detect, unchecked.
func (server *moduleServer) Detect(ctx context.Context, _ *moduleprotocol.DetectRequest) (*moduleprotocol.DetectResponse, error) {
	availability, detectError := server.module.Detect(ctx)
	if detectError != nil {
		return nil, statusOf(detectError)
	}
	return &moduleprotocol.DetectResponse{Available: availability.Available, Reason: availability.Reason}, nil
}

// Configure serves sdk.Module's Configure, refusing a config over
// sdk.MaximumConfigSize as the agent does in process.
func (server *moduleServer) Configure(ctx context.Context, request *moduleprotocol.ConfigureRequest) (*moduleprotocol.ConfigureResponse, error) {
	if len(request.GetConfig()) > sdk.MaximumConfigSize {
		return nil, statusOf(fmt.Errorf("the config is %d bytes: %w", len(request.GetConfig()), sdk.ErrTooLarge))
	}
	if configureError := server.module.Configure(ctx, json.RawMessage(request.GetConfig())); configureError != nil {
		return nil, statusOf(configureError)
	}
	return &moduleprotocol.ConfigureResponse{}, nil
}

// Collect serves sdk.Module's Collect, unchecked: the agent checks the
// samples.
func (server *moduleServer) Collect(ctx context.Context, _ *moduleprotocol.CollectRequest) (*moduleprotocol.CollectResponse, error) {
	samples, collectError := server.module.Collect(ctx)
	if collectError != nil {
		return nil, statusOf(collectError)
	}
	answer := &moduleprotocol.CollectResponse{Samples: make([]*moduleprotocol.Sample, 0, len(samples))}
	for _, sample := range samples {
		answer.Samples = append(answer.Samples, &moduleprotocol.Sample{Name: sample.Name, Labels: sample.Labels, Value: sample.Value})
	}
	return answer, nil
}

// Execute serves sdk.Module's Execute, refusing an input over
// sdk.MaximumInputSize as the agent does in process.
func (server *moduleServer) Execute(ctx context.Context, request *moduleprotocol.ExecuteRequest) (*moduleprotocol.ExecuteResponse, error) {
	if len(request.GetInput()) > sdk.MaximumInputSize {
		return nil, statusOf(fmt.Errorf("the input is %d bytes: %w", len(request.GetInput()), sdk.ErrTooLarge))
	}
	output, executeError := server.module.Execute(ctx, request.GetCapability(), json.RawMessage(request.GetInput()))
	if executeError != nil {
		return nil, statusOf(executeError)
	}
	return &moduleprotocol.ExecuteResponse{Output: output}, nil
}

// StreamEvents serves sdk.Module's Events: it runs Events until the agent
// ends the stream or Events returns, and sends each event the module emits.
// emit waits while an event is being sent, and does nothing once the stream
// has ended.
func (server *moduleServer) StreamEvents(_ *moduleprotocol.StreamEventsRequest, stream grpc.ServerStreamingServer[moduleprotocol.Event]) error {
	eventsContext, stopEvents := context.WithCancel(stream.Context())
	defer stopEvents()
	// One goroutine sends, this one: a gRPC stream isn't safe for concurrent
	// sends, and emit may be called from any of the module's goroutines.
	emitted := make(chan sdk.Event)
	emit := func(event sdk.Event) {
		select {
		case emitted <- event:
		case <-eventsContext.Done():
		}
	}
	eventsEnded := make(chan error, 1)
	go func() { eventsEnded <- server.module.Events(eventsContext, emit) }()
	for {
		select {
		case event := <-emitted:
			if sendError := stream.Send(&moduleprotocol.Event{Name: event.Name, Summary: event.Summary}); sendError != nil {
				// The stream has broken, so the agent learns nothing more,
				// whatever this returns: only the module's own work is left
				// to end.
				stopEvents()
				return errors.Join(sendError, <-eventsEnded)
			}
		case eventsError := <-eventsEnded:
			return statusOf(eventsError)
		}
	}
}
