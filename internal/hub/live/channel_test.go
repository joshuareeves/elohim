package live

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"elohim/api"
)

// testTimeout bounds every wait on the network in these tests.
const testTimeout = 10 * time.Second

// startChannel serves a new channel over HTTP and returns it with its
// WebSocket URL. The channel is closed, and the server stopped, when the
// test ends.
func startChannel(test *testing.T) (*Channel, string) {
	test.Helper()
	channel := newTestChannel(test, slog.New(slog.DiscardHandler))
	return channel, serveChannel(test, channel)
}

// newTestChannel returns a new channel that logs to logger. Tests may lower
// its limits before serving it.
func newTestChannel(test *testing.T, logger *slog.Logger) *Channel {
	test.Helper()
	channel, newError := NewChannel(logger)
	if newError != nil {
		test.Fatal(newError)
	}
	return channel
}

// openSession is a session that never ends.
var openSession = Session{ID: "open", IsOpen: func(context.Context) (bool, error) { return true, nil }}

// serveChannel serves channel over HTTP and returns its WebSocket URL. The
// channel is closed, and the server stopped, when the test ends.
func serveChannel(test *testing.T, channel *Channel) string {
	test.Helper()
	return serveChannelWith(test, channel, func(writer http.ResponseWriter, request *http.Request) {
		channel.Serve(writer, request, openSession)
	})
}

// serveChannelWith is serveChannel with the handler, which calls channel.Serve,
// chosen by the test.
func serveChannelWith(test *testing.T, channel *Channel, handler http.HandlerFunc) string {
	test.Helper()
	server := httptest.NewServer(handler)
	test.Cleanup(server.Close)
	// Runs before server.Close: the server doesn't wait for taken-over
	// connections, the channel does.
	test.Cleanup(func() {
		closeContext, cancelClose := context.WithTimeout(context.Background(), testTimeout)
		defer cancelClose()
		channel.Close(closeContext)
	})
	return "ws" + strings.TrimPrefix(server.URL, "http")
}

// dial opens a client connection, closed when the test ends.
func dial(test *testing.T, url string) *websocket.Conn {
	test.Helper()
	dialContext, cancelDial := context.WithTimeout(context.Background(), testTimeout)
	defer cancelDial()
	connection, response, dialError := websocket.Dial(dialContext, url, nil)
	closeBody(test, response)
	if dialError != nil {
		test.Fatalf("dialing the live channel: %v", dialError)
	}
	test.Cleanup(func() {
		// The test may have ended the connection already; either way it's
		// closed after this.
		_ = connection.CloseNow()
	})
	return connection
}

// closeBody closes a handshake response's body. After a successful handshake
// the library has already taken it (it's nil), and a failed dial may have no
// response at all.
func closeBody(test *testing.T, response *http.Response) {
	test.Helper()
	if response == nil || response.Body == nil {
		return
	}
	if closeError := response.Body.Close(); closeError != nil {
		test.Error(closeError)
	}
}

// send writes one text message.
func send(test *testing.T, connection *websocket.Conn, message string) {
	test.Helper()
	writeContext, cancelWrite := context.WithTimeout(context.Background(), testTimeout)
	defer cancelWrite()
	if writeError := connection.Write(writeContext, websocket.MessageText, []byte(message)); writeError != nil {
		test.Fatalf("sending %s: %v", message, writeError)
	}
}

// serverMessageSchema is live.schema.json's ServerMessage, which every
// message the hub sends must match.
var serverMessageSchema = func() *jsonschema.Schema {
	document, decodeError := jsonschema.UnmarshalJSON(bytes.NewReader(api.LiveSchema()))
	if decodeError != nil {
		panic(decodeError)
	}
	compiler := jsonschema.NewCompiler()
	if addError := compiler.AddResource(liveSchemaURL, document); addError != nil {
		panic(addError)
	}
	return compiler.MustCompile(liveSchemaURL + "#/$defs/ServerMessage")
}()

// receivedMessage is any message the hub sends. Topic stays encoded: a
// refusal may echo a topic that isn't a Topic.
type receivedMessage struct {
	Type   string          `json:"type"`
	Topic  json.RawMessage `json:"topic"`
	Reason string          `json:"reason"`
	Data   json.RawMessage `json:"data"`
}

// receive reads the next message, checks it against the schema, and decodes
// it.
func receive(test *testing.T, connection *websocket.Conn) receivedMessage {
	test.Helper()
	readContext, cancelRead := context.WithTimeout(context.Background(), testTimeout)
	defer cancelRead()
	messageType, message, readError := connection.Read(readContext)
	if readError != nil {
		test.Fatalf("reading from the live channel: %v", readError)
	}
	if messageType != websocket.MessageText {
		test.Fatalf("got a %v message, want text", messageType)
	}
	instance, decodeError := jsonschema.UnmarshalJSON(bytes.NewReader(message))
	if decodeError != nil {
		test.Fatalf("message %s isn't JSON: %v", message, decodeError)
	}
	if schemaError := serverMessageSchema.Validate(instance); schemaError != nil {
		test.Fatalf("message %s doesn't match the schema's ServerMessage: %v", message, schemaError)
	}
	var received receivedMessage
	if unmarshalError := json.Unmarshal(message, &received); unmarshalError != nil {
		test.Fatal(unmarshalError)
	}
	return received
}

// expect reads the next message and checks its type and topic.
func expect(test *testing.T, connection *websocket.Conn, wantType string, wantTopic Topic) receivedMessage {
	test.Helper()
	received := receive(test, connection)
	var topic Topic
	if decodeError := json.Unmarshal(received.Topic, &topic); decodeError != nil || received.Type != wantType || topic != wantTopic {
		test.Fatalf("got a %q message on %s, want %q on %+v", received.Type, received.Topic, wantType, wantTopic)
	}
	return received
}

// subscribeMessage returns a client message about topic.
func subscribeMessage(messageType string, topic Topic) string {
	encoded, marshalError := json.Marshal(struct {
		Type  string `json:"type"`
		Topic Topic  `json:"topic"`
	}{messageType, topic})
	if marshalError != nil {
		panic(marshalError)
	}
	return string(encoded)
}

