// Package live is the hub's live channel: the WebSocket at /api/v1/live over
// which the UI learns what changed since it loaded a page
// (docs/specs/m1/ui-shell.md). A client subscribes to topics; the parts of
// the hub where things change publish to them. There's no replay: a client
// that reconnects subscribes again and refetches over the REST API. The
// messages are api/live.schema.json. Start from NewChannel.
package live

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
	"sync"
	"syscall"
	"time"

	"github.com/coder/websocket"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"elohim/api"
	"elohim/sdk/strictjson"
)

const (
	// maxConnections caps the live connections served at once. Each open
	// page holds one, and a home lab has a handful of people.
	maxConnections = 256
	// MaxSubscriptions caps the topics one connection holds. The Overview
	// follows a few topics per host. A host page follows those of its panels:
	// package screens caps those of modules so that they and the core's fit,
	// and counts them.
	MaxSubscriptions = 256
	// maxClientMessageSize caps a client's message, in bytes. A subscribe
	// with the longest topic the schema allows is under 400.
	maxClientMessageSize = 4 << 10
	// outboxCapacity is how many messages wait for a slow client before it's
	// disconnected. A metrics batch publishes one event per series, so a
	// host page may get about 80 at once.
	outboxCapacity = 256
	// writeTimeout bounds sending one message, so a client that stops
	// reading can't hold its connection open forever.
	writeTimeout = 10 * time.Second
	// pingInterval is how often the hub pings each connection. A ping not
	// answered within pingTimeout ends the connection, so a peer that's
	// gone without closing (a sleeping laptop, a dropped network) doesn't
	// hold its slot.
	pingInterval = 30 * time.Second
	pingTimeout  = pingInterval
	// sessionCheckInterval is how often a connection's session is looked up, for
	// one that runs out or that another process ends: nothing tells the channel.
	sessionCheckInterval = 30 * time.Second
	// slowCloseTimeout bounds closing the connection of a client that's too
	// slow, or whose session has ended, so that it's gone at once also if it
	// doesn't take the close message.
	slowCloseTimeout = time.Second
)

// liveSchemaURL names live.schema.json inside the schema compiler; it appears
// in schema errors, and is never fetched.
const liveSchemaURL = "urn:elohim:api:live.schema.json"

// TopicKind is one of the M1 topic kinds, as live.schema.json spells them.
type TopicKind string

// The M1 topic kinds. All but Fleet are per machine.
const (
	// Fleet is every registered machine: one was added or removed, or
	// MachineState has an event for one or more of them, besides the changes of
	// their modules.
	Fleet TopicKind = "fleet"
	// MachineState is how a machine is shown: its name, address, port, color and
	// icon, the health that its connection gives it and the conditions behind
	// that, its update, and its modules: which are enabled, with their configs,
	// how its agent describes them, and the state of each.
	MachineState TopicKind = "machineState"
	// MetricSamples are new samples of one series of a machine, as they're
	// stored. Topic.Series names the series.
	MetricSamples TopicKind = "metricSamples"
	// ModuleEvents are the events of the modules on a machine.
	ModuleEvents TopicKind = "moduleEvents"
)

// Topic is what a subscription follows. Topics are compared whole, so a
// publisher must fill in exactly the fields its kind has: MachineID for all
// but Fleet, and Series only for MetricSamples (as namespace.name, such as
// core.cpu_usage_ratio).
type Topic struct {
	Kind      TopicKind `json:"kind"`
	MachineID string    `json:"machineId,omitempty"`
	Series    string    `json:"series,omitempty"`
}

// Message types, as live.schema.json spells them.
const (
	subscribeType    = "subscribe"
	unsubscribeType  = "unsubscribe"
	subscribedType   = "subscribed"
	unsubscribedType = "unsubscribed"
	refusedType      = "refused"
	eventType        = "event"
)

// Why the hub refuses a subscribe or unsubscribe.
const (
	unknownTopicRefusal = "The hub serves no such topic: it doesn't match the live channel's Topic schema."
)

// sessionEndedStatus is the close code of a connection whose session has ended, as
// live.schema.json has it. Codes from 4000 are for applications, and the last digits
// are those of the 401 that the API answers then.
const sessionEndedStatus websocket.StatusCode = 4401

