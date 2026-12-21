package machines

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"elohim/internal/hub/history"
	"elohim/internal/hub/live"
)

// Tests for spec m1/host-screens, "Live updates (d)": which machines are
// published as changed, and when. Each runs in a synctest bubble, where the
// time between two comparisons passes at once. The clock the machines are
// judged by is the registry's own, which the tests move by hand.

// recordingPublisher is a live.Publisher that remembers its topics.
type recordingPublisher struct {
	// publishError is what every Publish fails with, if set.
	publishError error

	mutex  sync.Mutex // guards topics
	topics []string
}

func (publisher *recordingPublisher) Publish(topic live.Topic, data any) error {
	publisher.mutex.Lock()
	defer publisher.mutex.Unlock()
	name := string(topic.Kind)
	if topic.MachineID != "" {
		name += " " + topic.MachineID
	}
	if data != (live.ChangeData{}) {
		name += " with data"
	}
	publisher.topics = append(publisher.topics, name)
	return publisher.publishError
}

// take returns the topics published since the last call, sorted.
func (publisher *recordingPublisher) take() []string {
	publisher.mutex.Lock()
	defer publisher.mutex.Unlock()
	topics := publisher.topics
	publisher.topics = nil
	slices.Sort(topics)
	return topics
}

// changesOf returns what is published when just these machines changed.
func changesOf(machineIDs ...string) []string {
	topics := make([]string, 0, len(machineIDs)+1)
	for _, machineID := range machineIDs {
		topics = append(topics, "machineState "+machineID)
	}
	topics = append(topics, "fleet")
	slices.Sort(topics)
	return topics
}

// watchedRegistry is a registry whose changes are being published. Change what
// the comparisons read only in change.
type watchedRegistry struct {
	testRegistry
	publisher *recordingPublisher
	// mutex is held by change, and taken at the start of each comparison.
	mutex sync.Mutex
	// releaseVersion is the hub's release, "" for none.
	releaseVersion string
	// stop ends the publishing and returns once it has ended.
	stop func()
}

// watch starts publishing the changes of registry, in a bubble.
func watch(test *testing.T, registry testRegistry) *watchedRegistry {
	test.Helper()
	watchContext, cancelWatch := context.WithCancel(context.Background())
	watched := &watchedRegistry{testRegistry: registry, publisher: &recordingPublisher{}}
	var publishing sync.WaitGroup
	publishing.Go(func() {
		registry.PublishChanges(watchContext, watched.publisher, func() string {
			watched.mutex.Lock()
			defer watched.mutex.Unlock()
			return watched.releaseVersion
		})
	})
	watched.stop = func() {
		cancelWatch()
		publishing.Wait()
	}
	test.Cleanup(watched.stop)
	synctest.Wait()
	return watched
}

// change runs a change of what the comparisons read, while none reads.
func (registry *watchedRegistry) change(run func()) {
	synctest.Wait()
	registry.mutex.Lock()
	defer registry.mutex.Unlock()
	run()
}

// check waits for the next comparison and compares what it published with want.
func (registry *watchedRegistry) check(test *testing.T, after string, want []string) {
	test.Helper()
	time.Sleep(comparisonInterval)
	synctest.Wait()
	if topics := registry.publisher.take(); !slices.Equal(topics, want) {
		test.Errorf("after %s, %q are published, want %q", after, topics, want)
	}
}