// subscribe subscribes to topic and waits for the acknowledgment.
func subscribe(test *testing.T, connection *websocket.Conn, topic Topic) {
	test.Helper()
	send(test, connection, subscribeMessage(subscribeType, topic))
	expect(test, connection, subscribedType, topic)
}

// expectClosed reads until the connection ends and checks the close code
// the hub sent.
func expectClosed(test *testing.T, connection *websocket.Conn, wantStatus websocket.StatusCode) {
	test.Helper()
	readContext, cancelRead := context.WithTimeout(context.Background(), testTimeout)
	defer cancelRead()
	_, _, readError := connection.Read(readContext)
	if status := websocket.CloseStatus(readError); status != wantStatus {
		test.Fatalf("the connection ended with %v (status %v), want close status %v", readError, status, wantStatus)
	}
}

// subscriberCount is how many clients follow topic.
func (channel *Channel) subscriberCount(topic Topic) int {
	channel.mutex.Lock()
	defer channel.mutex.Unlock()
	return len(channel.subscribers[topic])
}

var (
	wholeFleet        = Topic{Kind: Fleet}
	machineOneState   = Topic{Kind: MachineState, MachineID: "machine-1"}
	machineTwoState   = Topic{Kind: MachineState, MachineID: "machine-2"}
	machineOneCPU     = Topic{Kind: MetricSamples, MachineID: "machine-1", Series: "core.cpu_usage_ratio"}
	machineOneModules = Topic{Kind: ModuleEvents, MachineID: "machine-1"}
)

// eventDataByKind is valid event data of each topic kind
// (api/live.schema.json), as the hub encodes it.
var eventDataByKind = map[TopicKind]string{
	Fleet:         `{}`,
	MachineState:  `{}`,
	MetricSamples: `{"samples":[{"labels":{},"time":1764590400000,"value":0.42}]}`,
	ModuleEvents:  `{"module":"backup","event":"snapshot_taken","time":1764590400000,"summary":"Snapshot taken"}`,
}

// AC-13: label names in metric samples are bounded as the metrics store's
// are (lowercase, digits and underscores, at most 64 bytes), so the UI can
// rely on them.
func TestSchemaBoundsMetricLabelNames(test *testing.T) {
	for labels, wantValid := range map[string]bool{
		`{"sensor":"Core 0","_group":"cpu"}`:                    true,
		`{"Sensor":"Core 0"}`:                                   false,
		`{"sensor name":"Core 0"}`:                              false,
		`{"":"Core 0"}`:                                         false,
		fmt.Sprintf(`{"%s":"Core 0"}`, strings.Repeat("s", 65)): false,
	} {
		message := fmt.Sprintf(`{"type":"event","topic":{"kind":"metricSamples","machineId":"machine-1","series":"core.temperature_celsius"},"data":{"samples":[{"labels":%s,"time":1764590400000,"value":51.5}]}}`, labels)
		instance, decodeError := jsonschema.UnmarshalJSON(strings.NewReader(message))
		if decodeError != nil {
			test.Fatal(decodeError)
		}
		isValid := serverMessageSchema.Validate(instance) == nil
		if isValid != wantValid {
			test.Errorf("labels %s: valid %v, want %v", labels, isValid, wantValid)
		}
	}
}

// host-screens AC-4 (settled: live updates): machineState and fleet events
// carry nothing, and the fleet has no machine; the kinds with payloads hold to
// theirs.
func TestSchemaHoldsEachTopicToItsShape(test *testing.T) {
	for message, wantValid := range map[string]bool{
		`{"type":"event","topic":{"kind":"machineState","machineId":"machine-1"},"data":{}}`:                                  true,
		`{"type":"event","topic":{"kind":"machineState","machineId":"machine-1"},"data":{"state":"up"}}`:                      false,
		`{"type":"event","topic":{"kind":"fleet"},"data":{}}`:                                                                 true,
		`{"type":"event","topic":{"kind":"fleet"},"data":{"machineId":"machine-1"}}`:                                          false,
		`{"type":"event","topic":{"kind":"fleet","machineId":"machine-1"},"data":{}}`:                                         false,
		`{"type":"event","topic":{"kind":"metricSamples","machineId":"machine-1","series":"core.cpu_usage_ratio"},"data":{}}`: false,
		`{"type":"event","topic":{"kind":"moduleEvents","machineId":"machine-1"},"data":{}}`:                                  false,
		`{"type":"event","topic":{"kind":"moduleEvents","machineId":"machine-1"},"data":{"samples":[]}}`:                      false,
	} {
		instance, decodeError := jsonschema.UnmarshalJSON(strings.NewReader(message))
		if decodeError != nil {
			test.Fatal(decodeError)
		}
		isValid := serverMessageSchema.Validate(instance) == nil
		if isValid != wantValid {
			test.Errorf("%s: valid %v, want %v", message, isValid, wantValid)
		}
	}
}

// AC-12: a client gets the events of the topics it subscribes to, each kind
// of topic, and nothing else; after unsubscribing, none from that topic.
func TestClientsGetEventsOfTheirTopicsOnly(test *testing.T) {
	channel, url := startChannel(test)
	connection := dial(test, url)

	for _, topic := range []Topic{wholeFleet, machineOneState, machineOneCPU, machineOneModules} {
		subscribe(test, connection, topic)
	}
	if publishError := channel.Publish(machineTwoState, ChangeData{}); publishError != nil {
		test.Fatal(publishError)
	}
	for _, topic := range []Topic{wholeFleet, machineOneState, machineOneCPU, machineOneModules} {
		want := eventDataByKind[topic.Kind]
		if publishError := channel.Publish(topic, json.RawMessage(want)); publishError != nil {
			test.Fatal(publishError)
		}
		// The machine-2 event isn't delivered: this is the next message.
		event := expect(test, connection, eventType, topic)
		if string(event.Data) != want {
			test.Errorf("event data %s, want %s", event.Data, want)
		}
	}

	send(test, connection, subscribeMessage(unsubscribeType, machineOneState))
	expect(test, connection, unsubscribedType, machineOneState)
	if channel.subscriberCount(machineOneState) != 0 {
		test.Error("the topic still has a subscriber after unsubscribing")
	}
	for _, topic := range []Topic{machineOneState, machineOneCPU} {
		if publishError := channel.Publish(topic, json.RawMessage(eventDataByKind[topic.Kind])); publishError != nil {
			test.Fatal(publishError)
		}
	}
	expect(test, connection, eventType, machineOneCPU)
}

