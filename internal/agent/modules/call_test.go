package modules

import (
	"context"
	"errors"
	"testing"
	"time"
)

// deadlineContext is a context with a deadline whose timer hasn't run, though
// the deadline may have passed.
type deadlineContext struct {
	context.Context
	deadline time.Time
}

func (deadlineContext deadlineContext) Deadline() (time.Time, bool) {
	return deadlineContext.deadline, true
}

// AC-5: a call that comes back once its deadline has passed is late, also
// before its context's timer has run. Out of process, gRPC on the module's
// side ends a hung call at the same deadline, and its error could arrive
// first: the module would then count as having answered with an error, and hang
// on.
func TestACallThatEndsAtItsDeadlineIsLate(test *testing.T) {
	for name, testCase := range map[string]struct {
		deadline time.Time
		wantLate bool
	}{
		"the deadline has passed": {deadline: time.Now().Add(-time.Millisecond), wantLate: true},
		"in time":                 {deadline: time.Now().Add(time.Hour)},
	} {
		outcomes := make(chan outcome[struct{}], 1)
		outcomes <- outcome[struct{}]{callError: errors.New("deadline exceeded")}
		_, isLate, isAbandoned := awaitCall(deadlineContext{Context: context.Background(), deadline: testCase.deadline}, outcomes)
		if isLate != testCase.wantLate || isAbandoned {
			test.Errorf("%s: late %t, abandoned %t; want late %t", name, isLate, isAbandoned, testCase.wantLate)
		}
	}
}
