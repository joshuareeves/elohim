package agentprotocol

import (
	"context"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"elohim/internal/shared/agenthandshake"
	"elohim/sdk"
)

// MaximumMessageBytes is the largest encoded message accepted in any RPC,
// except those the limits below name. The largest legitimate ones, a
// certificate or a certificate signing request, are a few kilobytes.
const MaximumMessageBytes = 64 * 1024

// MaximumHubMessageBytes is the largest encoded message the agent accepts
// from the hub, in any RPC. Only a SetModulesRequest comes near it: up to
// MaximumModulesPerSet configs of sdk.MaximumConfigSize each. The agent can
// afford one limit for every RPC because the hub has proven its pinned key
// before it sends any message; the hub still holds every other request it
// sends to MaximumMessageBytes.
const MaximumHubMessageBytes = 1024 * 1024

// The limits on the messages of the module RPCs that the hub receives.
const (
	// MaximumModuleDescriptionBytes is the largest encoded
	// ModuleDescription, one message of a DescribeModules answer: a Describe
	// answer of sdk.MaximumDescriptionSize, and 4 KiB for the availability's
	// reason and the framing of 64 capabilities and 64 event names. Like
	// MaximumMetricBatchBytes it doesn't bound what a message takes decoded:
	// one full of empty capabilities takes about 20 MiB, until the hub has
	// counted them. So the modules come one to a message, each checked before
	// the next is read.
	MaximumModuleDescriptionBytes = sdk.MaximumDescriptionSize + 4*1024
	// MaximumCapabilityResponseBytes is the largest encoded
	// ExecuteCapabilityResponse: a result of sdk.MaximumOutputSize and the
	// few bytes of its framing and failure code.
	MaximumCapabilityResponseBytes = sdk.MaximumOutputSize + 16
	// MaximumModuleEventBytes is the largest encoded ModuleEvent. A real one,
	// a module ID, an event name and a summary at their limits, is under
	// 400 bytes.
	MaximumModuleEventBytes = 4 * 1024
)

// The limits on how many modules the module RPCs carry, which both sides
// keep to.
const (
	// MaximumModulesPerSet is how many modules a SetModulesRequest may
	// enable. The agent refuses a larger set.
	MaximumModulesPerSet = 16
	// MaximumReportedModules is how many modules a DescribeModules stream,
	// a SetModulesResponse or a heartbeat's module statuses may hold. The hub
	// refuses an answer with more.
	MaximumReportedModules = 16
)

// MaximumMetricBatchBytes is the largest encoded MetricBatch the agent sends
// and the hub accepts, the same on both sides so that the agent never sends
// one the hub can't read. A typical batch of MaximumSamplesPerBatch samples
// is about a sixth of it, but one with the longest names and labels is
// several times over.
//
// Compare a batch's size (proto.Size) with it before sending, and split a
// batch that is over: gRPC also refuses to send one, but ends the stream
// when it does.
//
// It bounds what the hub reads, not the memory a batch takes decoded: the
// number of samples is only known after decoding, so a batch of empty samples
// can take far more (tens of megabytes) until the hub rejects it for holding
// more than MaximumSamplesPerBatch.
const MaximumMetricBatchBytes = 1024 * 1024

// flowControlWindowBytes is how much of a stream, and of a connection, an
// agent may send before the hub has read it: gRPC's smallest window. It
// doesn't limit a message, for which gRPC makes room once the hub reads it.
const flowControlWindowBytes = 64 * 1024

// Limits on a ConnectionReport's fields, which the hub enforces on every
// report and the agent keeps to when composing one.
const (
	// MaximumReportStringBytes is the longest any string field of a
	// ConnectionReport may be, in bytes of UTF-8, except the hostname.
	MaximumReportStringBytes = 256
	// MaximumReportHostnameBytes is the longest ConnectionReport.hostname
	// may be: the longest DNS name.
	MaximumReportHostnameBytes = 253
	// MaximumReportTokenBytes is the longest ConnectionReport.os and
	// ConnectionReport.architecture may be. Go's longest GOOS and GOARCH
	// values are well under it.
	MaximumReportTokenBytes = 32
	// MinimumReportCPUCoreCount is the smallest ConnectionReport.cpu_core_count
	// other than 0, which means unknown.
	MinimumReportCPUCoreCount = 1
	// MaximumReportCPUCoreCount is the largest ConnectionReport.cpu_core_count.
	MaximumReportCPUCoreCount = 4096
)

// messageLimits are the largest messages the hub accepts and sends in one
// RPC.
type messageLimits struct {
	receiveBytes, sendBytes int
}

