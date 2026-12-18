package agent

import (
	"log/slog"
	"time"
)

// repeatedEventInterval is the least time between two log lines that count
// an event that keeps happening, and how long it must not have happened to
// have ended.
const repeatedEventInterval = time.Minute

// logLine is a line about metric batches to write once no lock is held.
type logLine struct {
	// isWarning is whether it says that something is wrong, rather than that
	// it no longer is.
	isWarning bool
	message   string
	// batchCount is how many batches the line is about.
	batchCount int
}

// writeLines writes lines to logger, in order.
func writeLines(logger *slog.Logger, lines []logLine) {
	for _, line := range lines {
		if line.isWarning {
			logger.Warn(line.message, "batches", line.batchCount)
		} else {
			logger.Info(line.message, "batches", line.batchCount)
		}
	}
}

// repeatedEvent decides what is logged of something that can happen to
// batch after batch: a warning when it starts, the count at most once a
// minute while it goes on, and one line once it hasn't happened for a
// minute. That minute keeps an event that skips a batch now and then from
// logging a start and an end each time.
//
// Set the messages; the rest starts at zero. It isn't safe for concurrent
// use.
type repeatedEvent struct {
	startMessage, continueMessage, endMessage string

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

// record counts that at now it happened to batchCount more batches, and
// returns the line to log, if any. Call it with 0 as well whenever it could
// have happened and didn't, which is how the end is noticed.
func (event *repeatedEvent) record(batchCount int, now time.Time) []logLine {
	wasGoingOn := event.totalCount > 0
	if batchCount == 0 {
		if !wasGoingOn || now.Sub(event.lastOccurrence) < repeatedEventInterval {
			return nil
		}
		endLine := logLine{message: event.endMessage, batchCount: event.totalCount}
		event.totalCount = 0
		event.unreportedCount = 0
		return []logLine{endLine}
	}

	event.totalCount += batchCount
	event.unreportedCount += batchCount
	event.lastOccurrence = now
	if wasGoingOn && now.Sub(event.lastReport) < repeatedEventInterval {
		return nil
	}
	countLine := logLine{isWarning: true, message: event.startMessage, batchCount: event.unreportedCount}
	if wasGoingOn {
		countLine.message = event.continueMessage
	}
	event.unreportedCount = 0
	event.lastReport = now
	return []logLine{countLine}
}