// Every change of what a machine is shown with has one event on the machine's
// own topic and one for the fleet, without data, and other machines have none.
func TestChangesOfMachinesArePublished(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		registry := newTestRegistry(test)
		nasID := registry.mustEnroll(test, "NAS")
		registry.reportVersion(test, nasID, "0.2.0")
		otherID := registry.mustEnroll(test, "Other")
		watched := watch(test, registry)
		if topics := watched.publisher.take(); !slices.Equal(topics, changesOf(nasID, otherID)) {
			test.Errorf("the first look publishes %q, want every machine and the fleet", topics)
		}
		watched.check(test, "no change", nil)

		name, color, icon := "Storage", ChipColor("magenta"), IconChange{Icon: IconWindows}
		watched.change(func() { registry.mustChange(test, nasID, Change{DisplayName: &name}) })
		watched.check(test, "another name", changesOf(nasID))
		watched.change(func() { registry.mustChange(test, nasID, Change{ChipColor: &color}) })
		watched.check(test, "another color", changesOf(nasID))
		watched.change(func() { registry.mustChange(test, nasID, Change{IconOverride: &icon}) })
		watched.check(test, "another icon", changesOf(nasID))
		// Its connection moves with it here, so its health stays what it was.
		address, port := "nas.example", 7500
		watched.change(func() { registry.mustChange(test, nasID, Change{Address: &address}) })
		watched.check(test, "another address", changesOf(nasID))
		watched.change(func() { registry.mustChange(test, nasID, Change{Port: &port}) })
		watched.check(test, "another port", changesOf(nasID))

		watched.change(func() {
			registry.execute(test, "UPDATE machines SET clock_offset_milliseconds = 60000 WHERE id = ?", nasID)
		})
		watched.check(test, "a warning", changesOf(nasID))
		watched.change(func() {
			registry.dialer.metricCounts = map[string]MetricCounts{
				nasID: {RejectedBatches: map[MetricRejectionReason]MetricCount{RejectionEmptyBatch: {Count: 1, LastAt: registry.clock.current}}},
			}
		})
		watched.check(test, "another condition with the same health", changesOf(nasID))

		watched.change(func() { watched.releaseVersion = "0.3.0" })
		watched.check(test, "a release to update to", changesOf(nasID))
		watched.change(func() { watched.releaseVersion = "0.4.0" })
		watched.check(test, "another release to update to, with the same conditions", changesOf(nasID))
		watched.change(func() { registry.mustRequest(test, nasID, "0.4.0") })
		watched.check(test, "a request to update", changesOf(nasID))

		watched.change(func() {
			registry.dialer.connections[nasID], registry.dialer.connections[otherID] = ConnectionNone, ConnectionNone
		})
		watched.check(test, "both connections ended", changesOf(nasID, otherID))

		var addedID string
		watched.change(func() { addedID = registry.mustRegister(test, "added.example", 7475, "Added").MachineID })
		watched.check(test, "a machine was added", changesOf(addedID))
		watched.change(func() { registry.execute(test, "DELETE FROM machines WHERE id = ?", addedID) })
		watched.check(test, "a machine was removed", changesOf(addedID))
		watched.check(test, "no change", nil)
	})
}

// AC-1 of m1/settings-screens: a machine is published when it gets a zone or
// leaves it, when its zone is renamed, marked as exposed or deleted, and not when
// another zone is.
func TestChangesOfZonesArePublished(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		registry := newTestRegistry(test)
		nasID := registry.mustEnroll(test, "NAS")
		registry.mustEnroll(test, "Other")
		registry.addZone(test, "dmzid", "DMZ")
		registry.addZone(test, "labid", "Lab")
		// Alike but for its ID.
		registry.execute(test, "INSERT INTO zones (id, name, name_key, exposed) VALUES ('dmzid2', 'DMZ', 'another key', 0)")
		watched := watch(test, registry)
		watched.publisher.take()

		watched.change(func() { registry.mustChange(test, nasID, Change{Zone: &ZoneChange{ID: "dmzid"}}) })
		watched.check(test, "it got a zone", changesOf(nasID))
		watched.change(func() { registry.execute(test, "UPDATE zones SET name = 'Perimeter' WHERE id = 'dmzid'") })
		watched.check(test, "its zone was renamed", changesOf(nasID))
		watched.change(func() { registry.execute(test, "UPDATE zones SET exposed = 1 WHERE id = 'dmzid'") })
		watched.check(test, "its zone was marked as exposed", changesOf(nasID))
		watched.change(func() { registry.execute(test, "UPDATE zones SET name = 'Attic', exposed = 1 WHERE id = 'labid'") })
		watched.check(test, "another zone changed", nil)
		watched.change(func() { registry.execute(test, "UPDATE zones SET name = 'DMZ', exposed = 0 WHERE id = 'dmzid'") })
		watched.check(test, "its zone changed back", changesOf(nasID))
		watched.change(func() { registry.mustChange(test, nasID, Change{Zone: &ZoneChange{ID: "dmzid2"}}) })
		watched.check(test, "it moved to a zone that looks the same", changesOf(nasID))
		watched.change(func() { registry.clearZone(test, "dmzid2", "DMZ") })
		watched.check(test, "its zone was deleted", changesOf(nasID))
		watched.check(test, "no change", nil)
	})
}

