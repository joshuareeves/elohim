package history

import (
	"context"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"elohim/internal/shared/agentprotocol"
)

// AC-4: the bounds on a timestamp, at the millisecond, and for the extremes
// an untrusted one can have. What is dropped leaves nothing behind.
func TestWriteDropsSamplesOutsideTheTimeBounds(test *testing.T) {
	now := testStart.UnixMilli()
	const dayMilliseconds = 24 * 60 * 60 * 1000
	for name, testCase := range map[string]struct {
		timestamp int64
		want      Drops
	}{
		"now":                         {now, Drops{}},
		"exactly 24 hours old":        {now - dayMilliseconds, Drops{}},
		"a millisecond over 24 hours": {now - dayMilliseconds - 1, Drops{TooOldCount: 1}},
		"exactly 60 seconds ahead":    {now + 60_000, Drops{}},
		"a millisecond over a minute": {now + 60_001, Drops{TooFarAheadCount: 1}},
		"zero":                        {0, Drops{TooOldCount: 1}},
		"the smallest timestamp":      {math.MinInt64, Drops{TooOldCount: 1}},
		"the largest timestamp":       {math.MaxInt64, Drops{TooFarAheadCount: 1}},
		"one sent in seconds":         {now / 1000, Drops{TooOldCount: 1}},
		"one sent in microseconds":    {now * 1000, Drops{TooFarAheadCount: 1}},
	} {
		test.Run(name, func(test *testing.T) {
			store := newTestStore(test)
			sample := &agentprotocol.MetricSample{Namespace: "core", Name: "load_average", TimestampUnixMilliseconds: testCase.timestamp, Value: 2}

			if drops := store.write(test, testMachineID, sample); drops != testCase.want {
				test.Errorf("dropped %+v, want %+v", drops, testCase.want)
			}

			wantRows := 1
			if testCase.want != (Drops{}) {
				wantRows = 0
			}
			for _, query := range []string{
				"SELECT COUNT(*) FROM series", "SELECT COUNT(*) FROM samples",
				"SELECT COUNT(*) FROM one_minute_buckets", "SELECT COUNT(*) FROM ten_minute_buckets",
			} {
				if rows := store.count(test, query); rows != wantRows {
					test.Errorf("%s gives %d, want %d", query, rows, wantRows)
				}
			}
		})
	}
}

// AC-4: the time that counts is the hub's when the batch is stored.
func TestWriteJudgesAgeByTheHubClock(test *testing.T) {
	store := newTestStore(test)
	sample := sampleAt("load_average", testStart.Add(-24*time.Hour), 1)
	store.clock.advance(time.Millisecond)
	if drops := store.write(test, testMachineID, sample); drops != (Drops{TooOldCount: 1}) {
		test.Errorf("dropped %+v, want the sample too old by the advanced clock", drops)
	}
}

// AC-4: a repeat of a stored (series, timestamp) is dropped, within a batch
// and later, also with another value: the first one stays. Another sample in
// the same second of Unix time is too frequent, however close the next
// second is.
func TestWriteDropsRepeatsAndSecondSamplesInASecond(test *testing.T) {
	store := newTestStore(test)
	second := testStart.Truncate(time.Second)
	first := sampleAt("load_average", second.Add(400*time.Millisecond), 1)

	drops := store.write(test, testMachineID, first, sampleAt("load_average", second.Add(400*time.Millisecond), 7))
	if drops != (Drops{RepeatedCount: 1}) {
		test.Errorf("a repeat within the batch dropped %+v, want it repeated", drops)
	}
	drops = store.write(test, testMachineID, first,
		sampleAt("load_average", second, 2), sampleAt("load_average", second.Add(999*time.Millisecond), 3),
		sampleAt("load_average", second.Add(-time.Millisecond), 4), sampleAt("load_average", second.Add(time.Second), 5))
	if drops != (Drops{RepeatedCount: 1, TooFrequentCount: 2}) {
		test.Errorf("dropped %+v, want one repeated and both others in its second too frequent", drops)
	}

	want := []storedSample{
		{"machine-1 core.load_average{}", second.UnixMilli() - 1, 4},
		{"machine-1 core.load_average{}", second.UnixMilli() + 400, 1},
		{"machine-1 core.load_average{}", second.UnixMilli() + 1000, 5},
	}
	if samples := store.storedSamples(test); !reflect.DeepEqual(samples, want) {
		test.Errorf("stored %v, want %v", samples, want)
	}
}

