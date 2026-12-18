package collector

import (
	"errors"
	"io/fs"
	"log/slog"
)

// sourceFailures logs each source that can't be read once, until it can be
// read again. It remembers only the sources that failed in the last
// collection.
type sourceFailures struct {
	logger *slog.Logger
	// failedBefore are the sources that failed in the collection before this
	// one, failedNow those that failed in this one.
	failedBefore, failedNow map[string]struct{}
}

func newSourceFailures(logger *slog.Logger) *sourceFailures {
	return &sourceFailures{logger: logger, failedBefore: map[string]struct{}{}, failedNow: map[string]struct{}{}}
}

// report logs that source, a path on the host or the name of what was asked
// for, couldn't be read, unless that was logged and it hasn't been read since.
func (failures *sourceFailures) report(source string, failure error) {
	_, isKnown := failures.failedBefore[source]
	_, isRepeated := failures.failedNow[source]
	failures.failedNow[source] = struct{}{}
	if isKnown || isRepeated {
		return
	}
	// The source says which file it was. The error's own path is sometimes
	// that one, and sometimes has the host root before it.
	if pathError := (*fs.PathError)(nil); errors.As(failure, &pathError) {
		failure = pathError.Err
	}
	// Escaped, because others can choose a mount's path.
	failures.logger.Warn("reading a source of metrics failed: its series are missing until it can be read",
		"source", shortened(escaped(source)), "error", failure)
}

// endCollection forgets the sources that could be read in this collection.
func (failures *sourceFailures) endCollection() {
	failures.failedBefore, failures.failedNow = failures.failedNow, map[string]struct{}{}
}
