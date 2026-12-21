package agentprotocol_test

import (
	"context"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"

	"elohim/internal/shared/agenthandshake"
	"elohim/internal/shared/agentprotocol"
	"elohim/sdk"
)

// overheadBytes is more than a message's encoding adds around one bytes
// field (a tag and a length), so a payload this much under the limit still
// fits.
const overheadBytes = 16

// Tests for specs m1/agent-enrollment and, where their comment says so,
// m1/metrics-collection; AC numbers refer to them.

// stubAgent serves the enrollment pair, Heartbeat and StreamMetrics.
// BeginEnrollment answers with a certificate signing request of responseBytes
// bytes, Heartbeat fails with a status text of statusTextBytes bytes (or
// succeeds when that is 0), and StreamMetrics sends batch, once, and ends
// when it has the hub's acknowledgement. All four count their calls.
// DescribeModules sends description and StreamModuleEvents event, once, when
// they aren't nil. Every other RPC is unimplemented.
type stubAgent struct {
	agentprotocol.UnimplementedAgentServer
	// description and event are set before the hub calls.
	description *agentprotocol.ModuleDescription
	event       *agentprotocol.ModuleEvent
	// batch is set before the stub serves.
	batch           *agentprotocol.MetricBatch
	responseBytes   atomic.Int64
	statusTextBytes atomic.Int64
	handlerCalls    atomic.Int32
}

func (agent *stubAgent) Heartbeat(context.Context, *agentprotocol.HeartbeatRequest) (*agentprotocol.HeartbeatResponse, error) {
	agent.handlerCalls.Add(1)
	if statusTextBytes := agent.statusTextBytes.Load(); statusTextBytes > 0 {
		return nil, status.Error(codes.FailedPrecondition, strings.Repeat("a", int(statusTextBytes)))
	}
	return &agentprotocol.HeartbeatResponse{}, nil
}

func (agent *stubAgent) BeginEnrollment(context.Context, *agentprotocol.BeginEnrollmentRequest) (*agentprotocol.BeginEnrollmentResponse, error) {
	agent.handlerCalls.Add(1)
	return &agentprotocol.BeginEnrollmentResponse{CertificateSigningRequest: make([]byte, agent.responseBytes.Load())}, nil
}

func (agent *stubAgent) CompleteEnrollment(context.Context, *agentprotocol.CompleteEnrollmentRequest) (*agentprotocol.CompleteEnrollmentResponse, error) {
	agent.handlerCalls.Add(1)
	return &agentprotocol.CompleteEnrollmentResponse{}, nil
}

func (agent *stubAgent) StreamMetrics(stream grpc.BidiStreamingServer[agentprotocol.BatchAcknowledgement, agentprotocol.MetricBatch]) error {
	agent.handlerCalls.Add(1)
	if sendError := stream.Send(agent.batch); sendError != nil {
		return sendError
	}
	acknowledgement, receiveError := stream.Recv()
	if receiveError != nil {
		return receiveError
	}
	if acknowledgement.GetBatchNumber() != agent.batch.GetBatchNumber() ||
		acknowledgement.GetResult() != agentprotocol.BatchResult_BATCH_RESULT_ACCEPTED {
		return status.Errorf(codes.InvalidArgument, "acknowledgement %v", acknowledgement)
	}
	return nil
}

func (agent *stubAgent) DescribeModules(
	request *agentprotocol.DescribeModulesRequest, stream grpc.ServerStreamingServer[agentprotocol.ModuleDescription],
) error {
	if agent.description == nil {
		return agent.UnimplementedAgentServer.DescribeModules(request, stream)
	}
	return stream.Send(agent.description)
}

func (agent *stubAgent) StreamModuleEvents(
	request *agentprotocol.StreamModuleEventsRequest, stream grpc.ServerStreamingServer[agentprotocol.ModuleEvent],
) error {
	if agent.event == nil {
		return agent.UnimplementedAgentServer.StreamModuleEvents(request, stream)
	}
	return stream.Send(agent.event)
}