// AC-4: a sample that could be dropped for several reasons gets the first:
// age before the series limit, and that before the stored samples.
func TestWriteGivesOneReasonPerSample(test *testing.T) {
	store := newTestStore(test)
	store.write(test, testMachineID, numberedSamples(testStart, 0, agentprotocol.MaximumSeriesPerAgent)...)

	drops := store.write(test, testMachineID,
		sampleAt("new_series", testStart.Add(-25*time.Hour), 1),
		sampleAt("new_series", testStart.Add(time.Hour), 1),
		sampleAt("new_series", testStart, 1),
		sampleAt("new_series", testStart, 1),
		numberedSamples(testStart, 0, 1)[0],
		numberedSamples(testStart.Add(time.Millisecond), 0, 1)[0],
	)

	want := Drops{TooOldCount: 1, TooFarAheadCount: 1, OverSeriesLimitCount: 2, RepeatedCount: 1, TooFrequentCount: 1}
	if drops != want {
		test.Errorf("dropped %+v, want %+v", drops, want)
	}
}

// host-screens AC-9 (settled: live updates): Write says which samples it
// stored, in the batch's order, so that only those are published.
func TestWriteReturnsTheStoredSamples(test *testing.T) {
	store := newTestStore(test)
	first, second, other := sampleAt("load_average", testStart, 1), sampleAt("load_average", testStart.Add(time.Second), 2), sampleAt("uptime_seconds", testStart, 3)

	stored, _, writeError := store.Write(context.Background(), testMachineID, samplesOf(
		second, sampleAt("load_average", testStart.Add(-25*time.Hour), 4), first, sampleAt("load_average", testStart, 5), other))

	if writeError != nil || !reflect.DeepEqual(stored, samplesOf(second, first, other)) {
		test.Errorf("Write returned %v as stored (%v), want the three it stored", stored, writeError)
	}
}

// numberedSamples is a sample at sampleTime of each of the series core.disk
// labelled with a number from first up to and excluding end.
func numberedSamples(sampleTime time.Time, first, end int) []*agentprotocol.MetricSample {
	samples := make([]*agentprotocol.MetricSample, 0, end-first)
	for number := first; number < end; number++ {
		samples = append(samples, &agentprotocol.MetricSample{
			Namespace: "core", Name: "disk", Labels: map[string]string{"number": fmt.Sprint(number)},
			TimestampUnixMilliseconds: sampleTime.UnixMilli(), Value: float64(number),
		})
	}
	return samples
}

// AC-5: a machine gets 500 series, in the order its samples arrive. Samples
// of a 501st are dropped, those of the 500 and of other machines aren't.
func TestWriteLimitsTheSeriesOfAMachine(test *testing.T) {
	store := newTestStore(test)
	if drops := store.write(test, testMachineID, numberedSamples(testStart, 0, 499)...); drops != (Drops{}) {
		test.Fatalf("the first 499 series dropped %+v, want nothing", drops)
	}

	drops := store.write(test, testMachineID, numberedSamples(testStart, 499, 502)...)
	if drops != (Drops{OverSeriesLimitCount: 2}) {
		test.Errorf("one place for three new series dropped %+v, want two over the limit", drops)
	}
	earlier := testStart.Add(-15 * time.Second)
	drops = store.write(test, testMachineID, numberedSamples(earlier, 498, 501)...)
	if drops != (Drops{OverSeriesLimitCount: 1}) {
		test.Errorf("dropped %+v, want the first of the three to have got the last place", drops)
	}
	if drops := store.write(test, "machine-2", numberedSamples(testStart, 0, 500)...); drops != (Drops{}) {
		test.Errorf("another machine's 500 series dropped %+v, want nothing", drops)
	}
	if count := store.count(test, "SELECT COUNT(*) FROM series WHERE machine_id = ?", testMachineID); count != 500 {
		test.Errorf("%d series stored, want 500", count)
	}
}