// closeReason is why the hub ends a connection: the close code and text the
// client receives. It's an error so it can be the cause a connection's
// context is cancelled with, alone or wrapped with what led to it.
type closeReason struct {
	status websocket.StatusCode
	text   string
}

func (reason *closeReason) Error() string {
	return reason.text
}

// Why the hub ends a connection. Each text fits the 123 bytes a close
// message allows.
var (
	tooSlowReason        = &closeReason{websocket.StatusPolicyViolation, "Too slow: this connection's queue of events is full."}
	invalidMessageReason = &closeReason{websocket.StatusPolicyViolation, "A message doesn't match the live channel's schema."}
	binaryMessageReason  = &closeReason{websocket.StatusUnsupportedData, "Messages are JSON text, not binary."}
	sessionEndedReason   = &closeReason{sessionEndedStatus, "The session has ended."}
	shuttingDownReason   = &closeReason{websocket.StatusGoingAway, "The hub is shutting down."}
	internalErrorReason  = &closeReason{websocket.StatusInternalError, "The hub hit an internal error."}
)

// Channel is the live channel: its clients, what each subscribes to, and
// the publish point the rest of the hub sends changes through. It's safe for
// concurrent use. The hub creates one, serves it at /api/v1/live, and closes
// it at shutdown.
type Channel struct {
	logger         *slog.Logger
	envelopeSchema *jsonschema.Schema
	topicSchema    *jsonschema.Schema
	// maxConnections, pingInterval, pingTimeout, sessionCheckInterval and
	// slowCloseTimeout are the package constants; tests change them.
	maxConnections       int
	pingInterval         time.Duration
	pingTimeout          time.Duration
	sessionCheckInterval time.Duration
	slowCloseTimeout     time.Duration
	// closing is closed by Close, which ends every connection.
	closing chan struct{}
	// abandoning is closed when Close's context ends, which drops the
	// connections still closing without waiting for their peers.
	abandoning     chan struct{}
	abandoningOnce sync.Once
	// connections counts the connections being served, for Close to wait on.
	connections sync.WaitGroup

	// mutex guards subscribers, sessionClients, connectionCount, closed, and every
	// client's topics.
	mutex sync.Mutex
	// subscribers holds each topic's subscribed clients.
	subscribers map[Topic]map[*subscriber]struct{}
	// sessionClients holds each session's connected clients, by its ID.
	sessionClients map[string]map[*subscriber]struct{}
	// connectionCount is how many connections are being served.
	connectionCount int
	// closed is set by Close: no connection is accepted after it.
	closed bool
}

// Session is the session that a connection belongs to, and ends with.
type Session struct {
	// ID is what EndSessions knows the session by.
	ID string
	// IsOpen looks up whether the session hasn't ended yet. It must not count as
	// use of the session: a page that is only left open would keep it from going
	// idle.
	IsOpen func(ctx context.Context) (bool, error)
}

// subscriber is one connected client's subscription state.
type subscriber struct {
	// outbox holds the messages waiting to be written, in order. It's never
	// closed: the writer stops when the connection's context ends.
	outbox chan []byte
	// topics are the client's subscriptions, guarded by Channel.mutex.
	topics map[Topic]struct{}
	// disconnect ends the connection, with the reason as its cause. A message
	// being written is finished first.
	disconnect context.CancelCauseFunc
	// cutWrite drops the connection if a message or a ping is being written,
	// instead of waiting until it's finished.
	cutWrite context.CancelFunc
}