// The health counts also where no condition changes with it: a host that is
// updated goes away, which is expected and has no condition of its own.
func TestHealthWithTheSameConditionsIsPublished(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		registry := newTestRegistry(test)
		nasID := registry.mustEnroll(test, "NAS")
		registry.reportVersion(test, nasID, "0.2.0")
		registry.mustRequest(test, nasID, "0.3.0")
		watched := watch(test, registry)
		watched.publisher.take()
		upConditions := registry.machineNow(test, nasID).Conditions

		watched.change(func() { registry.dialer.connections[nasID] = ConnectionNone })
		watched.check(test, "the host went away for its update", changesOf(nasID))

		if conditions := registry.machineNow(test, nasID).Conditions; !reflect.DeepEqual(conditions, upConditions) {
			test.Errorf("the conditions went from %+v to %+v, want the same, or this test shows nothing", upConditions, conditions)
		}
	})
}

// A condition that begins by the passing of time is published like any other:
// a token that runs out, and metrics that stop.
func TestPassingOfTimeIsPublished(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		registry := newTestRegistry(test)
		upID := registry.mustEnroll(test, "NAS")
		waitingID := registry.mustRegister(test, "new.example", 7475, "New").MachineID
		watched := watch(test, registry)
		watched.publisher.take()

		watched.change(func() { registry.clock.advance(2*time.Minute - time.Millisecond) })
		watched.check(test, "less than 2 minutes without metrics", nil)
		watched.change(func() { registry.clock.advance(time.Millisecond) })
		watched.check(test, "2 minutes without metrics", changesOf(upID))
		watched.change(func() { registry.clock.advance(13*time.Minute - time.Millisecond) })
		watched.check(test, "a millisecond before the token runs out", nil)
		watched.change(func() { registry.clock.advance(time.Millisecond) })
		watched.check(test, "the token ran out", changesOf(waitingID))
	})
}

// m1/host-screens task h: a new token of a machine that is up has no condition,
// so it's the token's state that tells an open page that it ran out.
func TestTokenStateIsPublished(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		registry := newTestRegistry(test)
		upID := registry.mustEnroll(test, "NAS")
		watched := watch(test, registry)
		watched.publisher.take()

		watched.change(func() {
			if _, issueError := registry.IssueToken(context.Background(), upID, PlatformLinux, testSourceIP); issueError != nil {
				test.Fatal(issueError)
			}
			// Kept fresh, so that only the token is different.
			registry.dialer.metricTimes[upID] = MetricTimes{UpSince: registry.clock.current.Add(-time.Hour), SampleStoredAt: registry.clock.current}
		})
		watched.check(test, "a new token", changesOf(upID))
		watched.change(func() {
			registry.clock.advance(15 * time.Minute)
			registry.dialer.metricTimes[upID] = MetricTimes{UpSince: registry.clock.current.Add(-time.Hour), SampleStoredAt: registry.clock.current}
		})
		watched.check(test, "the new token ran out", changesOf(upID))
		if machine := registry.machineNow(test, upID); machine.Health != HealthHealthy || len(machine.Conditions) != 0 {
			test.Errorf("the machine is %s with %+v, want healthy without conditions, or this test shows nothing", machine.Health, machine.Conditions)
		}
	})
}

// The values of meters, their conditions and the health that comes from them
// aren't compared, and the metrics are never read for it; nor is what changes
// with every heartbeat.
func TestMetersArentPublished(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		registry := newTestRegistry(test)
		nasID := registry.mustEnroll(test, "NAS")
		watched := watch(test, registry)
		watched.publisher.take()

		watched.change(func() {
			registry.metricsStore.samples = []history.LatestSample{
				{MachineID: nasID, Name: "memory_used_bytes", Labels: map[string]string{}, Time: testSampleTime, Value: 99},
				{MachineID: nasID, Name: "memory_total_bytes", Labels: map[string]string{}, Time: testSampleTime, Value: 100},
			}
			registry.execute(test, "UPDATE machines SET last_seen_at = last_seen_at + 1, clock_offset_milliseconds = 5 WHERE id = ?", nasID)
		})
		watched.check(test, "full memory", nil)

		if count := len(registry.metricsStore.latestQueries) + len(registry.metricsStore.averageQueries); count != 0 {
			test.Errorf("the comparisons read the metrics %d times, want never", count)
		}
		if machine := registry.machineNow(test, nasID); machine.Health != HealthCritical || codeOf(machine.HealthCause) != ConditionMemoryHigh {
			test.Errorf("the machine is %s with %+v, want critical for its full memory, or this test shows nothing", machine.Health, machine.Conditions)
		}
	})
}