// AC-4, AC-5: what makes a series is its machine, namespace, name and
// labels, whatever the labels' order and whether none are nil or empty.
func TestWriteTellsSeriesApart(test *testing.T) {
	store := newTestStore(test)
	sample := func(namespace, name string, labels map[string]string) *agentprotocol.MetricSample {
		return &agentprotocol.MetricSample{Namespace: namespace, Name: name, Labels: labels, TimestampUnixMilliseconds: testStart.UnixMilli(), Value: 1}
	}
	distinctSamples := []*agentprotocol.MetricSample{
		sample("core", "used", nil),
		sample("core", "free", nil),
		sample("docker", "used", nil),
		sample("core", "used", map[string]string{"mount": "/", "device": "sda"}),
		sample("core", "used", map[string]string{"mount": "/"}),
		sample("core", "used", map[string]string{"mount": "/ "}),
		sample("core", "used", map[string]string{"mount": "/É"}),
		sample("core", "used", map[string]string{"mount": "/E\u0301"}),
	}
	if drops := store.write(test, testMachineID, distinctSamples...); drops != (Drops{}) {
		test.Errorf("distinct series dropped %+v, want nothing", drops)
	}
	if drops := store.write(test, "machine-2", distinctSamples...); drops != (Drops{}) {
		test.Errorf("another machine's series dropped %+v, want nothing", drops)
	}

	sameSeriesSamples := []*agentprotocol.MetricSample{
		sample("core", "used", map[string]string{}),
		sample("core", "used", map[string]string{"device": "sda", "mount": "/"}),
	}
	if drops := store.write(test, testMachineID, sameSeriesSamples...); drops != (Drops{RepeatedCount: 2}) {
		test.Errorf("series stored before dropped %+v, want both repeated", drops)
	}
}

// AC-5: the text a label set is stored as is the same in every hub version.
// Were it to change, for example with a new Go release, every stored series
// would start anew beside its old self.
func TestLabelsTextNeverChanges(test *testing.T) {
	text, encodeError := labelsText(map[string]string{
		"b": `quote " backslash \ slash /`, "a": "<&> é \U0001F4BE \u2028", "_c": "'",
	})
	want := `{"_c":"'","a":"\u003c\u0026\u003e é ` + "\U0001F4BE" + ` \u2028","b":"quote \" backslash \\ slash /"}`
	if encodeError != nil || text != want {
		test.Errorf("labels stored as %s (%v), want %s", text, encodeError, want)
	}
}

// AC-9: a batch that fails part-way leaves nothing: not the samples before
// the failure, nor the raw sample and bucket written just before it.
func TestWriteStoresABatchWholeOrNotAtAll(test *testing.T) {
	store := newTestStore(test)
	store.execute(test, `
		CREATE TRIGGER refuse BEFORE INSERT ON ten_minute_buckets WHEN new.minimum = 13
		BEGIN SELECT RAISE(ABORT, 'refused by the test'); END`)

	stored, drops, writeError := store.Write(context.Background(), testMachineID, samplesOf(
		sampleAt("load_average", testStart, 1), sampleAt("load_average", testStart, 1), sampleAt("uptime_seconds", testStart, 13)))

	if writeError == nil || !strings.Contains(writeError.Error(), "refused by the test") || drops != (Drops{}) || len(stored) != 0 {
		test.Errorf("Write returned %v as stored, %+v and %v, want none, no drops and the failure", stored, drops, writeError)
	}
	for _, query := range []string{
		"SELECT COUNT(*) FROM series", "SELECT COUNT(*) FROM samples",
		"SELECT COUNT(*) FROM one_minute_buckets", "SELECT COUNT(*) FROM ten_minute_buckets",
	} {
		if rows := store.count(test, query); rows != 0 {
			test.Errorf("%s gives %d after a failed batch, want 0", query, rows)
		}
	}
}