// AC-12: a connection holds at most MaxSubscriptions topics. One more is
// refused with the reason, and the connection stays usable; a topic already
// held counts once.
func TestSubscriptionsPerConnectionAreLimited(test *testing.T) {
	_, url := startChannel(test)
	connection := dial(test, url)

	for machineIndex := range MaxSubscriptions {
		subscribe(test, connection, Topic{Kind: MachineState, MachineID: fmt.Sprintf("machine-%d", machineIndex)})
	}
	extra := Topic{Kind: MachineState, MachineID: "one-too-many"}
	send(test, connection, subscribeMessage(subscribeType, extra))
	refusal := expect(test, connection, refusedType, extra)
	if !strings.Contains(refusal.Reason, "256") {
		test.Errorf("refusal reason %q doesn't give the limit", refusal.Reason)
	}

	subscribe(test, connection, Topic{Kind: MachineState, MachineID: "machine-0"})

	send(test, connection, subscribeMessage(unsubscribeType, Topic{Kind: MachineState, MachineID: "machine-0"}))
	expect(test, connection, unsubscribedType, Topic{Kind: MachineState, MachineID: "machine-0"})
	subscribe(test, connection, extra)
}

// AC-12: a message over the size limit closes the connection.
func TestOversizedMessagesCloseTheConnection(test *testing.T) {
	_, url := startChannel(test)
	connection := dial(test, url)

	padded := Topic{Kind: MachineState, MachineID: strings.Repeat("a", 64)}
	message := subscribeMessage(subscribeType, padded)
	send(test, connection, message+strings.Repeat(" ", maxClientMessageSize-len(message)+1))
	expectClosed(test, connection, websocket.StatusMessageTooBig)
}

// Client messages are hostile: a message that isn't a subscribe or
// unsubscribe of some topic object closes the connection, with the reason.
func TestInvalidMessagesCloseTheConnection(test *testing.T) {
	cases := []struct {
		name, message string
	}{
		{"not JSON", `{"type": "subscribe"`},
		{"unknown type", `{"type": "publish", "topic": {"kind": "machineState", "machineId": "m1"}}`},
		{"no topic", `{"type": "subscribe"}`},
		{"a topic that isn't an object", `{"type": "subscribe", "topic": "machine-1"}`},
		{"extra field", `{"type": "subscribe", "topic": {"kind": "machineState", "machineId": "m1"}, "replay": true}`},
		{"trailing data", `{"type": "subscribe", "topic": {"kind": "machineState", "machineId": "m1"}} {}`},
		{
			// One parse is authoritative: two readers of this message would
			// see different topics.
			"two topic keys",
			`{"type": "subscribe", "topic": {"kind": "machineState", "machineId": "m1"}, "topic": {"kind": "machineState", "machineId": "m2"}}`,
		},
		{"a name twice in the topic", `{"type": "subscribe", "topic": {"kind": "machineState", "machineId": "m1", "machineId": "m2"}}`},
	}
	_, url := startChannel(test)
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			connection := dial(test, url)
			send(test, connection, testCase.message)
			expectClosed(test, connection, websocket.StatusPolicyViolation)
		})
	}

	test.Run("binary", func(test *testing.T) {
		connection := dial(test, url)
		writeContext, cancelWrite := context.WithTimeout(context.Background(), testTimeout)
		defer cancelWrite()
		message := []byte(subscribeMessage(subscribeType, machineOneState))
		if writeError := connection.Write(writeContext, websocket.MessageBinary, message); writeError != nil {
			test.Fatal(writeError)
		}
		expectClosed(test, connection, websocket.StatusUnsupportedData)
	})
}

// AC-12: a well-formed subscribe or unsubscribe of a topic the hub doesn't
// serve is refused, echoing the topic as sent, and the connection stays
// usable; nothing is subscribed.
func TestTopicsTheHubDoesntServeAreRefused(test *testing.T) {
	topics := []struct {
		name, topic string
	}{
		{"unknown topic kind", `{"kind": "everything", "machineId": "m1"}`},
		{"series on a machine-state topic", `{"kind": "machineState", "machineId": "m1", "series": "core.uptime_seconds"}`},
		{"a machine on the fleet's topic", `{"kind": "fleet", "machineId": "m1"}`},
		{"no series on a samples topic", `{"kind": "metricSamples", "machineId": "m1"}`},
		{"invalid machine ID", `{"kind": "machineState", "machineId": "../m1"}`},
		{"machine ID of the wrong type", `{"kind": "machineState", "machineId": 7}`},
		{"extra topic field", `{"kind": "machineState", "machineId": "m1", "replay": true}`},
	}
	channel, url := startChannel(test)
	connection := dial(test, url)
	for _, messageType := range []string{subscribeType, unsubscribeType} {
		for _, topicCase := range topics {
			test.Run(fmt.Sprintf("%s %s", messageType, topicCase.name), func(test *testing.T) {
				send(test, connection, fmt.Sprintf(`{"type": %q, "topic": %s}`, messageType, topicCase.topic))
				refusal := receive(test, connection)
				if refusal.Type != refusedType || refusal.Reason != unknownTopicRefusal {
					test.Fatalf("got a %q message (%q), want a refusal", refusal.Type, refusal.Reason)
				}
				var sent, echoed any
				if decodeError := errors.Join(json.Unmarshal([]byte(topicCase.topic), &sent), json.Unmarshal(refusal.Topic, &echoed)); decodeError != nil {
					test.Fatal(decodeError)
				}
				if !reflect.DeepEqual(sent, echoed) {
					test.Errorf("the refusal echoes topic %s, want %s", refusal.Topic, topicCase.topic)
				}
			})
		}
	}
	channel.mutex.Lock()
	subscribedTopics := len(channel.subscribers)
	channel.mutex.Unlock()
	if subscribedTopics != 0 {
		test.Errorf("refused topics left %d subscribed", subscribedTopics)
	}
	subscribe(test, connection, machineOneState)
}