// hubLimits are the hub's limits per RPC (by full method name). An RPC
// missing here can't be called through HubDialOptions, so adding an RPC
// forces a decision about its limits.
var hubLimits = map[string]messageLimits{
	agenthandshake.VersionHandshake_GetProtocolVersion_FullMethodName: {MaximumMessageBytes, MaximumMessageBytes},

	Agent_BeginEnrollment_FullMethodName:     {MaximumMessageBytes, MaximumMessageBytes},
	Agent_CompleteEnrollment_FullMethodName:  {MaximumMessageBytes, MaximumMessageBytes},
	Agent_BeginRenewal_FullMethodName:        {MaximumMessageBytes, MaximumMessageBytes},
	Agent_CompleteRenewal_FullMethodName:     {MaximumMessageBytes, MaximumMessageBytes},
	Agent_GetConnectionReport_FullMethodName: {MaximumMessageBytes, MaximumMessageBytes},
	Agent_Heartbeat_FullMethodName:           {MaximumMessageBytes, MaximumMessageBytes},
	Agent_StreamMetrics_FullMethodName:       {MaximumMetricBatchBytes, MaximumMessageBytes},
	Agent_StartUpdate_FullMethodName:         {MaximumMessageBytes, MaximumMessageBytes},
	Agent_DescribeModules_FullMethodName:     {MaximumModuleDescriptionBytes, MaximumMessageBytes},
	Agent_SetModules_FullMethodName:          {MaximumMessageBytes, MaximumHubMessageBytes},
	Agent_ExecuteCapability_FullMethodName:   {MaximumCapabilityResponseBytes, MaximumMessageBytes},
	Agent_StreamModuleEvents_FullMethodName:  {MaximumModuleEventBytes, MaximumMessageBytes},
}

// HubDialOptions returns the options that must be passed to every
// grpc.NewClient for a hub connection to an agent. They cap what an agent's
// untrusted data can make the hub read:
//
//   - per RPC, the size of each response message the hub accepts and of each
//     request message it sends: MaximumMetricBatchBytes for a batch from
//     StreamMetrics, MaximumModuleDescriptionBytes for a module from
//     DescribeModules, MaximumCapabilityResponseBytes for
//     ExecuteCapability's answer, MaximumModuleEventBytes for an event from
//     StreamModuleEvents, MaximumHubMessageBytes for a SetModules request, and
//     MaximumMessageBytes for everything else. A response over the limit
//     fails the call with codes.ResourceExhausted before it is decoded. The
//     limits can't be raised by call options passed at the call site;
//   - per response, the headers and the trailers, at MaximumMessageBytes
//     each. A failed RPC's status text and details arrive in the trailers,
//     outside the per-RPC limit; one over the limit fails the call and its
//     text is dropped;
//   - per stream, what waits unread, at 64 KiB. Without a fixed window gRPC
//     lets it grow to 16 MiB for a peer that has been sending fast.
//
// Calling a method that has no limit fails with codes.Internal and sends
// nothing.
func HubDialOptions() []grpc.DialOption {
	return []grpc.DialOption{
		grpc.WithMaxHeaderListSize(MaximumMessageBytes),
		grpc.WithStaticStreamWindowSize(flowControlWindowBytes),
		grpc.WithStaticConnWindowSize(flowControlWindowBytes),
		grpc.WithChainUnaryInterceptor(limitUnaryCall),
		grpc.WithChainStreamInterceptor(limitStream),
	}
}

// AgentServerOptions returns the options that must be passed to every
// grpc.NewServer on an agent. They cap any message the agent accepts at
// MaximumHubMessageBytes: a request over the limit fails with
// codes.ResourceExhausted before it is decoded, and its handler never runs.
//
// They cap any message the agent sends at MaximumMetricBatchBytes. Only a
// MetricBatch may be that large, but a gRPC server has one send limit for
// all its methods; the hub's limits (HubDialOptions) hold every other
// response to its own.
func AgentServerOptions() []grpc.ServerOption {
	return []grpc.ServerOption{
		grpc.MaxRecvMsgSize(MaximumHubMessageBytes),
		grpc.MaxSendMsgSize(MaximumMetricBatchBytes),
	}
}

// limitCallOptions returns callOptions followed by the size limits for
// method. gRPC applies call options in order, so the limits win over any
// the caller passed.
func limitCallOptions(method string, callOptions []grpc.CallOption) ([]grpc.CallOption, error) {
	limits, found := hubLimits[method]
	if !found {
		return nil, status.Errorf(codes.Internal, "agentprotocol: no message size limit for %s", method)
	}
	limited := make([]grpc.CallOption, 0, len(callOptions)+2)
	limited = append(limited, callOptions...)
	limited = append(limited,
		grpc.MaxCallRecvMsgSize(limits.receiveBytes),
		grpc.MaxCallSendMsgSize(limits.sendBytes),
	)
	return limited, nil
}

// limitUnaryCall is the grpc.UnaryClientInterceptor that applies the size
// limits to a unary call.
func limitUnaryCall(
	ctx context.Context,
	method string,
	request, reply any,
	connection *grpc.ClientConn,
	invoker grpc.UnaryInvoker,
	callOptions ...grpc.CallOption,
) error {
	limited, limitError := limitCallOptions(method, callOptions)
	if limitError != nil {
		return limitError
	}
	return invoker(ctx, method, request, reply, connection, limited...)
}

// limitStream is the grpc.StreamClientInterceptor that applies the size
// limits to every message of a streaming call.
func limitStream(
	ctx context.Context,
	description *grpc.StreamDesc,
	connection *grpc.ClientConn,
	method string,
	streamer grpc.Streamer,
	callOptions ...grpc.CallOption,
) (grpc.ClientStream, error) {
	limited, limitError := limitCallOptions(method, callOptions)
	if limitError != nil {
		return nil, limitError
	}
	return streamer(ctx, description, connection, method, limited...)
}