// NewChannel returns a live channel with no clients. The caller closes it
// when the hub stops. An error means the embedded message schema is broken,
// which task check catches first.
func NewChannel(logger *slog.Logger) (*Channel, error) {
	document, parseError := strictjson.Parse(api.LiveSchema())
	if parseError != nil {
		return nil, fmt.Errorf("decoding the live channel schema: %w", parseError)
	}
	compiler := jsonschema.NewCompiler()
	if addError := compiler.AddResource(liveSchemaURL, document); addError != nil {
		return nil, fmt.Errorf("loading the live channel schema: %w", addError)
	}
	envelopeSchema, compileError := compiler.Compile(liveSchemaURL + "#/$defs/ClientMessageEnvelope")
	if compileError != nil {
		return nil, fmt.Errorf("compiling the live channel schema's message envelope: %w", compileError)
	}
	topicSchema, compileTopicError := compiler.Compile(liveSchemaURL + "#/$defs/Topic")
	if compileTopicError != nil {
		return nil, fmt.Errorf("compiling the live channel schema's topic: %w", compileTopicError)
	}
	return &Channel{
		logger:               logger,
		envelopeSchema:       envelopeSchema,
		topicSchema:          topicSchema,
		maxConnections:       maxConnections,
		pingInterval:         pingInterval,
		pingTimeout:          pingTimeout,
		sessionCheckInterval: sessionCheckInterval,
		slowCloseTimeout:     slowCloseTimeout,
		closing:              make(chan struct{}),
		abandoning:           make(chan struct{}),
		subscribers:          map[Topic]map[*subscriber]struct{}{},
		sessionClients:       map[string]map[*subscriber]struct{}{},
	}, nil
}

// ErrClosed is returned by Publish once the channel is closed.
var ErrClosed = errors.New("the live channel is closed")

// Publish sends data, as an event on topic, to every client subscribed to
// it. It's the live channel's one way in: the parts of the hub that change
// machine state, store metric samples or forward module events call it as
// they do. It never blocks on a client: one whose queue is full is
// disconnected as too slow, and the others still get the event. With no
// client subscribed to topic it does nothing, so publish without asking
// whether anyone follows.
//
// data must encode as a JSON object, in the shape that live.schema.json has
// for the topic's kind (see ChangeData and MetricSamplesData). Publish returns
// an error, and sends nothing, if it doesn't. It returns ErrClosed after Close:
// stop whatever publishes before that.
func (channel *Channel) Publish(topic Topic, data any) error {
	recipients, recipientsError := channel.recipientsOf(topic)
	if recipientsError != nil || len(recipients) == 0 {
		return recipientsError
	}
	encodedData, marshalError := json.Marshal(data)
	if marshalError != nil {
		return fmt.Errorf("encoding %s event data: %w", topic.Kind, marshalError)
	}
	if !bytes.HasPrefix(encodedData, []byte("{")) {
		return fmt.Errorf("%s event data must encode as a JSON object, not %.20s", topic.Kind, encodedData)
	}
	message := encode(eventMessage{Type: eventType, Topic: topic, Data: encodedData})
	// Sends happen outside the lock; a client that unsubscribes meanwhile
	// may still get this event (live.schema.json says so).
	for _, recipient := range recipients {
		recipient.send(message)
	}
	return nil
}

// recipientsOf returns the clients subscribed to topic now, or ErrClosed.
func (channel *Channel) recipientsOf(topic Topic) ([]*subscriber, error) {
	channel.mutex.Lock()
	defer channel.mutex.Unlock()
	if channel.closed {
		return nil, ErrClosed
	}
	recipients := make([]*subscriber, 0, len(channel.subscribers[topic]))
	for recipient := range channel.subscribers[topic] {
		recipients = append(recipients, recipient)
	}
	return recipients, nil
}

// EndSessions disconnects every client of the sessions with these IDs, telling
// each that its session has ended. Call it once a session is recorded as ended:
// nothing published after it returns reaches those clients. It doesn't wait for
// their connections to close. A client that connects at the same moment is found by
// its own look at the session.
func (channel *Channel) EndSessions(sessionIDs []string) {
	channel.mutex.Lock()
	defer channel.mutex.Unlock()
	for _, sessionID := range sessionIDs {
		for client := range channel.sessionClients[sessionID] {
			client.disconnect(sessionEndedReason)
		}
	}
}