// connectToStub serves stub over loopback with the agent's TLS policy and
// serverOptions, and returns a connection to it with the hub's TLS policy
// and dialOptions. Passing no options on a side leaves that side without
// this package's limits, to show the other side's limit working alone.
func connectToStub(test *testing.T, stub *stubAgent, serverOptions []grpc.ServerOption, dialOptions []grpc.DialOption) *grpc.ClientConn {
	test.Helper()
	listener, listenError := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if listenError != nil {
		test.Fatal(listenError)
	}
	agentCredentials := credentials.NewTLS(agentConfig(test, selfSignedCertificate(test, "agent"), acceptAnyPeer))
	server := grpc.NewServer(append([]grpc.ServerOption{grpc.Creds(agentCredentials)}, serverOptions...)...)
	agentprotocol.RegisterAgentServer(server, stub)
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	test.Cleanup(func() {
		server.Stop()
		if serveError := <-served; serveError != nil {
			test.Errorf("serving the stub agent: %v", serveError)
		}
	})

	hubCredentials := credentials.NewTLS(hubConfig(test, selfSignedCertificate(test, "hub"), acceptAnyPeer))
	connection, dialError := grpc.NewClient(listener.Addr().String(),
		append([]grpc.DialOption{grpc.WithTransportCredentials(hubCredentials)}, dialOptions...)...)
	if dialError != nil {
		test.Fatal(dialError)
	}
	test.Cleanup(func() {
		if closeError := connection.Close(); closeError != nil {
			test.Errorf("closing the hub connection: %v", closeError)
		}
	})
	return connection
}

func wantCode(test *testing.T, callError error, want codes.Code) {
	test.Helper()
	if status.Code(callError) != want {
		test.Fatalf("call error = %v, want code %v", callError, want)
	}
}

// AC-3, and m1/module-sdk (settled before tasks e and f: the agent's limit
// is 1 MiB): the agent refuses a request over the limit with
// ResourceExhausted and its handler never runs, even when the peer set no
// limit of its own. A request within the limit is handled.
func TestAgentRefusesOversizedRequestBeforeTheHandler(test *testing.T) {
	stub := &stubAgent{}
	unlimitedHub := agentprotocol.NewAgentClient(connectToStub(test, stub, agentprotocol.AgentServerOptions(), nil))

	_, callError := unlimitedHub.CompleteEnrollment(context.Background(),
		&agentprotocol.CompleteEnrollmentRequest{Certificate: make([]byte, agentprotocol.MaximumHubMessageBytes+1)})
	wantCode(test, callError, codes.ResourceExhausted)
	if calls := stub.handlerCalls.Load(); calls != 0 {
		test.Fatalf("the handler ran %d times for an oversized request", calls)
	}

	_, callError = unlimitedHub.CompleteEnrollment(context.Background(),
		&agentprotocol.CompleteEnrollmentRequest{Certificate: make([]byte, agentprotocol.MaximumHubMessageBytes-overheadBytes)})
	wantCode(test, callError, codes.OK)
	if calls := stub.handlerCalls.Load(); calls != 1 {
		test.Fatalf("the handler ran %d times for a request within the limit, want 1", calls)
	}
}

// AC-3: the hub refuses a response over the limit with ResourceExhausted,
// even when the agent set no limit of its own and the call site asks for a
// larger one. A response within the limit is delivered.
func TestHubRefusesOversizedResponse(test *testing.T) {
	stub := &stubAgent{}
	stub.responseBytes.Store(agentprotocol.MaximumMessageBytes + 1)
	hub := agentprotocol.NewAgentClient(connectToStub(test, stub, nil, agentprotocol.HubDialOptions()))

	response, callError := hub.BeginEnrollment(context.Background(), &agentprotocol.BeginEnrollmentRequest{},
		grpc.MaxCallRecvMsgSize(16*agentprotocol.MaximumMessageBytes))
	wantCode(test, callError, codes.ResourceExhausted)
	if response != nil {
		test.Fatal("an oversized response was delivered to the caller")
	}

	const fittingBytes = agentprotocol.MaximumMessageBytes - overheadBytes
	stub.responseBytes.Store(fittingBytes)
	response, callError = hub.BeginEnrollment(context.Background(), &agentprotocol.BeginEnrollmentRequest{})
	wantCode(test, callError, codes.OK)
	if len(response.GetCertificateSigningRequest()) != fittingBytes {
		test.Fatalf("got %d bytes, want %d", len(response.GetCertificateSigningRequest()), fittingBytes)
	}
}

