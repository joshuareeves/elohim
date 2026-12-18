// Package repeatedevent decides what is logged of something that can happen
// to metric batch after metric batch, so that neither a broken setup nor a
// hostile peer can fill the log. Agent and hub share it.
package repeatedevent

import (
	"log/slog"
	"time"
)

// Interval is the least time between two log lines that count an event that
// keeps happening, and how long it must not have happened to have ended.
const Interval = time.Minute

// Line is a line about metric batches to write once no lock is held.
type Line struct {
	// IsWarning is whether it says that something is wrong, rather than that
	// it no longer is.
	IsWarning bool
	Message   string
	// BatchCount is how many batches the line is about.
	BatchCount int
}

// WriteLines writes lines to logger, in order. It is apart from Record so
// that an event guarded by a lock can be logged after the lock is released.
func WriteLines(logger *slog.Logger, lines []Line) {
	for _, line := range lines {
		if line.IsWarning {
			logger.Warn(line.Message, "batches", line.BatchCount)
		} else {
			logger.Info(line.Message, "batches", line.BatchCount)
		}
	}
}

// Event decides what is logged of something that can happen to batch after
// batch: a warning when it starts, the count at most once a minute while it
// goes on, and one line once it hasn't happened for a minute. That minute
// keeps an event that skips a batch now and then from logging a start and an
// end each time.
//
// Set the messages; the rest starts at zero. It isn't safe for concurrent
// use.
type Event struct {
	StartMessage, ContinueMessage, EndMessage string

	// totalCount is how many batches it happened to since it started; 0
	// while it isn't going on.
	totalCount int
	// unreportedCount is how many of them no line has counted.
	unreportedCount int
	// lastOccurrence is when it happened last.
	lastOccurrence time.Time
	// lastReport is when a line was last written.
	lastReport time.Time
}

// Record counts that at now it happened to batchCount more batches, and
// returns the line to log, if any. Call it with 0 as well whenever it could
// have happened and didn't, which is how the end is noticed.
func (event *Event) Record(batchCount int, now time.Time) []Line {
	wasGoingOn := event.totalCount > 0
	if batchCount == 0 {
		if !wasGoingOn || now.Sub(event.lastOccurrence) < Interval {
			return nil
		}
		endLine := Line{Message: event.EndMessage, BatchCount: event.totalCount}
		event.totalCount = 0
		event.unreportedCount = 0
		return []Line{endLine}
	}

	event.totalCount += batchCount
	event.unreportedCount += batchCount
	event.lastOccurrence = now
	if wasGoingOn && now.Sub(event.lastReport) < Interval {
		return nil
	}
	countLine := Line{IsWarning: true, Message: event.StartMessage, BatchCount: event.unreportedCount}
	if wasGoingOn {
		countLine.Message = event.ContinueMessage
	}
	event.unreportedCount = 0
	event.lastReport = now
	return []Line{countLine}
}
