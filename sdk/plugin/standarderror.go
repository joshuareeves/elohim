package plugin

import (
	"bytes"
	"log/slog"
	"time"
)

// maximumLogLineSize is how much of each line a module's process writes to
// its standard error the agent's log keeps.
const maximumLogLineSize = 1 << 10

// The rate limit on a module's lines in the agent's log: a token bucket of
// logLineBurst lines, refilled at logLinesPerSecond, so a module that floods
// its standard error can't flood the agent's log.
const (
	logLineBurst      = 20
	logLinesPerSecond = 5
)

// standardErrorLog logs each line a module's process writes to its standard
// error, cut to maximumLogLineSize bytes, as a field of a log entry that
// names the module: the text is the module's, so it never becomes a log
// message. Lines past the rate limit are dropped, and counted in an entry
// before the next line logged. go-plugin writes to it from one goroutine, so
// it isn't safe for concurrent use.
type standardErrorLog struct {
	logger   *slog.Logger
	moduleID string
	now      func() time.Time
	// line is the start of the line being written.
	line []byte
	// tokens are the lines that may be logged now, as of refilled.
	tokens   float64
	refilled time.Time
	// dropped counts the lines dropped since the last one logged.
	dropped int
}

// newStandardErrorLog returns the log of moduleID's standard error, written
// to logger, with a full bucket at now().
func newStandardErrorLog(logger *slog.Logger, moduleID string, now func() time.Time) *standardErrorLog {
	return &standardErrorLog{logger: logger, moduleID: moduleID, now: now, tokens: logLineBurst, refilled: now()}
}

// Write logs every line text completes and keeps the start of the next.
// It never fails.
func (log *standardErrorLog) Write(text []byte) (int, error) {
	remaining := text
	for len(remaining) > 0 {
		lineEnd := bytes.IndexByte(remaining, '\n')
		if lineEnd < 0 {
			log.keep(remaining)
			break
		}
		log.keep(remaining[:lineEnd])
		log.logLine()
		log.line = log.line[:0]
		remaining = remaining[lineEnd+1:]
	}
	return len(text), nil
}

// keep adds part to the line, as far as maximumLogLineSize allows.
func (log *standardErrorLog) keep(part []byte) {
	if room := maximumLogLineSize - len(log.line); len(part) > room {
		part = part[:room]
	}
	log.line = append(log.line, part...)
}

// logLine logs the line if the rate limit allows it, after the count of the
// lines dropped before it, and otherwise counts it.
func (log *standardErrorLog) logLine() {
	current := log.now()
	log.tokens = min(logLineBurst, log.tokens+current.Sub(log.refilled).Seconds()*logLinesPerSecond)
	log.refilled = current
	if log.tokens < 1 {
		log.dropped++
		return
	}
	log.tokens--
	if log.dropped > 0 {
		log.logger.Warn("module output dropped: over the rate limit", "module", log.moduleID, "droppedLines", log.dropped)
		log.dropped = 0
	}
	log.logger.Info("module output", "module", log.moduleID, "line", string(log.line))
}