// AC-3: a failed RPC's status text arrives in trailers, outside the message
// limit. The hub advertises the limit for them, and no status over it
// reaches the caller; a short status is delivered. The stub is a gRPC server
// that honours the advertised limit and resets the stream itself, so this
// doesn't show a peer that ignores it: refusing that one's trailers is the
// HTTP/2 framer's work.
func TestHubRefusesOversizedStatus(test *testing.T) {
	stub := &stubAgent{}
	stub.statusTextBytes.Store(2 * agentprotocol.MaximumMessageBytes)
	hub := agentprotocol.NewAgentClient(connectToStub(test, stub, nil, agentprotocol.HubDialOptions()))

	_, callError := hub.Heartbeat(context.Background(), &agentprotocol.HeartbeatRequest{})
	if callError == nil || status.Code(callError) == codes.FailedPrecondition {
		test.Fatalf("call error = %.200v, want the oversized status refused", callError)
	}
	if textBytes := len(status.Convert(callError).Message()); textBytes > agentprotocol.MaximumMessageBytes {
		test.Fatalf("a status text of %d bytes reached the caller", textBytes)
	}

	stub.statusTextBytes.Store(100)
	_, callError = hub.Heartbeat(context.Background(), &agentprotocol.HeartbeatRequest{})
	wantCode(test, callError, codes.FailedPrecondition)
}

// AC-3: the hub doesn't send a request over the limit: the call fails with
// ResourceExhausted and no handler runs, even on an agent with no limit, and
// even when the call site asks for a larger one.
func TestHubDoesNotSendOversizedRequest(test *testing.T) {
	stub := &stubAgent{}
	hub := agentprotocol.NewAgentClient(connectToStub(test, stub, nil, agentprotocol.HubDialOptions()))

	_, callError := hub.CompleteEnrollment(context.Background(),
		&agentprotocol.CompleteEnrollmentRequest{Certificate: make([]byte, agentprotocol.MaximumMessageBytes+1)},
		grpc.MaxCallSendMsgSize(16*agentprotocol.MaximumMessageBytes))
	wantCode(test, callError, codes.ResourceExhausted)
	if calls := stub.handlerCalls.Load(); calls != 0 {
		test.Fatalf("the handler ran %d times for a request the hub shouldn't have sent", calls)
	}
}

// m1/module-sdk (settled before tasks e and f: sizes): the hub sends a set of
// modules of up to 1 MiB, which 16 configs of 32 KiB need, and no larger one.
func TestHubSendsASetOfModulesOfUpToOneMebibyte(test *testing.T) {
	stub := &stubAgent{}
	hub := agentprotocol.NewAgentClient(connectToStub(test, stub, agentprotocol.AgentServerOptions(), agentprotocol.HubDialOptions()))
	settings := make([]*agentprotocol.ModuleSetting, 0, agentprotocol.MaximumModulesPerSet)
	for range agentprotocol.MaximumModulesPerSet {
		settings = append(settings, &agentprotocol.ModuleSetting{Id: "module", Config: make([]byte, sdk.MaximumConfigSize), Revision: 1})
	}
	// The stub doesn't serve it: Unimplemented says the request was sent.
	_, callError := hub.SetModules(context.Background(), &agentprotocol.SetModulesRequest{Modules: settings})
	wantCode(test, callError, codes.Unimplemented)

	oversized := []*agentprotocol.ModuleSetting{{Id: "module", Config: make([]byte, agentprotocol.MaximumHubMessageBytes)}}
	_, callError = hub.SetModules(context.Background(), &agentprotocol.SetModulesRequest{Modules: oversized})
	wantCode(test, callError, codes.ResourceExhausted)
}

