package repeatedevent_test

import (
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"elohim/internal/shared/repeatedevent"
)

// m1/metrics-collection AC-10 and m1/metrics-store AC-3 (settled: logging):
// an event logs one warning when it starts, a count at most once a minute
// while it goes on, and one line when it has stopped, all by the caller's
// clock.
func TestRepeatedEventIsLoggedAtMostOnceAMinute(test *testing.T) {
	const betweenBatches = 15 * time.Second
	now := time.Date(2026, time.March, 14, 15, 33, 21, 0, time.UTC)
	output := &strings.Builder{}
	logger := slog.New(slog.NewTextHandler(output, &slog.HandlerOptions{
		ReplaceAttr: func(_ []string, attribute slog.Attr) slog.Attr {
			if attribute.Key == slog.TimeKey {
				return slog.Attr{}
			}
			return attribute
		},
	}))
	event := repeatedevent.Event{StartMessage: "start", ContinueMessage: "continue", EndMessage: "end"}
	record := func(batchCount int) { repeatedevent.WriteLines(logger, event.Record(batchCount, now)) }
	wantLogged := func(want ...string) {
		test.Helper()
		wantedText := ""
		if len(want) > 0 {
			wantedText = strings.Join(want, "\n") + "\n"
		}
		if output.String() != wantedText {
			test.Errorf("logged:\n%swant:\n%s", output.String(), wantedText)
		}
	}
	line := func(level, message string, batchCount int) string {
		return fmt.Sprintf("level=%s msg=%s batches=%d", level, message, batchCount)
	}
	start := line("WARN", "start", 2)
	firstCount := line("WARN", "continue", 4)
	end := line("INFO", "end", 7)

	record(0)
	wantLogged()
	record(2)
	wantLogged(start)
	for range 3 { // 45 seconds
		now = now.Add(betweenBatches)
		record(1)
	}
	wantLogged(start)
	now = now.Add(betweenBatches)
	record(1)
	wantLogged(start, firstCount)

	// One batch without it isn't its end, so it doesn't start again.
	now = now.Add(betweenBatches)
	record(0)
	now = now.Add(betweenBatches)
	record(1)
	now = now.Add(repeatedevent.Interval - time.Second)
	record(0)
	wantLogged(start, firstCount)
	now = now.Add(time.Second)
	record(0)
	record(0)
	wantLogged(start, firstCount, end)

	now = now.Add(time.Second)
	record(2)
	wantLogged(start, firstCount, end, start)
}
