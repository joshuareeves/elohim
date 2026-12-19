package main

import (
	"context"
	"log/slog"
	"strings"
)

// agentEventID is the ID of every event the agent writes. The installer
// registers Windows' own EventCreate.exe as the source's message file, which
// has a message for each of the IDs 1 to 1000 that is only the event's text.
const agentEventID uint32 = 1

// eventHandler is the slog.Handler of the agent's log as a Windows service:
// one event per record, with the same JSON that a process of its own writes
// to standard output, except that its text holds no "%" (eventOutput). slog
// drops a handler's error, so an event that can't be written is lost and the
// agent goes on.
type eventHandler struct {
	// Each writes its records as events of one level.
	information, warning, failure slog.Handler
}

// newEventHandler returns the handler that writes the agent's log as events,
// with one output for each level an event can have.
func newEventHandler(information, warning, failure eventOutput) eventHandler {
	return eventHandler{
		information: newJSONHandler(information), warning: newJSONHandler(warning), failure: newJSONHandler(failure),
	}
}

// atLevel returns the handler for records of level: an event is an error
// from slog.LevelError, a warning from slog.LevelWarn, and otherwise
// information.
func (handler eventHandler) atLevel(level slog.Level) slog.Handler {
	switch {
	case level >= slog.LevelError:
		return handler.failure
	case level >= slog.LevelWarn:
		return handler.warning
	default:
		return handler.information
	}
}

// Enabled reports whether a record of level is logged at all.
func (handler eventHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return handler.atLevel(level).Enabled(ctx, level)
}

// Handle writes record as one event and returns the error of writing it.
func (handler eventHandler) Handle(ctx context.Context, record slog.Record) error {
	return handler.atLevel(record.Level).Handle(ctx, record)
}

// WithAttrs returns a handler that adds attributes to every record.
func (handler eventHandler) WithAttrs(attributes []slog.Attr) slog.Handler {
	return eventHandler{
		information: handler.information.WithAttrs(attributes),
		warning:     handler.warning.WithAttrs(attributes),
		failure:     handler.failure.WithAttrs(attributes),
	}
}

// WithGroup returns a handler that puts later attributes in a group.
func (handler eventHandler) WithGroup(name string) slog.Handler {
	return eventHandler{
		information: handler.information.WithGroup(name),
		warning:     handler.warning.WithGroup(name),
		failure:     handler.failure.WithGroup(name),
	}
}

// eventOutput writes one event with an ID and a text, as the methods of
// golang.org/x/sys' *eventlog.Log do. It's an io.Writer for slog's JSON
// handler, which writes each record in one call: each call becomes one event,
// without the line's end.
//
// Event Viewer would expand a "%1" in the text, such as in an IPv6 address
// with a zone, so every "%" is written as its JSON escape. In a record's JSON
// it only occurs inside strings, so the text decodes to the same values.
type eventOutput func(eventID uint32, text string) error

func (output eventOutput) Write(line []byte) (int, error) {
	text := strings.ReplaceAll(strings.TrimSuffix(string(line), "\n"), "%", `\u0025`)
	if writeError := output(agentEventID, text); writeError != nil {
		return 0, writeError
	}
	return len(line), nil
}
