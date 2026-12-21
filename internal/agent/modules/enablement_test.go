//go:build faultinjection

package modules

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"elohim/sdk"
	"elohim/sdk/conformance/faultinjection"
)

// wantNothingHeld fails the test if the host holds an instance, compiled
// schemas or an event stream for the module id.
func (fixture *fixture) wantNothingHeld(test *testing.T, id string) {
	test.Helper()
	fixture.host.mutex.Lock()
	defer fixture.host.mutex.Unlock()
	if module := fixture.host.modules[id]; module.running != nil || module.config != nil {
		test.Errorf("the host holds %s's instance (%v) or config (%s)", id, module.running != nil, module.config)
	}
}

// AC-9: a disabled module is called for nothing but Describe and Detect:
// its commands are refused before their input is read, Collect skips it,
// and the host holds no instance, schema, config or stream for it. Counted
// by the fault-injection module's probe, which no call reaches.
func TestDisabledModuleIsCalledForNothingButDescribeAndDetect(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		fixture := newFixture(test, nil)
		disabledModuleRunsNothing := func(when string, want faultinjection.Counts) {
			test.Helper()
			test.Log(when)
			fixture.wantState(test, faultinjection.ModuleID, StateDisabled, "")
			fixture.wantNothingHeld(test, faultinjection.ModuleID)
			// Input that isn't even JSON: it's never read.
			if _, executeError := fixture.execute(faultinjection.CapabilityEcho, `{"text":`); !errors.Is(executeError, ErrModuleDisabled) {
				test.Errorf("Execute returned %v, want ErrModuleDisabled", executeError)
			}
			if samples := fixture.host.Collect(context.Background()); len(samples) != 0 {
				test.Errorf("collected %d samples", len(samples))
			}
			detections := fixture.host.Detect(context.Background())
			if len(detections) != 1 || !detections[0].Availability.Available {
				test.Errorf("detected %+v, want the module available", detections)
			}
			synctest.Wait()
			want.Detect++
			if counts := fixture.probe.Counts(); counts != want {
				test.Errorf("calls: %+v, want %+v", counts, want)
			}
		}

		disabledModuleRunsNothing("before it was ever enabled", faultinjection.Counts{Describe: 1})

		fixture.apply(test, enable(`{}`, 1))
		synctest.Wait()
		if counts := fixture.probe.Counts(); counts.Configure != 1 || counts.ActiveStreams != 1 {
			test.Fatalf("enabling it gave %+v", counts)
		}

		if statuses := fixture.apply(test); len(statuses) != 0 {
			test.Errorf("the apply returned %+v for an empty set", statuses)
		}
		synctest.Wait()
		disabledModuleRunsNothing("after it was disabled", faultinjection.Counts{Describe: 1, Detect: 1, Configure: 1, Events: 1})
	})
}

// AC-9: the enabled set is in memory only: a new host, as after a restart,
// runs only the core until the hub sends the set again.
func TestEnabledSetIsInMemoryOnly(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		before := newFixture(test, nil)
		before.apply(test, enable(`{}`, 1))
		before.wantState(test, faultinjection.ModuleID, StateRunning, "")

		after := newFixture(test, nil)
		after.wantState(test, faultinjection.ModuleID, StateDisabled, "")
		if samples := after.host.Collect(context.Background()); len(samples) != 0 {
			test.Errorf("a restarted host collected %d samples before the set came", len(samples))
		}
		if counts := after.probe.Counts(); counts != (faultinjection.Counts{Describe: 1}) {
			test.Errorf("a restarted host called %+v", counts)
		}
	})
}

// AC-9 (settled: revisions): the same set again changes nothing; a new
// revision, even with the same config, configures a fresh instance and stops
// the old one's stream; a module left out is disabled.
func TestModulesAreReconfiguredOnlyOnANewRevision(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		fixture := newFixture(test, nil)
		for range 3 {
			statuses := fixture.apply(test, enable(`{}`, 7))
			want := Status{ID: faultinjection.ModuleID, State: StateRunning, Revision: 7}
			if len(statuses) != 1 || statuses[0] != want {
				test.Errorf("the apply returned %+v, want %+v", statuses, want)
			}
		}
		synctest.Wait()
		if counts := fixture.probe.Counts(); counts.Configure != 1 || counts.Events != 1 {
			test.Errorf("the same set three times gave %+v, want one Configure", counts)
		}

		fixture.apply(test, enable(`{}`, 8))
		synctest.Wait()
		if counts := fixture.probe.Counts(); counts.Configure != 2 || counts.Events != 2 || counts.ActiveStreams != 1 {
			test.Errorf("a new revision gave %+v, want a second Configure and one stream", counts)
		}

		fixture.apply(test)
		synctest.Wait()
		if counts := fixture.probe.Counts(); counts.ActiveStreams != 0 {
			test.Errorf("%d streams run after the module was left out", counts.ActiveStreams)
		}
		fixture.wantState(test, faultinjection.ModuleID, StateDisabled, "")
	})
}