// largestDescription returns a module description with every field at its SDK
// limit: the most capabilities and event names, and text and schemas of
// sdk.MaximumDescriptionSize bytes in all.
func largestDescription() *agentprotocol.ModuleDescription {
	description := &agentprotocol.ModuleDescription{
		Id: strings.Repeat("a", sdk.MaximumModuleIDSize), Title: strings.Repeat("a", sdk.MaximumTitleSize),
		Version: strings.Repeat("a", sdk.MaximumVersionSize), Available: true, AvailabilityReason: strings.Repeat("a", sdk.MaximumReasonSize),
		Panels: make([]byte, sdk.MaximumPanelsSize),
	}
	remainingBytes := sdk.MaximumDescriptionSize - len(description.GetId()) - len(description.GetTitle()) - len(description.GetVersion()) -
		len(description.GetPanels())
	for range sdk.MaximumEvents {
		description.EventNames = append(description.EventNames, strings.Repeat("a", sdk.MaximumNameSize))
		remainingBytes -= sdk.MaximumNameSize
	}
	schemaBytes := (remainingBytes - sdk.MaximumCapabilities*sdk.MaximumNameSize) / (2*sdk.MaximumCapabilities + 1)
	for range sdk.MaximumCapabilities {
		description.Capabilities = append(description.Capabilities, &agentprotocol.ModuleCapability{
			Name: strings.Repeat("a", sdk.MaximumNameSize), InputSchema: make([]byte, schemaBytes), OutputSchema: make([]byte, schemaBytes), ReadOnly: true,
		})
		remainingBytes -= sdk.MaximumNameSize + 2*schemaBytes
	}
	description.ConfigSchema = make([]byte, remainingBytes)
	return description
}

// m1/module-sdk (settled before tasks e and f: sizes): a module description as
// large as the SDK allows, and any other message of up to the limit, reaches
// the hub from an agent with its own limits. The hub refuses one a byte larger
// before decoding it, also when the call site asks for more.
func TestHubLimitsAModuleDescription(test *testing.T) {
	// receive returns what the hub receives when the agent sends description.
	receive := func(description *agentprotocol.ModuleDescription) (*agentprotocol.ModuleDescription, error) {
		stub := &stubAgent{description: description}
		hub := agentprotocol.NewAgentClient(connectToStub(test, stub, agentprotocol.AgentServerOptions(), agentprotocol.HubDialOptions()))
		stream, callError := hub.DescribeModules(context.Background(), &agentprotocol.DescribeModulesRequest{},
			grpc.MaxCallRecvMsgSize(16*agentprotocol.MaximumModuleDescriptionBytes))
		if callError != nil {
			return nil, callError
		}
		return stream.Recv()
	}
	if largest, receiveError := receive(largestDescription()); receiveError != nil || len(largest.GetCapabilities()) != sdk.MaximumCapabilities {
		test.Errorf("the largest description the SDK allows: %.200v, want it delivered", receiveError)
	}

	// descriptionOfBytes returns a description of exactly size bytes encoded:
	// its one field takes a tag and a length of 3 bytes.
	descriptionOfBytes := func(size int) *agentprotocol.ModuleDescription {
		description := &agentprotocol.ModuleDescription{ConfigSchema: make([]byte, size-4)}
		if encodedBytes := proto.Size(description); encodedBytes != size {
			test.Fatalf("the description is %d bytes, want %d", encodedBytes, size)
		}
		return description
	}
	if agentprotocol.MaximumModuleDescriptionBytes <= agentprotocol.MaximumMessageBytes {
		test.Error("the limit is no larger than any other message's, which shows nothing about it")
	}
	if _, receiveError := receive(descriptionOfBytes(agentprotocol.MaximumModuleDescriptionBytes)); receiveError != nil {
		test.Errorf("a description of exactly the limit: %.200v, want it delivered", receiveError)
	}
	_, receiveError := receive(descriptionOfBytes(agentprotocol.MaximumModuleDescriptionBytes + 1))
	wantCode(test, receiveError, codes.ResourceExhausted)
}