// A host that goes up and down many times has at most one event of each topic
// in 2 seconds, and none if it's as it was before.
func TestFlappingMachineHasOneEventForEachComparison(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		registry := newTestRegistry(test)
		nasID := registry.mustEnroll(test, "NAS")
		watched := watch(test, registry)
		watched.publisher.take()
		flap := func(times int) {
			for range times {
				time.Sleep(comparisonInterval / 100)
				watched.change(func() {
					if registry.dialer.connections[nasID] == ConnectionUp {
						registry.dialer.connections[nasID] = ConnectionNone
					} else {
						registry.dialer.connections[nasID] = ConnectionUp
					}
				})
			}
		}

		flap(51)
		time.Sleep(comparisonInterval / 2)
		synctest.Wait()
		if topics := watched.publisher.take(); !slices.Equal(topics, changesOf(nasID)) {
			test.Errorf("after 51 changes in 2 seconds, %q are published, want one event of each topic", topics)
		}
		flap(50)
		time.Sleep(comparisonInterval)
		synctest.Wait()
		if topics := watched.publisher.take(); len(topics) != 0 {
			test.Errorf("after the host was back as it was, %q are published, want nothing", topics)
		}
	})
}

// While the machines can't be read the comparisons keep what they knew and log
// it once. Once they can, what changed meanwhile is published, and nothing
// else.
func TestFailedComparisonKeepsWhatItKnew(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		registry := newTestRegistry(test)
		logs := registry.captureLogs()
		nasID := registry.mustEnroll(test, "NAS")
		registry.mustEnroll(test, "Other")
		watched := watch(test, registry)
		watched.publisher.take()

		// Not the table machines: the fake dialer reads that.
		watched.change(func() { registry.execute(test, "ALTER TABLE agent_certificates RENAME TO hidden_certificates") })
		watched.check(test, "the machines can't be read", nil)
		watched.check(test, "they still can't", nil)
		if failureCount := strings.Count(logs.String(), `"level":"ERROR"`); failureCount != 1 || strings.Count(logs.String(), "\n") != 1 {
			test.Errorf("two failed comparisons logged this, want one error:\n%s", logs)
		}

		watched.change(func() {
			registry.execute(test, "ALTER TABLE hidden_certificates RENAME TO agent_certificates")
			name := "Storage"
			registry.mustChange(test, nasID, Change{DisplayName: &name})
			logs.Reset()
		})
		watched.check(test, "they can be read again", changesOf(nasID))
		watched.check(test, "no change", nil)
		if !strings.Contains(logs.String(), `"level":"INFO"`) || strings.Count(logs.String(), "\n") != 1 {
			test.Errorf("the recovery logged this, want one line that says so:\n%s", logs)
		}
	})
}

// Stopping ends the comparisons at once and isn't a failure, also while one is
// under way.
func TestStoppedComparisonLogsNothing(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		registry := newTestRegistry(test)
		logs := registry.captureLogs()
		registry.mustEnroll(test, "NAS")
		runContext, stop := context.WithCancel(context.Background())
		defer stop()
		registry.dialer.beforeSnapshot = stop
		publisher := &recordingPublisher{}

		registry.PublishChanges(runContext, publisher, func() string { return "" })

		if topics := publisher.take(); len(topics) != 0 || logs.Len() != 0 {
			test.Errorf("a comparison that was stopped published %q and logged:\n%s", topics, logs)
		}
	})
}

// An event that can't be published doesn't end the comparisons, and has one
// line in the log, however many machines changed.
func TestFailureToPublishAChangeIsLoggedOnce(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		registry := newTestRegistry(test)
		logs := registry.captureLogs()
		nasID, otherID := registry.mustEnroll(test, "NAS"), registry.mustEnroll(test, "Other")
		watched := watch(test, registry)
		watched.publisher.take()

		watched.change(func() {
			watched.publisher.publishError = errors.New("refused by the test")
			registry.dialer.connections[nasID], registry.dialer.connections[otherID] = ConnectionNone, ConnectionNone
		})
		time.Sleep(comparisonInterval)
		synctest.Wait()
		watched.publisher.take()
		if count := strings.Count(logs.String(), "refused by the test"); count != 1 {
			test.Errorf("the failure is logged %d times, want once:\n%s", count, logs)
		}
		watched.change(func() {
			watched.publisher.publishError = nil
			registry.dialer.connections[nasID] = ConnectionUp
		})
		watched.check(test, "the next change", changesOf(nasID))
	})
}