// Serve takes over request's connection as a live-channel WebSocket and
// serves it until the client leaves, is disconnected, its session ends, or the
// channel closes. It returns only then. The caller has checked the request's Origin
// and session; Serve checks the WebSocket handshake, and writes a plain HTTP error
// for one it refuses: 503 once the channel is closed or while it serves
// maxConnections connections.
func (channel *Channel) Serve(writer http.ResponseWriter, request *http.Request, session Session) {
	if !channel.admit() {
		http.Error(writer, "The live channel isn't taking connections now.", http.StatusServiceUnavailable)
		return
	}
	defer channel.release()

	// With no options, the library checks the Origin too (it must name the
	// request's own host), behind the caller's check.
	takeover := &takeoverWriter{ResponseWriter: writer}
	connection, acceptError := websocket.Accept(takeover, request, nil)
	if acceptError != nil {
		// Accept has already answered the request.
		channel.logRefusedHandshake(takeover.status, acceptError)
		return
	}
	connection.SetReadLimit(maxClientMessageSize)
	channel.serveConnection(request.Context(), connection, takeover.taken, session)
}

// refusedHandshakeReasons has why the WebSocket library refuses a handshake, by the
// status that it answers with. Its error quotes the request's headers.
var refusedHandshakeReasons = map[int]string{
	http.StatusUpgradeRequired:  "the request doesn't ask for a WebSocket",
	http.StatusBadRequest:       "the request's WebSocket version or key is wrong",
	http.StatusForbidden:        "the request comes from another origin",
	http.StatusMethodNotAllowed: "the request isn't a GET",
}

// logRefusedHandshake logs why a handshake ended with acceptError, which was answered
// with status. Of a request that was refused it logs nothing that the client sent (spec
// m2/hub-image, AC 4). A server error is the hub's own failure, and its text is too.
func (channel *Channel) logRefusedHandshake(status int, acceptError error) {
	if status >= http.StatusInternalServerError {
		channel.logger.Error("a live channel handshake failed", "error", acceptError)
		return
	}
	reason, isKnown := refusedHandshakeReasons[status]
	if !isKnown {
		reason = "other"
	}
	channel.logger.Info("refused a live channel handshake", "reason", reason)
}

// admit counts a new connection in, and reports whether it may be served:
// the channel is open and below its connection limit. A connection admitted
// is released when it ends.
func (channel *Channel) admit() bool {
	channel.mutex.Lock()
	defer channel.mutex.Unlock()
	if channel.closed || channel.connectionCount >= channel.maxConnections {
		return false
	}
	channel.connectionCount++
	channel.connections.Add(1)
	return true
}

// release counts an admitted connection out.
func (channel *Channel) release() {
	channel.mutex.Lock()
	channel.connectionCount--
	channel.mutex.Unlock()
	channel.connections.Done()
}

// Close disconnects every client, telling each the hub is going away, and
// waits for their connections to end. A peer that doesn't answer the close
// can hold its connection for the close handshake's few seconds, and one that
// doesn't read what is being written to it for up to writeTimeout; when ctx
// ends, the connections still open are dropped without waiting. Call it
// after the HTTP server has stopped taking requests: http.Server.Shutdown
// doesn't wait for connections that were taken over. Closing again only
// waits.
func (channel *Channel) Close(ctx context.Context) {
	channel.mutex.Lock()
	if !channel.closed {
		channel.closed = true
		close(channel.closing)
	}
	channel.mutex.Unlock()
	stopAbandoning := context.AfterFunc(ctx, func() {
		channel.abandoningOnce.Do(func() { close(channel.abandoning) })
	})
	defer stopAbandoning()
	channel.connections.Wait()
}