// m1/module-sdk (settled before tasks e and f: sizes): the hub accepts a
// module event of up to 4 KiB encoded, and refuses one a byte larger before
// decoding it.
func TestHubLimitsAModuleEvent(test *testing.T) {
	receive := func(size int) error {
		// The summary takes a tag and a length of 2 bytes.
		event := &agentprotocol.ModuleEvent{Summary: strings.Repeat("a", size-3)}
		if encodedBytes := proto.Size(event); encodedBytes != size {
			test.Fatalf("the event is %d bytes, want %d", encodedBytes, size)
		}
		stub := &stubAgent{event: event}
		hub := agentprotocol.NewAgentClient(connectToStub(test, stub, agentprotocol.AgentServerOptions(), agentprotocol.HubDialOptions()))
		stream, callError := hub.StreamModuleEvents(context.Background(), &agentprotocol.StreamModuleEventsRequest{})
		if callError != nil {
			return callError
		}
		_, receiveError := stream.Recv()
		return receiveError
	}
	if agentprotocol.MaximumModuleEventBytes != 4*1024 {
		test.Errorf("the limit is %d bytes, want 4 KiB", agentprotocol.MaximumModuleEventBytes)
	}
	if receiveError := receive(agentprotocol.MaximumModuleEventBytes); receiveError != nil {
		test.Errorf("an event of exactly the limit: %v, want it delivered", receiveError)
	}
	wantCode(test, receive(agentprotocol.MaximumModuleEventBytes+1), codes.ResourceExhausted)
}

// AC-3: the agent doesn't send a response over its send limit, the largest
// of any RPC's: the call fails with ResourceExhausted, even to a peer with no
// limit of its own.
func TestAgentDoesNotSendOversizedResponse(test *testing.T) {
	stub := &stubAgent{}
	stub.responseBytes.Store(agentprotocol.MaximumMetricBatchBytes + 1)
	unlimitedHub := agentprotocol.NewAgentClient(connectToStub(test, stub, agentprotocol.AgentServerOptions(), nil))

	response, callError := unlimitedHub.BeginEnrollment(context.Background(), &agentprotocol.BeginEnrollmentRequest{})
	wantCode(test, callError, codes.ResourceExhausted)
	if response != nil {
		test.Fatal("an oversized response was delivered")
	}
}

// AC-3, AC-1 of m1/metrics-collection, AC-1 of m1/agent-update for the
// version handshake, and m1/module-sdk for the module RPCs: every RPC an
// agent serves has a
// limit on the hub. Each one, called through the hub's connection, reaches
// the agent (which answers Unimplemented) instead of being refused for having
// no limit.
func TestEveryAgentRPCHasAHubLimit(test *testing.T) {
	connection := connectToStub(test, &stubAgent{batch: typicalBatch(1)}, agentprotocol.AgentServerOptions(), agentprotocol.HubDialOptions())
	implementedByStub := map[string]struct{}{"BeginEnrollment": {}, "CompleteEnrollment": {}, "Heartbeat": {}}
	for _, method := range agentprotocol.Agent_ServiceDesc.Methods {
		fullMethodName := fmt.Sprintf("/%s/%s", agentprotocol.Agent_ServiceDesc.ServiceName, method.MethodName)
		callError := connection.Invoke(context.Background(), fullMethodName, &emptypb.Empty{}, &emptypb.Empty{})
		want := codes.Unimplemented
		if _, implemented := implementedByStub[method.MethodName]; implemented {
			want = codes.OK
		}
		if status.Code(callError) != want {
			test.Errorf("%s: call error = %v, want code %v", fullMethodName, callError, want)
		}
	}
	for _, method := range agenthandshake.VersionHandshake_ServiceDesc.Methods {
		fullMethodName := fmt.Sprintf("/%s/%s", agenthandshake.VersionHandshake_ServiceDesc.ServiceName, method.MethodName)
		callError := connection.Invoke(context.Background(), fullMethodName, &emptypb.Empty{}, &emptypb.Empty{})
		if status.Code(callError) != codes.Unimplemented {
			test.Errorf("%s: call error = %v, want code Unimplemented", fullMethodName, callError)
		}
	}
	// The stub serves StreamMetrics, and answers with a batch; it doesn't
	// serve the other streams.
	for _, stream := range agentprotocol.Agent_ServiceDesc.Streams {
		fullMethodName := fmt.Sprintf("/%s/%s", agentprotocol.Agent_ServiceDesc.ServiceName, stream.StreamName)
		streamContext, endStream := context.WithCancel(context.Background())
		opened, openError := connection.NewStream(streamContext, &stream, fullMethodName)
		if openError != nil {
			test.Errorf("%s: opening the stream: %v", fullMethodName, openError)
			endStream()
			continue
		}
		if !stream.ClientStreams {
			// A server stream begins with the hub's one request.
			if sendError := opened.SendMsg(&emptypb.Empty{}); sendError != nil {
				test.Errorf("%s: sending: %v", fullMethodName, sendError)
			}
			if closeError := opened.CloseSend(); closeError != nil {
				test.Errorf("%s: closing: %v", fullMethodName, closeError)
			}
		}
		receiveError := opened.RecvMsg(&emptypb.Empty{})
		want := codes.Unimplemented
		if fullMethodName == agentprotocol.Agent_StreamMetrics_FullMethodName {
			want = codes.OK
		}
		if status.Code(receiveError) != want {
			test.Errorf("%s: receiving: %v, want code %v", fullMethodName, receiveError, want)
		}
		endStream()
	}
}