// AC-9 (settled: a pushed set): an ID the agent doesn't have, core among
// them, is logged and skipped, and the rest is applied.
func TestUnknownModulesInTheSetAreSkipped(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		fixture := newFixture(test, nil)
		statuses := fixture.apply(test,
			Setting{ID: sdk.CoreModuleID, Config: []byte(`{}`), Revision: 1},
			Setting{ID: "unknown\n" + strings.Repeat("x", 10_000), Config: []byte(`{}`), Revision: 1},
			enable(`{}`, 1),
			enable(`{"seriesCount":2}`, 2))
		want := Status{ID: faultinjection.ModuleID, State: StateRunning, Revision: 1}
		if len(statuses) != 1 || statuses[0] != want {
			test.Errorf("the apply returned %+v, want only %+v", statuses, want)
		}
		if lines := fixture.logs.count("ignoring a module"); lines != 3 {
			test.Errorf("logged %d ignored modules, want 3:\n%.2000s", lines, fixture.logs)
		}
		if strings.Contains(fixture.logs.String(), strings.Repeat("x", maximumLoggedTextBytes)) {
			test.Error("the unknown ID is logged whole")
		}
	})
}

// AC-9 (settled: configRefused): a config that doesn't match the module's
// schema fails it without a call; one Configure refuses fails it after the
// call. Neither is logged.
func TestRefusedConfigFailsTheModule(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		fixture := newFixture(test, nil)
		fixture.apply(test, enable(`{"secret":"hunter2"}`, 1))
		fixture.wantState(test, faultinjection.ModuleID, StateFailed, ReasonConfigRefused)
		if counts := fixture.probe.Counts(); counts.Configure != 0 {
			test.Errorf("a config the schema refuses reached Configure: %+v", counts)
		}
		fixture.apply(test, enable(`{"configure":"error","eventName":"hunter2"}`, 2))
		fixture.wantState(test, faultinjection.ModuleID, StateFailed, ReasonConfigRefused)
		if counts := fixture.probe.Counts(); counts.Configure != 1 || counts.Events != 0 {
			test.Errorf("calls: %+v, want one Configure and no stream", counts)
		}
		if strings.Contains(fixture.logs.String(), "hunter2") || strings.Contains(fixture.logs.String(), "fault injection") {
			test.Errorf("the config or the module's error is in the log:\n%s", fixture.logs)
		}
	})
}

// AC-9 (settled: applies run one at a time, the newest wins): of two
// applies that wait for one in progress, the older returns ErrSuperseded and
// the newer is applied once the first is done.
func TestNewestWaitingApplyWins(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		fixture := newFixture(test, nil)
		started := time.Now()
		applyAsync := func(setting Setting) <-chan error {
			applied := make(chan error, 1)
			go func() {
				_, applyError := fixture.host.Apply(context.Background(), []Setting{setting})
				applied <- applyError
			}()
			// Until it waits, so they arrive in order.
			synctest.Wait()
			return applied
		}
		first := applyAsync(enable(`{"configure":"slow"}`, 1))
		older := applyAsync(enable(`{"seriesCount":2}`, 2))
		newer := applyAsync(enable(`{"seriesCount":3}`, 3))
		if applyError := <-first; applyError != nil {
			test.Errorf("the first apply returned %v", applyError)
		}
		if applyError := <-older; !errors.Is(applyError, ErrSuperseded) {
			test.Errorf("the older waiting apply returned %v, want ErrSuperseded", applyError)
		}
		if applyError := <-newer; applyError != nil {
			test.Errorf("the newer waiting apply returned %v", applyError)
		}
		if took := time.Since(started); took < configureTimeout {
			test.Errorf("the newer apply didn't wait for the first: done after %v", took)
		}
		if status := fixture.status(test, faultinjection.ModuleID); status.Revision != 3 || status.State != StateRunning {
			test.Errorf("the module is %+v, want revision 3 running", status)
		}
	})
}

// AC-9 (review: an apply that gives up supersedes nothing): with one apply
// in progress, one waiting and a newer one whose caller gives up while it
// waits, the waiting one is applied.
func TestApplyThatGivesUpSupersedesNothing(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		fixture := newFixture(test, nil)
		applyAsync := func(ctx context.Context, setting Setting) <-chan error {
			applied := make(chan error, 1)
			go func() {
				_, applyError := fixture.host.Apply(ctx, []Setting{setting})
				applied <- applyError
			}()
			synctest.Wait()
			return applied
		}
		first := applyAsync(context.Background(), enable(`{"configure":"slow"}`, 1))
		waiting := applyAsync(context.Background(), enable(`{"seriesCount":2}`, 2))
		givingUpContext, giveUp := context.WithCancel(context.Background())
		givingUp := applyAsync(givingUpContext, enable(`{"seriesCount":3}`, 3))
		giveUp()
		if applyError := <-givingUp; !errors.Is(applyError, context.Canceled) {
			test.Errorf("the apply that gave up returned %v", applyError)
		}
		if applyError := <-first; applyError != nil {
			test.Errorf("the first apply returned %v", applyError)
		}
		if applyError := <-waiting; applyError != nil {
			test.Errorf("the waiting apply returned %v, want it applied", applyError)
		}
		if status := fixture.status(test, faultinjection.ModuleID); status.Revision != 2 || status.State != StateRunning {
			test.Errorf("the module is %+v, want revision 2 running", status)
		}
	})
}
