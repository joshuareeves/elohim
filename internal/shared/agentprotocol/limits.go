package agentprotocol

import (
	"context"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// MaximumMessageBytes is the largest encoded message either side sends or
// accepts in any RPC of spec m1/agent-enrollment. The largest legitimate
// ones, a certificate or a certificate signing request, are a few kilobytes.
const MaximumMessageBytes = 64 * 1024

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

// hubReceiveLimitBytes is the largest response the hub accepts, per RPC
// (by full method name). An RPC missing here can't be called through
// HubDialOptions, so adding an RPC forces a decision about its limit.
var hubReceiveLimitBytes = map[string]int{
	Agent_BeginEnrollment_FullMethodName:     MaximumMessageBytes,
	Agent_CompleteEnrollment_FullMethodName:  MaximumMessageBytes,
	Agent_BeginRenewal_FullMethodName:        MaximumMessageBytes,
	Agent_CompleteRenewal_FullMethodName:     MaximumMessageBytes,
	Agent_GetConnectionReport_FullMethodName: MaximumMessageBytes,
	Agent_Heartbeat_FullMethodName:           MaximumMessageBytes,
}

// HubDialOptions returns the options that must be passed to every
// grpc.NewClient for a hub connection to an agent. They cap what an agent's
// untrusted data can make the hub read:
//
//   - per RPC, the size of the response the hub accepts and of the request
//     it sends. A response over the limit fails the call with
//     codes.ResourceExhausted before it is decoded. The limits can't be
//     raised by call options passed at the call site;
//   - per response, the headers and the trailers, at MaximumMessageBytes
//     each. A failed RPC's status text and details arrive in the trailers,
//     outside the per-RPC limit; one over the limit fails the call and its
//     text is dropped.
//
// Calling a method that has no limit fails with codes.Internal and sends
// nothing.
func HubDialOptions() []grpc.DialOption {
	return []grpc.DialOption{
		grpc.WithMaxHeaderListSize(MaximumMessageBytes),
		grpc.WithChainUnaryInterceptor(limitUnaryCall),
		grpc.WithChainStreamInterceptor(limitStream),
	}
}

// AgentServerOptions returns the options that must be passed to every
// grpc.NewServer on an agent. They cap the size of any request the agent accepts and any
// response it sends at MaximumMessageBytes. A request over the limit fails
// with codes.ResourceExhausted before it is decoded, and its handler never
// runs.
func AgentServerOptions() []grpc.ServerOption {
	return []grpc.ServerOption{
		grpc.MaxRecvMsgSize(MaximumMessageBytes),
		grpc.MaxSendMsgSize(MaximumMessageBytes),
	}
}

// limitCallOptions returns callOptions followed by the size limits for
// method. gRPC applies call options in order, so the limits win over any
// the caller passed.
func limitCallOptions(method string, callOptions []grpc.CallOption) ([]grpc.CallOption, error) {
	receiveLimitBytes, found := hubReceiveLimitBytes[method]
	if !found {
		return nil, status.Errorf(codes.Internal, "agentprotocol: no message size limit for %s", method)
	}
	limited := make([]grpc.CallOption, 0, len(callOptions)+2)
	limited = append(limited, callOptions...)
	limited = append(limited,
		grpc.MaxCallRecvMsgSize(receiveLimitBytes),
		grpc.MaxCallSendMsgSize(MaximumMessageBytes),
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