// serveConnection runs one connection: a goroutine reads the client's
// messages, another pings it and a third looks its session up, while this one
// writes the client's queue, until any of them ends the connection, or ctx (the
// request's) ends, or the session is ended, or the channel closes. Then it logs why, closes the connection with the reason,
// and drops the client's subscriptions. underlying is the network
// connection beneath connection, which Close drops when its context ends.
func (channel *Channel) serveConnection(ctx context.Context, connection *websocket.Conn, underlying net.Conn, session Session) {
	connectionContext, disconnect := context.WithCancelCause(ctx)
	defer disconnect(nil)
	// Reads, writes and pings don't end with connectionContext: cancelling one
	// closes the connection at once, even when its bytes are already sent, which
	// would cut off the close message below. Writes and pings end with cutWrite.
	callContext := context.WithoutCancel(connectionContext)
	writeContext, cutWrite := context.WithCancel(callContext)
	defer cutWrite()
	client := &subscriber{
		outbox:     make(chan []byte, outboxCapacity),
		topics:     map[Topic]struct{}{},
		disconnect: disconnect,
		cutWrite:   cutWrite,
	}
	defer channel.unsubscribeAll(client)
	channel.register(session.ID, client)
	defer channel.unregister(session.ID, client)

	// The workers all end by the time serveConnection returns: the reader
	// and pinger once the connection is closed, the watcher once closed is.
	closed := make(chan struct{})
	var workers sync.WaitGroup
	defer workers.Wait()
	defer close(closed)
	workers.Go(func() {
		channel.watchClosing(connectionContext, closed, underlying, disconnect)
	})
	workers.Go(func() {
		// Closing the connection ends the read.
		readGuarded(disconnect, func() error {
			// Once more after the client is registered: a session that ended
			// between the caller's check and that is in neither. Nothing is sent
			// before a message is read.
			if sessionError := checkSession(connectionContext, session); sessionError != nil {
				return sessionError
			}
			return channel.readMessages(callContext, connection, client)
		})
	})
	workers.Go(func() {
		disconnect(channel.checkSessionUntilDone(connectionContext, session))
	})
	workers.Go(func() {
		disconnect(channel.pingUntilDone(connectionContext, writeContext, connection))
	})
	writeMessages(connectionContext, writeContext, connection, client)
	// Stop queueing events for the client now, not after the close
	// handshake; the deferred call catches a subscribe read meanwhile.
	channel.unsubscribeAll(client)

	cause := context.Cause(connectionContext)
	channel.logDisconnect(cause)
	status, text := websocket.StatusNormalClosure, ""
	if reason, isCloseReason := errors.AsType[*closeReason](cause); isCloseReason {
		status, text = reason.status, reason.text
	}
	// The connection may already be gone (the client left, or a write was
	// cut off); either way it's closed after this, which is all that matters.
	_ = connection.Close(status, text)
}

// register makes the client one that EndSessions finds by the session's ID.
func (channel *Channel) register(sessionID string, client *subscriber) {
	channel.mutex.Lock()
	defer channel.mutex.Unlock()
	clients, found := channel.sessionClients[sessionID]
	if !found {
		clients = map[*subscriber]struct{}{}
		channel.sessionClients[sessionID] = clients
	}
	clients[client] = struct{}{}
}

// unregister undoes register, for a client whose connection has ended.
func (channel *Channel) unregister(sessionID string, client *subscriber) {
	channel.mutex.Lock()
	defer channel.mutex.Unlock()
	clients := channel.sessionClients[sessionID]
	delete(clients, client)
	if len(clients) == 0 {
		delete(channel.sessionClients, sessionID)
	}
}

// checkSessionUntilDone looks the session up every sessionCheckInterval until ctx
// ends, and returns why it stopped: what checkSession returned, or ctx's end.
func (channel *Channel) checkSessionUntilDone(ctx context.Context, session Session) error {
	ticker := time.NewTicker(channel.sessionCheckInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-ticker.C:
		}
		if sessionError := checkSession(ctx, session); sessionError != nil {
			return sessionError
		}
	}
}

// checkSession returns why the connection has to end, or nil if its session is
// still open. A session that can't be looked up counts as one that isn't.
func checkSession(ctx context.Context, session Session) error {
	isOpen, lookupError := session.IsOpen(ctx)
	if lookupError != nil {
		return fmt.Errorf("%w (looking up its session: %w)", internalErrorReason, lookupError)
	}
	if !isOpen {
		return sessionEndedReason
	}
	return nil
}

// watchClosing disconnects the client when the channel closes. Then, if
// Close's context ends before the connection has closed, or slowCloseTimeout
// passes for a client that's too slow or whose session has ended, it drops the network connection rather
// than wait on the peer: the WebSocket's own close can't be cut short once it
// has started, and neither can the answer to a client's ping, which it waits for.
func (channel *Channel) watchClosing(ctx context.Context, closed <-chan struct{}, underlying net.Conn, disconnect context.CancelCauseFunc) {
	select {
	case <-channel.closing:
		disconnect(shuttingDownReason)
	case <-ctx.Done():
	}
	var slowCloseEnd <-chan time.Time // never, but for the two that mustn't take their time
	if cause := context.Cause(ctx); errors.Is(cause, tooSlowReason) || errors.Is(cause, sessionEndedReason) {
		slowCloseEnd = time.After(channel.slowCloseTimeout)
	}
	select {
	case <-channel.abandoning:
	case <-slowCloseEnd:
	case <-closed:
		return
	}
	_ = underlying.Close() // dropping it is the point; there's no one to tell
}