// AC-3: a method with no limit can't be called through the hub's
// connection, unary or streaming, so no RPC is ever made without one.
func TestHubRefusesMethodWithoutLimit(test *testing.T) {
	stub := &stubAgent{}
	connection := connectToStub(test, stub, agentprotocol.AgentServerOptions(), agentprotocol.HubDialOptions())
	const unlisted = "/elohim.agent.v1.Agent/Unlisted"

	callError := connection.Invoke(context.Background(), unlisted, &emptypb.Empty{}, &emptypb.Empty{})
	wantCode(test, callError, codes.Internal)

	stream, streamError := connection.NewStream(context.Background(), &grpc.StreamDesc{ServerStreams: true}, unlisted)
	wantCode(test, streamError, codes.Internal)
	if stream != nil {
		test.Fatal("a stream was opened for a method without a limit")
	}
}

// floodingAgent sends batches on a metric stream for as long as the hub's
// windows let it.
type floodingAgent struct {
	agentprotocol.UnimplementedAgentServer
	batch     *agentprotocol.MetricBatch
	sentCount atomic.Int64
}

func (agent *floodingAgent) StreamMetrics(stream grpc.BidiStreamingServer[agentprotocol.BatchAcknowledgement, agentprotocol.MetricBatch]) error {
	for {
		if sendError := stream.Send(agent.batch); sendError != nil {
			return sendError
		}
		agent.sentCount.Add(1)
	}
}

// m1/metrics-store AC-6: what an agent can leave waiting on the hub's side of
// a stream stays small, also after it has sent fast for a while, which is
// what makes gRPC enlarge a window that isn't fixed. Run in a synctest
// bubble, whose Wait returns once the agent can send no more.
func TestUnreadStreamDataStaysBounded(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		const batchBytes = 8 * 1024
		agent := &floodingAgent{batch: batchOfBytes(test, batchBytes)}
		listener := bufconn.Listen(1024 * 1024)
		server := grpc.NewServer(agentprotocol.AgentServerOptions()...)
		agentprotocol.RegisterAgentServer(server, agent)
		serveOutcome := make(chan error, 1)
		go func() { serveOutcome <- server.Serve(listener) }()
		connection, dialError := grpc.NewClient("passthrough:///agent", append(agentprotocol.HubDialOptions(),
			grpc.WithTransportCredentials(insecure.NewCredentials()),
			grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }))...)
		if dialError != nil {
			test.Fatal(dialError)
		}
		stream, openError := agentprotocol.NewAgentClient(connection).StreamMetrics(test.Context())
		if openError != nil {
			test.Fatal(openError)
		}

		const readCount = 10_000
		for range readCount {
			if _, receiveError := stream.Recv(); receiveError != nil {
				test.Fatal(receiveError)
			}
		}
		synctest.Wait()
		// The hub's window, and as much again that gRPC holds on the agent's
		// side before a send waits.
		const wantAtMostBytes = 3 * 64 * 1024
		if unreadBytes := (agent.sentCount.Load() - readCount) * batchBytes; unreadBytes > wantAtMostBytes {
			test.Errorf("%d bytes wait unread, want at most %d", unreadBytes, wantAtMostBytes)
		}

		if closeError := connection.Close(); closeError != nil {
			test.Error(closeError)
		}
		server.Stop()
		if serveError := <-serveOutcome; serveError != nil {
			test.Error(serveError)
		}
	})
}