// The channel serves at most maxConnections connections at once; beyond
// that a handshake gets 503, until a connection ends.
func TestConnectionsAreLimited(test *testing.T) {
	channel := newTestChannel(test, slog.New(slog.DiscardHandler))
	channel.maxConnections = 2
	url := serveChannel(test, channel)
	dial(test, url)
	second := dial(test, url)

	dialContext, cancelDial := context.WithTimeout(context.Background(), testTimeout)
	defer cancelDial()
	_, response, dialError := websocket.Dial(dialContext, url, nil)
	closeBody(test, response)
	if dialError == nil || response == nil || response.StatusCode != http.StatusServiceUnavailable {
		test.Fatalf("dialing past the limit gave %v, want 503", dialError)
	}

	if closeError := second.Close(websocket.StatusNormalClosure, ""); closeError != nil {
		test.Fatal(closeError)
	}
	waitFor(test, "the closed connection to be released", func() bool {
		channel.mutex.Lock()
		defer channel.mutex.Unlock()
		return channel.connectionCount < 2
	})
	dial(test, url)
}

// The hub pings each connection: a peer that stops answering is
// disconnected, and one that answers stays connected.
func TestPeersThatDontAnswerPingsAreDisconnected(test *testing.T) {
	channel := newTestChannel(test, slog.New(slog.DiscardHandler))
	// Frequent pings, but a generous deadline for the answering peer, so
	// a scheduler pause under -race doesn't fail it.
	channel.pingInterval = 20 * time.Millisecond
	channel.pingTimeout = time.Second
	url := serveChannel(test, channel)

	// The library answers pings only while the client reads, so a client
	// that doesn't read is a peer that's gone silent.
	silent := dial(test, url)
	subscribe(test, silent, machineOneState)
	answering := dial(test, url)
	subscribe(test, answering, machineTwoState)
	readContext, cancelRead := context.WithCancel(context.Background())
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		_, _, _ = answering.Read(readContext) // reads, answering pings, until the test ends
	}()
	test.Cleanup(func() {
		cancelRead()
		<-readDone
	})

	waitFor(test, "the silent peer to be disconnected", func() bool {
		return channel.subscriberCount(machineOneState) == 0
	})
	time.Sleep(10 * channel.pingInterval) // about ten more pings, each of which it answers
	if channel.subscriberCount(machineTwoState) != 1 {
		test.Error("a peer answering pings was disconnected")
	}
}

// A panic while reading a client's messages is a bug: it disconnects that
// client with an internal error, carrying the panic for the log, rather
// than taking down the hub.
func TestReaderPanicsDisconnectTheClient(test *testing.T) {
	connectionContext, disconnect := context.WithCancelCause(context.Background())
	readGuarded(disconnect, func() error {
		panic("a bug")
	})
	cause := context.Cause(connectionContext)
	if !errors.Is(cause, internalErrorReason) || !strings.Contains(cause.Error(), "a bug") {
		test.Errorf("the connection ended with %v, want an internal error naming the panic", cause)
	}
}

// logRecorder keeps what's logged, for tests to check.
type logRecorder struct {
	// mutex guards buffer: connections log from their own goroutines.
	mutex  sync.Mutex
	buffer bytes.Buffer
}

func (recorder *logRecorder) Write(data []byte) (int, error) {
	recorder.mutex.Lock()
	defer recorder.mutex.Unlock()
	written, writeError := recorder.buffer.Write(data)
	if writeError != nil {
		return written, fmt.Errorf("recording a log line: %w", writeError)
	}
	return written, nil
}

// reset forgets the lines logged so far.
func (recorder *logRecorder) reset() {
	recorder.mutex.Lock()
	defer recorder.mutex.Unlock()
	recorder.buffer.Reset()
}

// lines returns the lines logged so far.
func (recorder *logRecorder) lines() []string {
	recorder.mutex.Lock()
	defer recorder.mutex.Unlock()
	return strings.Split(strings.TrimSpace(recorder.buffer.String()), "\n")
}

// Why a connection ended is logged once, with the cause: a protocol
// violation, and a connection that broke without a close. The cause has nothing of
// what the client sent, which may be a password (m2/accounts-and-sessions AC-16).
func TestConnectionEndsAreLoggedOnce(test *testing.T) {
	cases := []struct {
		name, wantLine string
		end            func(test *testing.T, connection *websocket.Conn)
	}{
		{
			"a message that doesn't match the schema",
			`msg="disconnected a live channel client" cause="A message doesn't match the live channel's schema. (the message doesn't match the schema)"`,
			func(test *testing.T, connection *websocket.Conn) {
				send(test, connection, `{"type": "publish", "a password": 1}`)
				expectClosed(test, connection, websocket.StatusPolicyViolation)
			},
		},
		{
			"a message that isn't JSON",
			`msg="disconnected a live channel client" cause="A message doesn't match the live channel's schema. (the message isn't valid JSON, or repeats a name)"`,
			func(test *testing.T, connection *websocket.Conn) {
				send(test, connection, "a password")
				expectClosed(test, connection, websocket.StatusPolicyViolation)
			},
		},
		{
			"a dropped connection",
			`msg="a live channel connection broke" reason="the connection was dropped"`,
			func(test *testing.T, connection *websocket.Conn) {
				if closeError := connection.CloseNow(); closeError != nil {
					test.Fatal(closeError)
				}
			},
		},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			recorder := &logRecorder{}
			channel := newTestChannel(test, slog.New(slog.NewTextHandler(recorder, nil)))
			url := serveChannel(test, channel)
			connection := dial(test, url)
			subscribe(test, connection, machineOneState)
			testCase.end(test, connection)
			// The channel releases a connection after all it logs about it; the
			// subscriptions are gone before that.
			waitFor(test, "the connection to be released", func() bool {
				channel.mutex.Lock()
				defer channel.mutex.Unlock()
				return channel.connectionCount == 0
			})
			lines := recorder.lines()
			if len(lines) != 1 || !strings.Contains(lines[0], testCase.wantLine) || !strings.Contains(lines[0], "level=INFO") {
				test.Errorf("logged %q, want one line with %s", lines, testCase.wantLine)
			}
		})
	}
}