// readGuarded runs read and disconnects with what it returns. A panic in
// read, which is a bug, disconnects with internalErrorReason instead of
// taking down the hub, carrying the panic and its stack for the log.
func readGuarded(disconnect context.CancelCauseFunc, read func() error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			disconnect(fmt.Errorf("%w (reading panicked: %v)\n%s", internalErrorReason, recovered, debug.Stack()))
		}
	}()
	disconnect(read())
}

// logDisconnect logs, once, why a connection ended. A shutdown isn't
// logged, and a client that closed the connection itself only at debug
// level: both are routine. The WebSocket library's errors are logged only by their
// kind: they quote what the client gave as its reason for closing (spec m2/hub-image,
// AC 4).
func (channel *Channel) logDisconnect(cause error) {
	reason, isCloseReason := errors.AsType[*closeReason](cause)
	switch {
	case reason == shuttingDownReason:
	case reason == internalErrorReason:
		channel.logger.Error("a live channel connection failed", "error", cause)
	case isCloseReason:
		channel.logger.Info("disconnected a live channel client", "cause", cause)
	case isClientClose(cause):
		channel.logger.Debug("a live channel client closed its connection")
	default:
		channel.logger.Info("a live channel connection broke", "reason", breakReason(cause))
	}
}

// breakReason returns why a connection ended that neither the hub nor the client closed
// in the normal way, in words of the hub's own.
func breakReason(cause error) string {
	switch {
	case websocket.CloseStatus(cause) != -1:
		return "the client closed it with an error, or without saying why"
	case errors.Is(cause, websocket.ErrMessageTooBig):
		return "the client sent a message that is too large"
	case errors.Is(cause, context.DeadlineExceeded):
		return "the client didn't answer or read in time"
	case errors.Is(cause, io.EOF), errors.Is(cause, net.ErrClosed), errors.Is(cause, syscall.ECONNRESET), errors.Is(cause, syscall.EPIPE):
		return "the connection was dropped"
	default:
		return "other, such as a message that breaks the WebSocket protocol"
	}
}

// isClientClose reports whether cause is the client closing the connection
// normally, as a page does when it's left.
func isClientClose(cause error) bool {
	status := websocket.CloseStatus(cause)
	return status == websocket.StatusNormalClosure || status == websocket.StatusGoingAway
}

// pingUntilDone pings the client every pingInterval until ctx ends, and
// returns why it stopped: a ping that wasn't answered within pingTimeout,
// or ctx's end. A ping under way when ctx ends goes on, within writeContext,
// until it's answered or the connection is closed.
func (channel *Channel) pingUntilDone(ctx, writeContext context.Context, connection *websocket.Conn) error {
	ticker := time.NewTicker(channel.pingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-ticker.C:
		}
		pingContext, cancelPing := context.WithTimeout(writeContext, channel.pingTimeout)
		pingError := connection.Ping(pingContext)
		cancelPing()
		if pingError != nil {
			return fmt.Errorf("pinging a live channel client: %w", pingError)
		}
	}
}

// readMessages handles the client's messages until the connection ends or
// the client breaks the protocol, and returns why it stopped.
func (channel *Channel) readMessages(ctx context.Context, connection *websocket.Conn, client *subscriber) error {
	for {
		messageType, message, readError := connection.Read(ctx)
		if readError != nil {
			return fmt.Errorf("reading from a live channel client: %w", readError)
		}
		if messageType != websocket.MessageText {
			return binaryMessageReason
		}
		request, parseError := channel.parseClientMessage(message)
		if parseError != nil {
			return fmt.Errorf("%w (%w)", invalidMessageReason, parseError)
		}
		channel.handle(client, request)
	}
}

// clientMessage is a subscribe or unsubscribe message.
type clientMessage struct {
	Type string
	// sentTopic is the topic as the client sent it, re-encoded.
	sentTopic json.RawMessage
	// isTopicValid reports whether sentTopic matches the schema's Topic, so
	// topic holds it.
	isTopicValid bool
	topic        Topic
}

// parseClientMessage checks a client's message against the schema's
// ClientMessageEnvelope, and its topic against Topic. An error means the
// message breaks the protocol; a topic that isn't valid is only marked, to
// be refused. The error is for the log, so it says nothing of what was sent,
// which may be a secret.
func (channel *Channel) parseClientMessage(message []byte) (clientMessage, error) {
	instance, parseError := strictjson.Parse(message)
	if parseError != nil {
		return clientMessage{}, errors.New("the message isn't valid JSON, or repeats a name")
	}
	if channel.envelopeSchema.Validate(instance) != nil {
		return clientMessage{}, errors.New("the message doesn't match the schema")
	}
	// The envelope schema guarantees an object with a string type and an
	// object topic.
	envelope, _ := instance.(map[string]any)
	messageType, _ := envelope["type"].(string)
	sentTopic, marshalError := json.Marshal(envelope["topic"])
	if marshalError != nil {
		// The topic holds only what JSON decoding produces, which encodes.
		return clientMessage{}, errors.New("re-encoding a topic failed")
	}
	parsed := clientMessage{Type: messageType, sentTopic: sentTopic}
	if channel.topicSchema.Validate(envelope["topic"]) != nil {
		return parsed, nil
	}
	if unmarshalError := json.Unmarshal(sentTopic, &parsed.topic); unmarshalError != nil {
		// sentTopic was just encoded from a topic that matched the schema,
		// so this is a bug.
		return clientMessage{}, errors.New("decoding a topic that matched the schema failed")
	}
	parsed.isTopicValid = true
	return parsed, nil
}

// handle carries out a client's subscribe or unsubscribe, and answers it.
func (channel *Channel) handle(client *subscriber, request clientMessage) {
	if !request.isTopicValid {
		client.send(encode(refusedMessage{Type: refusedType, Topic: request.sentTopic, Reason: unknownTopicRefusal}))
		return
	}
	switch request.Type {
	case subscribeType:
		if !channel.subscribe(client, request.topic) {
			client.send(encode(refusedMessage{
				Type:   refusedType,
				Topic:  request.topic,
				Reason: fmt.Sprintf("This connection already holds the most subscriptions it may (%d).", MaxSubscriptions),
			}))
			return
		}
		client.send(encode(acknowledgment{Type: subscribedType, Topic: request.topic}))
	case unsubscribeType:
		channel.unsubscribe(client, request.topic)
		client.send(encode(acknowledgment{Type: unsubscribedType, Topic: request.topic}))
	}
}

// subscribe adds topic to the client's subscriptions, and reports whether
// the client holds it now: false if the client is at MaxSubscriptions.
func (channel *Channel) subscribe(client *subscriber, topic Topic) bool {
	channel.mutex.Lock()
	defer channel.mutex.Unlock()
	if _, held := client.topics[topic]; held {
		return true
	}
	if len(client.topics) >= MaxSubscriptions {
		return false
	}
	client.topics[topic] = struct{}{}
	topicSubscribers, found := channel.subscribers[topic]
	if !found {
		topicSubscribers = map[*subscriber]struct{}{}
		channel.subscribers[topic] = topicSubscribers
	}
	topicSubscribers[client] = struct{}{}
	return true
}

// unsubscribe removes topic from the client's subscriptions, if it held it.
func (channel *Channel) unsubscribe(client *subscriber, topic Topic) {
	channel.mutex.Lock()
	defer channel.mutex.Unlock()
	channel.removeLocked(client, topic)
}

// unsubscribeAll removes every subscription of a client whose connection
// has ended.
func (channel *Channel) unsubscribeAll(client *subscriber) {
	channel.mutex.Lock()
	defer channel.mutex.Unlock()
	for topic := range client.topics {
		channel.removeLocked(client, topic)
	}
}

// removeLocked removes one subscription. The caller holds channel.mutex.
func (channel *Channel) removeLocked(client *subscriber, topic Topic) {
	delete(client.topics, topic)
	topicSubscribers := channel.subscribers[topic]
	delete(topicSubscribers, client)
	if len(topicSubscribers) == 0 {
		delete(channel.subscribers, topic)
	}
}