// m2/hub-image AC-4: how a client ended its connection is logged in the hub's own words,
// without what the client gave as its reason for closing.
func TestTheClientsReasonForClosingIsNotLogged(test *testing.T) {
	const clientText = "platypus"
	closeWith := func(status websocket.StatusCode) func(test *testing.T, connection *websocket.Conn) {
		return func(test *testing.T, connection *websocket.Conn) {
			test.Helper()
			if closeError := connection.Close(status, clientText); closeError != nil {
				test.Fatal(closeError)
			}
		}
	}
	for _, testCase := range []struct {
		name, wantLine string
		end            func(test *testing.T, connection *websocket.Conn)
	}{
		{"a page that is left", `level=DEBUG msg="a live channel client closed its connection"`, closeWith(websocket.StatusNormalClosure)},
		{"a page that goes away", `level=DEBUG msg="a live channel client closed its connection"`, closeWith(websocket.StatusGoingAway)},
		{
			"a client's error",
			`level=INFO msg="a live channel connection broke" reason="the client closed it with an error, or without saying why"`,
			closeWith(websocket.StatusInternalError),
		},
		{
			"a status of the client's own",
			`level=INFO msg="a live channel connection broke" reason="the client closed it with an error, or without saying why"`,
			closeWith(4321),
		},
		{
			"a message that is too large",
			`level=INFO msg="a live channel connection broke" reason="the client sent a message that is too large"`,
			func(test *testing.T, connection *websocket.Conn) {
				send(test, connection, strings.Repeat(clientText, maxClientMessageSize))
			},
		},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			recorder := &logRecorder{}
			channel := newTestChannel(test, slog.New(slog.NewTextHandler(recorder, &slog.HandlerOptions{Level: slog.LevelDebug})))
			connection := dial(test, serveChannel(test, channel))
			testCase.end(test, connection)
			waitFor(test, "the end to be logged", func() bool { return recorder.lines()[0] != "" })
			lines := recorder.lines()
			if len(lines) != 1 || !strings.HasSuffix(lines[0], testCase.wantLine) {
				test.Errorf("logged %q, want one line that ends in %s", lines, testCase.wantLine)
			}
		})
	}
}

// m2/hub-image AC-4: why a connection ended that broke is one of the hub's own texts,
// whatever the error says.
func TestReasonsForABrokenConnectionAreTheHubsOwn(test *testing.T) {
	for wantReason, causes := range map[string][]error{
		"the client closed it with an error, or without saying why": {websocket.CloseError{Code: websocket.StatusProtocolError, Reason: "platypus"}},
		"the client sent a message that is too large":               {fmt.Errorf("platypus: %w", websocket.ErrMessageTooBig)},
		"the client didn't answer or read in time":                  {fmt.Errorf("platypus: %w", context.DeadlineExceeded)},
		"the connection was dropped": {
			fmt.Errorf("platypus: %w", io.EOF), fmt.Errorf("platypus: %w", net.ErrClosed),
			fmt.Errorf("platypus: %w", syscall.ECONNRESET), fmt.Errorf("platypus: %w", syscall.EPIPE),
		},
		"other, such as a message that breaks the WebSocket protocol": {errors.New("received header with unexpected rsv bits: platypus"), errors.New("EOF")},
	} {
		for _, cause := range causes {
			if reason := breakReason(cause); reason != wantReason {
				test.Errorf("%v is logged as %q, want %q", cause, reason, wantReason)
			}
		}
	}
}

// m2/hub-image AC-4: a refused handshake is logged with a reason in the hub's own words,
// and nothing of the request.
func TestARefusedHandshakeIsLoggedWithoutItsHeaders(test *testing.T) {
	recorder := &logRecorder{}
	channel := newTestChannel(test, slog.New(slog.NewTextHandler(recorder, nil)))
	url := "http" + strings.TrimPrefix(serveChannel(test, channel), "ws")
	handshakeKey := base64.StdEncoding.EncodeToString(make([]byte, 16))
	for _, testCase := range []struct {
		name, wantReason string
		header           map[string]string
	}{
		{"no upgrade", "the request doesn't ask for a WebSocket", map[string]string{"Connection": "platypus", "Upgrade": "platypus"}},
		{"another upgrade", "the request doesn't ask for a WebSocket", map[string]string{"Connection": "Upgrade", "Upgrade": "platypus"}},
		{"another version", "the request's WebSocket version or key is wrong", map[string]string{"Sec-WebSocket-Version": "platypus"}},
		{"a malformed key", "the request's WebSocket version or key is wrong", map[string]string{"Sec-WebSocket-Key": "platypus"}},
		{"another origin", "the request comes from another origin", map[string]string{"Origin": "https://platypus"}},
		{"a malformed origin", "the request comes from another origin", map[string]string{"Origin": "%platypus"}},
	} {
		test.Run(testCase.name, func(test *testing.T) {
			requestContext, cancelRequest := context.WithTimeout(context.Background(), testTimeout)
			defer cancelRequest()
			request, requestError := http.NewRequestWithContext(requestContext, http.MethodGet, url, nil)
			if requestError != nil {
				test.Fatal(requestError)
			}
			for name, value := range map[string]string{
				"Connection": "Upgrade", "Upgrade": "websocket", "Sec-WebSocket-Version": "13", "Sec-WebSocket-Key": handshakeKey,
				"Sec-WebSocket-Protocol": "platypus", "Sec-WebSocket-Extensions": "platypus",
			} {
				request.Header.Set(name, value)
			}
			for name, value := range testCase.header {
				request.Header.Set(name, value)
			}
			response, sendError := http.DefaultClient.Do(request)
			if sendError != nil {
				test.Fatal(sendError)
			}
			closeBody(test, response)

			waitFor(test, "the refusal to be logged", func() bool { return strings.Contains(recorder.lines()[0], "msg=") })
			lines := recorder.lines()
			recorder.reset()
			if want := fmt.Sprintf("level=INFO msg=\"refused a live channel handshake\" reason=%q", testCase.wantReason); len(lines) != 1 || !strings.HasSuffix(lines[0], want) {
				test.Errorf("logged %q, want one line that ends in %s", lines, want)
			}
		})
	}
}