// send queues a message for the client without waiting. A client whose
// queue is full can't keep up, so it's disconnected instead.
func (subscriber *subscriber) send(message []byte) {
	select {
	case subscriber.outbox <- message:
	default:
		subscriber.disconnect(tooSlowReason)
		// What holds the queue up may take until writeTimeout.
		subscriber.cutWrite()
	}
}

// writeMessages writes the client's queued messages in order until ctx ends
// or a write fails, which disconnects the client. A write under way when ctx
// ends is finished, within writeContext; no other is begun.
func writeMessages(ctx, writeContext context.Context, connection *websocket.Conn, client *subscriber) {
	for {
		select {
		case <-ctx.Done():
			return
		case message := <-client.outbox:
			if ctx.Err() != nil { // select picks at random when ctx is done and a message waits
				return
			}
			if writeError := writeMessage(writeContext, connection, message); writeError != nil {
				client.disconnect(writeError)
				return
			}
		}
	}
}

// writeMessage writes one message within writeTimeout. A write cut off by
// ctx or the timeout closes the connection on the spot, without a close code:
// that's for a client that's too slow, or takes nothing for writeTimeout.
func writeMessage(ctx context.Context, connection *websocket.Conn, message []byte) error {
	timeoutContext, cancelTimeout := context.WithTimeout(ctx, writeTimeout)
	defer cancelTimeout()
	if writeError := connection.Write(timeoutContext, websocket.MessageText, message); writeError != nil {
		return fmt.Errorf("writing to a live channel client: %w", writeError)
	}
	return nil
}

// acknowledgment answers a subscribe ("subscribed") or unsubscribe
// ("unsubscribed").
type acknowledgment struct {
	Type  string `json:"type"`
	Topic Topic  `json:"topic"`
}

// refusedMessage answers a subscribe or unsubscribe the hub didn't carry
// out. Topic is a Topic, or the topic as sent when it isn't one.
type refusedMessage struct {
	Type   string `json:"type"`
	Topic  any    `json:"topic"`
	Reason string `json:"reason"`
}

// eventMessage carries a change on a topic.
type eventMessage struct {
	Type  string          `json:"type"`
	Topic Topic           `json:"topic"`
	Data  json.RawMessage `json:"data"`
}

// encode marshals one of the hub's own messages. They hold only strings,
// topics and already-encoded JSON, which always marshal.
func encode(message any) []byte {
	encoded, marshalError := json.Marshal(message)
	if marshalError != nil {
		panic(fmt.Sprintf("encoding a live channel message: %v", marshalError))
	}
	return encoded
}

// takeoverWriter lets websocket.Accept take over the connection, and clears
// the read deadline http.Server's ReadTimeout left on it: a live connection
// lasts as long as its page, and a deadline left set would cut it off
// (docs/specs/m1/hub-skeleton.md AC 12). It keeps the connection taken, and the
// status that Accept answers with.
type takeoverWriter struct {
	http.ResponseWriter
	// status is the last one that was written.
	status int
	// taken is the connection taken over, once Hijack has succeeded.
	taken net.Conn
}

// WriteHeader writes the answer's status, and keeps it.
func (writer *takeoverWriter) WriteHeader(status int) {
	writer.status = status
	writer.ResponseWriter.WriteHeader(status)
}

// Hijack takes over the connection through the wrapped writers, and clears
// its read deadline.
func (writer *takeoverWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	connection, buffered, hijackError := http.NewResponseController(writer.ResponseWriter).Hijack()
	if hijackError != nil {
		return nil, nil, fmt.Errorf("taking over the connection: %w", hijackError)
	}
	if deadlineError := connection.SetReadDeadline(time.Time{}); deadlineError != nil {
		return nil, nil, errors.Join(
			fmt.Errorf("clearing the read deadline: %w", deadlineError),
			connection.Close())
	}
	writer.taken = connection
	return connection, buffered, nil
}

// Unwrap lets http.ResponseController reach the writers underneath.
func (writer *takeoverWriter) Unwrap() http.ResponseWriter {
	return writer.ResponseWriter
}