// m2/hub-image AC-4: a handshake that fails in the hub itself is logged with its whole
// error, which is the hub's own.
func TestAHandshakeThatFailsInTheHubIsLoggedWhole(test *testing.T) {
	recorder := &logRecorder{}
	channel := newTestChannel(test, slog.New(slog.NewTextHandler(recorder, nil)))
	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
	request.Header = http.Header{
		"Connection": {"Upgrade"}, "Upgrade": {"websocket"}, "Sec-Websocket-Version": {"13"},
		"Sec-Websocket-Key": {base64.StdEncoding.EncodeToString(make([]byte, 16))},
	}
	// Its connection can't be taken over.
	channel.Serve(httptest.NewRecorder(), request, openSession)
	if line := recorder.lines()[0]; !strings.Contains(line, `level=ERROR msg="a live channel handshake failed" error=`) || !strings.Contains(line, "hijack") {
		test.Errorf("logged %q, want the error", line)
	}
}

// When Close's context ends, connections still waiting on their peer to
// answer the close are dropped, so a stuck peer can't hold up shutdown.
func TestCloseStopsWaitingWhenItsContextEnds(test *testing.T) {
	channel, url := startChannel(test)
	// The client never reads again, so it never answers the hub's close.
	connection := dial(test, url)
	subscribe(test, connection, machineOneState)

	closeContext, cancelClose := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancelClose()
	started := time.Now()
	channel.Close(closeContext)
	// The library waits 5 s for the peer's close; dropping the connection
	// ends it well before.
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		test.Errorf("Close took %v after its context ended", elapsed)
	}
}

// When Close's context ends, a connection whose peer doesn't take what is being
// written to it is dropped too.
func TestCloseStopsWaitingForAStuckWrite(test *testing.T) {
	channel, url := startChannel(test)
	// The client never reads again. This is more than the connection buffers,
	// in fewer messages than the queue holds.
	connection := dial(test, url)
	subscribe(test, connection, machineOneCPU)
	const messageCount = outboxCapacity / 2
	padding := strings.Repeat("x", 256<<10)
	for range messageCount {
		if publishError := channel.Publish(machineOneCPU, map[string]string{"padding": padding}); publishError != nil {
			test.Fatal(publishError)
		}
	}

	closeContext, cancelClose := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancelClose()
	started := time.Now()
	channel.Close(closeContext)
	// Well before writeTimeout.
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		test.Errorf("Close took %v after its context ended", elapsed)
	}
}

// waitFor polls condition until it holds, failing the test after
// testTimeout.
func waitFor(test *testing.T, what string, condition func() bool) {
	test.Helper()
	deadline := time.Now().Add(testTimeout)
	for !condition() {
		if time.Now().After(deadline) {
			test.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// AC-12: a client that doesn't read fills its bounded queue and is
// disconnected, while publishing never blocks and other clients keep
// getting events.
func TestClientsThatCantKeepUpAreDisconnected(test *testing.T) {
	channel, url := startChannel(test)
	slowClient := dial(test, url)
	subscribe(test, slowClient, machineOneCPU)
	otherClient := dial(test, url)
	subscribe(test, otherClient, machineTwoState)

	// The slow client stops reading. Large events fill the connection's
	// buffers, then its queue; publishing continues until the hub has
	// disconnected it.
	padding := strings.Repeat("x", 16<<10)
	deadline := time.Now().Add(testTimeout)
	for channel.subscriberCount(machineOneCPU) != 0 {
		if time.Now().After(deadline) {
			test.Fatal("the client that doesn't read is still subscribed")
		}
		if publishError := channel.Publish(machineOneCPU, map[string]string{"padding": padding}); publishError != nil {
			test.Fatal(publishError)
		}
	}

	// Its connection is gone: reading drains what was sent, then fails.
	readContext, cancelRead := context.WithTimeout(context.Background(), testTimeout)
	defer cancelRead()
	for {
		if _, _, readError := slowClient.Read(readContext); readError != nil {
			if errors.Is(readError, context.DeadlineExceeded) {
				test.Fatal("the slow client's connection is still open")
			}
			break
		}
	}

	if publishError := channel.Publish(machineTwoState, ChangeData{}); publishError != nil {
		test.Fatal(publishError)
	}
	expect(test, otherClient, eventType, machineTwoState)
}

// Event data must be a JSON object (live.schema.json); anything else is
// refused, and nothing is sent.
func TestPublishRefusesDataThatIsntAnObject(test *testing.T) {
	channel, url := startChannel(test)
	connection := dial(test, url)
	subscribe(test, connection, machineOneState)

	for _, data := range []any{nil, []int{1}, "up", 42, map[string]any{"broken": make(chan int)}} {
		if publishError := channel.Publish(machineOneState, data); publishError == nil {
			test.Errorf("Publish accepted %#v as event data", data)
		}
	}
	if publishError := channel.Publish(machineOneState, ChangeData{}); publishError != nil {
		test.Fatal(publishError)
	}
	if event := expect(test, connection, eventType, machineOneState); string(event.Data) != "{}" {
		test.Errorf("event data %s, want the struct's", event.Data)
	}
}

// countedData is event data that counts how often it is encoded.
type countedData struct {
	encodingCount *int
}

func (data countedData) MarshalJSON() ([]byte, error) {
	*data.encodingCount++
	return []byte("{}"), nil
}

// host-screens AC-4 (settled: live updates): publishing to a topic that nobody
// follows does nothing, not even encode the data.
func TestPublishWithoutSubscribersCostsNothing(test *testing.T) {
	channel, url := startChannel(test)
	connection := dial(test, url)
	subscribe(test, connection, machineOneState)

	encodingCount := 0
	for _, topic := range []Topic{machineTwoState, wholeFleet} {
		if publishError := channel.Publish(topic, countedData{&encodingCount}); publishError != nil {
			test.Fatal(publishError)
		}
	}
	if encodingCount != 0 {
		test.Errorf("events that nobody gets were encoded %d times, want 0", encodingCount)
	}
}

// host-screens AC-4 (settled: live updates): the channel closes after
// everything that publishes has stopped, so an event after that is an error.
func TestPublishRefusesEventsOnceClosed(test *testing.T) {
	channel := newTestChannel(test, slog.New(slog.DiscardHandler))
	channel.Close(context.Background())

	if publishError := channel.Publish(wholeFleet, ChangeData{}); !errors.Is(publishError, ErrClosed) {
		test.Errorf("Publish on a closed channel returned %v, want ErrClosed", publishError)
	}
}

// Closing the channel tells each client the hub is going away, and refuses
// new connections.
func TestCloseDisconnectsClientsAsGoingAway(test *testing.T) {
	channel, url := startChannel(test)
	connection := dial(test, url)
	subscribe(test, connection, machineOneState)

	closed := make(chan struct{})
	go func() {
		defer close(closed)
		channel.Close(context.Background())
	}()
	expectClosed(test, connection, websocket.StatusGoingAway)
	<-closed

	dialContext, cancelDial := context.WithTimeout(context.Background(), testTimeout)
	defer cancelDial()
	_, response, dialError := websocket.Dial(dialContext, url, nil)
	closeBody(test, response)
	if dialError == nil || response == nil || response.StatusCode != http.StatusServiceUnavailable {
		test.Fatalf("dialing a closed channel gave %v, want 503", dialError)
	}
}

// quietPeriod is how long a test watches that something doesn't happen. A
// channel that does it needs a few milliseconds.
const quietPeriod = 200 * time.Millisecond

// The first byte of each kind of frame the hub writes (RFC 6455, section 5.2).
const (
	messageFrame byte = 0x81
	closeFrame   byte = 0x88
	pingFrame    byte = 0x89
	pongFrame    byte = 0x8a
)

// heldConnection is the hub's end of a connection whose first write of a frame
// that starts with heldFrame is sent, but doesn't return until it's let go: a
// write that is under way.
type heldConnection struct {
	net.Conn
	heldFrame byte
	holdOnce  sync.Once
	// heldSignal is closed once that write is held.
	heldSignal chan struct{}
	// letGo lets it return, by closing letGoSignal.
	letGo       func()
	letGoSignal chan struct{}
	closeOnce   sync.Once
	// closeSignal is closed once the hub has closed the connection.
	closeSignal chan struct{}
}

func (connection *heldConnection) Write(data []byte) (int, error) {
	written, writeError := connection.Conn.Write(data)
	if data[0] == connection.heldFrame {
		connection.holdOnce.Do(func() {
			close(connection.heldSignal)
			<-connection.letGoSignal
		})
	}
	return written, writeError
}

func (connection *heldConnection) Close() error {
	connection.closeOnce.Do(func() { close(connection.closeSignal) })
	return connection.Conn.Close()
}

// heldConnectionWriter hands out held, around the server's connection, when the
// channel takes that over.
type heldConnectionWriter struct {
	http.ResponseWriter
	held *heldConnection
}

func (writer heldConnectionWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	connection, buffered, hijackError := http.NewResponseController(writer.ResponseWriter).Hijack()
	if hijackError != nil {
		return nil, nil, fmt.Errorf("taking over the server's connection: %w", hijackError)
	}
	writer.held.Conn = connection
	// The server may have read the client's first message already.
	return writer.held, bufio.NewReadWriter(buffered.Reader, bufio.NewWriter(writer.held)), nil
}

// dialHeld opens a client connection to channel, and holds the hub's first write
// to it of a frame that starts with heldFrame until the test lets go of it or
// ends.
func dialHeld(test *testing.T, channel *Channel, heldFrame byte) (*websocket.Conn, *heldConnection) {
	test.Helper()
	letGoSignal := make(chan struct{})
	held := &heldConnection{
		heldFrame: heldFrame, heldSignal: make(chan struct{}), letGoSignal: letGoSignal, closeSignal: make(chan struct{}),
		letGo: sync.OnceFunc(func() { close(letGoSignal) }),
	}
	client := dial(test, serveChannelWith(test, channel, func(writer http.ResponseWriter, request *http.Request) {
		channel.Serve(heldConnectionWriter{ResponseWriter: writer, held: held}, request, openSession)
	}))
	// The connection can't end before.
	test.Cleanup(held.letGo)
	return client, held
}

// awaitHeld waits until the write to hold is under way.
func (connection *heldConnection) awaitHeld(test *testing.T) {
	test.Helper()
	select {
	case <-connection.heldSignal:
	case <-time.After(testTimeout):
		test.Fatal("the hub didn't write the frame to hold")
	}
}

// AC-12: a client whose queue is full is dropped at once, whatever the hub is
// stuck writing to it: a message, a ping, the answer to its ping or the close.
func TestAStuckWriteIsCutForAClientThatCantKeepUp(test *testing.T) {
	// Before the library gives up on a ping, a pong or a close by itself.
	const atOnce = 3 * time.Second
	for name, testCase := range map[string]struct {
		heldFrame byte
		// slowCloseTimeout is the channel's: long for what is cut without it.
		slowCloseTimeout time.Duration
		// arrange subscribes the client to machineOneState and has the hub
		// write the frame to hold.
		arrange func(test *testing.T, channel *Channel, client *websocket.Conn, held *heldConnection)
	}{
		"a message": {messageFrame, time.Hour, func(test *testing.T, _ *Channel, client *websocket.Conn, _ *heldConnection) {
			// The acknowledgment is what's held.
			subscribe(test, client, machineOneState)
		}},
		"a ping": {pingFrame, time.Hour, func(test *testing.T, channel *Channel, client *websocket.Conn, held *heldConnection) {
			held.awaitHeld(test)
			// Not acknowledged: that waits for the ping.
			send(test, client, subscribeMessage(subscribeType, machineOneState))
			waitFor(test, "the subscription", func() bool { return channel.subscriberCount(machineOneState) == 1 })
		}},
		"the answer to a ping": {pongFrame, slowCloseTimeout, func(test *testing.T, _ *Channel, client *websocket.Conn, _ *heldConnection) {
			subscribe(test, client, machineOneState)
			pingContext, cancelPing := context.WithCancel(context.Background())
			var pinging sync.WaitGroup
			pinging.Go(func() {
				// It fails: the client doesn't read, so it never sees an answer.
				_ = client.Ping(pingContext)
			})
			test.Cleanup(func() {
				cancelPing()
				pinging.Wait()
			})
		}},
		"the close": {closeFrame, slowCloseTimeout, func(test *testing.T, channel *Channel, client *websocket.Conn, _ *heldConnection) {
			subscribe(test, client, machineOneState)
			// As when the queue is full between two writes: there is none to cut.
			// The acknowledgment's may not have returned, and cutting that would
			// drop the connection without a close.
			recipients, recipientsError := channel.recipientsOf(machineOneState)
			if recipientsError != nil {
				test.Fatal(recipientsError)
			}
			recipients[0].disconnect(tooSlowReason)
		}},
	} {
		test.Run(name, func(test *testing.T) {
			channel := newTestChannel(test, slog.New(slog.DiscardHandler))
			channel.slowCloseTimeout = testCase.slowCloseTimeout
			if testCase.heldFrame == pingFrame {
				channel.pingInterval = time.Millisecond
			}
			client, held := dialHeld(test, channel, testCase.heldFrame)
			testCase.arrange(test, channel, client, held)
			held.awaitHeld(test)
			// More than the queue holds and the one message being written.
			for range outboxCapacity + 2 {
				if publishError := channel.Publish(machineOneState, ChangeData{}); publishError != nil {
					test.Fatal(publishError)
				}
			}
			select {
			case <-held.closeSignal:
			case <-time.After(atOnce):
				test.Error("the hub still waits for a client that's too slow")
			}
		})
	}
}

// AC-12: a client that's too slow, but to which nothing is stuck, is still told
// why it's disconnected, as live.schema.json says.
func TestAClientThatCantKeepUpGetsTheCloseMessage(test *testing.T) {
	channel, url := startChannel(test)
	client := dial(test, url)
	subscribe(test, client, machineOneState)
	recipients, recipientsError := channel.recipientsOf(machineOneState)
	if recipientsError != nil {
		test.Fatal(recipientsError)
	}
	// As when the queue is full between two writes: there is none to cut.
	recipients[0].disconnect(tooSlowReason)
	expectClosed(test, client, websocket.StatusPolicyViolation)
}

// A client that is disconnected while the hub writes a message or a ping to it
// is still told why: the write is finished, and the close message follows it.
func TestAWriteUnderWayDoesNotCostTheCloseMessage(test *testing.T) {
	closeChannel := func(test *testing.T, channel *Channel, _ *websocket.Conn) {
		var closing sync.WaitGroup
		closing.Go(func() { channel.Close(context.Background()) })
		test.Cleanup(closing.Wait)
	}
	sendInvalid := func(test *testing.T, _ *Channel, client *websocket.Conn) { send(test, client, `{"type": "publish"}`) }
	for name, testCase := range map[string]struct {
		heldFrame  byte
		disconnect func(test *testing.T, channel *Channel, client *websocket.Conn)
		wantStatus websocket.StatusCode
	}{
		"a message, when the channel closes":      {heldFrame: messageFrame, disconnect: closeChannel, wantStatus: websocket.StatusGoingAway},
		"a ping, when the channel closes":         {heldFrame: pingFrame, disconnect: closeChannel, wantStatus: websocket.StatusGoingAway},
		"a message, when the client breaks rules": {heldFrame: messageFrame, disconnect: sendInvalid, wantStatus: websocket.StatusPolicyViolation},
		"a ping, when the client breaks rules":    {heldFrame: pingFrame, disconnect: sendInvalid, wantStatus: websocket.StatusPolicyViolation},
	} {
		test.Run(name, func(test *testing.T) {
			channel := newTestChannel(test, slog.New(slog.DiscardHandler))
			if testCase.heldFrame == pingFrame {
				channel.pingInterval = time.Millisecond
			}
			client, held := dialHeld(test, channel, testCase.heldFrame)
			if testCase.heldFrame == messageFrame {
				subscribe(test, client, machineOneState)
			}
			held.awaitHeld(test)

			testCase.disconnect(test, channel, client)
			select {
			case <-held.closeSignal:
				test.Error("the hub dropped the connection during the write")
			case <-time.After(quietPeriod):
			}
			held.letGo()
			expectClosed(test, client, testCase.wantStatus)
		})
	}
}

// deadlineRecorder is a connection that remembers its read deadline.
type deadlineRecorder struct {
	net.Conn
	readDeadline time.Time
}

func (recorder *deadlineRecorder) SetReadDeadline(deadline time.Time) error {
	recorder.readDeadline = deadline
	return recorder.Conn.SetReadDeadline(deadline)
}

// hijackableWriter hands out its connection when hijacked, as net/http's
// writer does.
type hijackableWriter struct {
	http.ResponseWriter
	connection net.Conn
}

func (writer hijackableWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return writer.connection, bufio.NewReadWriter(bufio.NewReader(writer.connection), bufio.NewWriter(writer.connection)), nil
}

// AC-12, hub-skeleton AC 12: taking over a connection clears the read
// deadline the server's ReadTimeout left on it, as http.Hijacker's contract
// leaves that to the caller. (Go's net/http happens to clear it too, so this
// is tested on the takeover itself rather than through a server.)
func TestTakingOverAConnectionClearsItsReadDeadline(test *testing.T) {
	serverEnd, clientEnd := net.Pipe()
	test.Cleanup(func() {
		if closeError := errors.Join(serverEnd.Close(), clientEnd.Close()); closeError != nil {
			test.Error(closeError)
		}
	})
	connection := &deadlineRecorder{Conn: serverEnd, readDeadline: time.Now().Add(30 * time.Second)}

	writer := &takeoverWriter{ResponseWriter: hijackableWriter{ResponseWriter: httptest.NewRecorder(), connection: connection}}
	taken, _, hijackError := writer.Hijack()
	if hijackError != nil {
		test.Fatal(hijackError)
	}
	if taken != connection || writer.taken != connection {
		test.Fatal("Hijack returned, or kept, another connection")
	}
	if !connection.readDeadline.IsZero() {
		test.Errorf("read deadline %v after taking over, want none", connection.readDeadline)
	}
}
