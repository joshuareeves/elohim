//go:build faultinjection

package modules

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"elohim/sdk"
	"elohim/sdk/conformance/faultinjection"
)

// AC-5: a panic in any method the host calls, or in the event stream, is
// recovered: the module is failed (panicked), the panic value is logged, cut
// to 512 bytes, and the agent goes on.
func TestPanicsAreRecoveredAndFailTheModule(test *testing.T) {
	cases := []struct {
		name   string
		config string
		// provoke makes the panic happen, once the module is enabled.
		provoke func(test *testing.T, fixture *fixture)
	}{
		{name: "Configure", config: `{"configure":"panic"}`, provoke: func(*testing.T, *fixture) {}},
		{name: "Collect", config: `{"collect":"panic"}`, provoke: func(test *testing.T, fixture *fixture) {
			if samples := fixture.host.Collect(context.Background()); len(samples) != 0 {
				test.Errorf("collected %d samples from a panic", len(samples))
			}
		}},
		{name: "Execute", config: `{}`, provoke: func(test *testing.T, fixture *fixture) {
			if _, executeError := fixture.execute(faultinjection.CapabilityPanic, `{}`); !errors.Is(executeError, ErrModuleFailed) {
				test.Errorf("Execute returned %v, want ErrModuleFailed", executeError)
			}
		}},
		{name: "Detect", config: `{"detect":"panic"}`, provoke: func(test *testing.T, fixture *fixture) {
			detections := fixture.host.Detect(context.Background())
			if len(detections) != 1 || detections[0].Availability.Available {
				test.Errorf("detected %v, want the module unavailable", detections)
			}
		}},
		{name: "Events", config: `{"events":"panic"}`, provoke: func(*testing.T, *fixture) { synctest.Wait() }},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			synctest.Test(test, func(test *testing.T) {
				fixture := newFixture(test, nil)
				fixture.apply(test, enable(testCase.config, 1))
				testCase.provoke(test, fixture)
				fixture.wantState(test, faultinjection.ModuleID, StateFailed, ReasonPanicked)
				if lines := fixture.logs.count(`"msg":"a module panicked: the module failed"`); lines != 1 {
					test.Errorf("logged %d panics, want 1:\n%s", lines, fixture.logs)
				}
				if !strings.Contains(fixture.logs.String(), "fault injection:") {
					test.Errorf("the panic value isn't logged:\n%s", fixture.logs)
				}
			})
		})
	}
}

// AC-5 (settled: the panic value is capped): a long panic value is logged
// cut to 512 bytes.
func TestPanicValueIsCutInTheLog(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		fixture := newFixtureOf(test, func(probe *faultinjection.Probe) sdk.Constructor {
			return func() sdk.Module {
				return &variant{Module: probe.Constructor()(), collect: func(context.Context) ([]sdk.Sample, error) {
					panic(strings.Repeat("p", 10_000))
				}}
			}
		}, nil)
		fixture.apply(test, enable(`{}`, 1))
		fixture.host.Collect(context.Background())
		if !strings.Contains(fixture.logs.String(), `"panic":"`+strings.Repeat("p", maximumLoggedTextBytes)+`..."`) ||
			strings.Contains(fixture.logs.String(), strings.Repeat("p", maximumLoggedTextBytes+1)) {
			test.Errorf("the panic value isn't cut to %d bytes:\n%.2000s", maximumLoggedTextBytes, fixture.logs)
		}
	})
}

// AC-5: a call that hangs past its deadline is abandoned a second after it:
// the caller gets its answer then, the module is failed (timedOut) and is
// called for nothing more, Detect included, until a new revision of its
// settings configures a fresh instance.
func TestHungCallsAreAbandonedAndTheModuleIsNotCalledAgain(test *testing.T) {
	cases := []struct {
		name   string
		config string
		// provoke makes the call that hangs and returns how long it took to
		// answer.
		provoke func(test *testing.T, fixture *fixture) time.Duration
		want    time.Duration
	}{
		{name: "Collect", config: `{"collect":"hang"}`, want: collectTimeout + gracePeriod,
			provoke: func(test *testing.T, fixture *fixture) time.Duration {
				started := time.Now()
				if samples := fixture.host.Collect(context.Background()); len(samples) != 0 {
					test.Errorf("collected %d samples from a hung call", len(samples))
				}
				return time.Since(started)
			}},
		{name: "Execute", config: `{}`, want: executeTimeout + gracePeriod,
			provoke: func(test *testing.T, fixture *fixture) time.Duration {
				started := time.Now()
				if _, executeError := fixture.execute(faultinjection.CapabilityHang, `{}`); !errors.Is(executeError, ErrTimedOut) {
					test.Errorf("Execute returned %v, want ErrTimedOut", executeError)
				}
				return time.Since(started)
			}},
		{name: "Execute with the caller's shorter deadline", config: `{}`, want: 2*time.Second + gracePeriod,
			provoke: func(test *testing.T, fixture *fixture) time.Duration {
				started := time.Now()
				callerContext, cancelCaller := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancelCaller()
				_, executeError := fixture.host.Execute(callerContext, faultinjection.ModuleID, faultinjection.CapabilityHang, []byte(`{}`))
				if !errors.Is(executeError, ErrTimedOut) {
					test.Errorf("Execute returned %v, want ErrTimedOut", executeError)
				}
				return time.Since(started)
			}},
		{name: "Detect", config: `{"detect":"hang"}`, want: detectTimeout + gracePeriod,
			provoke: func(test *testing.T, fixture *fixture) time.Duration {
				started := time.Now()
				detections := fixture.host.Detect(context.Background())
				if len(detections) != 1 || detections[0].Availability.Available {
					test.Errorf("detected %v, want the module unavailable", detections)
				}
				return time.Since(started)
			}},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			synctest.Test(test, func(test *testing.T) {
				fixture := newFixture(test, nil)
				fixture.apply(test, enable(testCase.config, 1))
				if took := testCase.provoke(test, fixture); took != testCase.want {
					test.Errorf("answered after %v, want %v", took, testCase.want)
				}
				fixture.wantState(test, faultinjection.ModuleID, StateFailed, ReasonTimedOut)
				if lines := fixture.logs.count("abandoned, and the module failed"); lines != 1 {
					test.Errorf("logged %d abandoned calls, want 1:\n%s", lines, fixture.logs)
				}
				synctest.Wait()
				before := fixture.probe.Counts()
				if before.ActiveStreams != 0 {
					test.Errorf("%d event streams still run", before.ActiveStreams)
				}

				fixture.host.Collect(context.Background())
				fixture.host.Detect(context.Background())
				if _, executeError := fixture.execute(faultinjection.CapabilityEcho, `{"text":"hello"}`); !errors.Is(executeError, ErrModuleFailed) {
					test.Errorf("Execute returned %v, want ErrModuleFailed", executeError)
				}
				// The same set again, as on every reconnect, changes nothing.
				fixture.apply(test, enable(testCase.config, 1))
				if after := fixture.probe.Counts(); after != before {
					test.Errorf("a failed module was called: %+v, then %+v", before, after)
				}

				fixture.apply(test, enable(`{}`, 2))
				fixture.wantState(test, faultinjection.ModuleID, StateRunning, "")
				if samples := fixture.host.Collect(context.Background()); len(samples) != 1 {
					test.Errorf("collected %d samples after the reconfigure, want 1", len(samples))
				}
			})
		})
	}
}

// AC-5 (settled: a disabled module's Detect): a disabled module whose Detect
// hangs is failed and reported unavailable, and isn't asked again, so it
// stays unavailable until the agent restarts.
func TestHungDetectOnADisabledModuleLeavesItUnavailable(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		released := make(chan struct{})
		test.Cleanup(func() { close(released) })
		fixture := newFixtureOf(test, func(probe *faultinjection.Probe) sdk.Constructor {
			return func() sdk.Module {
				implementation := probe.Constructor()()
				return &variant{Module: implementation, detect: func(ctx context.Context) (sdk.Availability, error) {
					if _, countError := implementation.Detect(ctx); countError != nil {
						return sdk.Availability{}, countError
					}
					<-released
					return sdk.Availability{Available: true}, nil
				}}
			}
		}, nil)
		want := []Detection{{ID: faultinjection.ModuleID, Availability: sdk.Availability{Reason: detectTimedOutReason}}}
		for range 2 {
			started := time.Now()
			if detections := fixture.host.Detect(context.Background()); fmt.Sprint(detections) != fmt.Sprint(want) {
				test.Errorf("detected %+v, want %+v", detections, want)
			}
			if took := time.Since(started); took > detectTimeout+gracePeriod {
				test.Errorf("Detect answered after %v", took)
			}
		}
		if counts := fixture.probe.Counts(); counts.Detect != 1 {
			test.Errorf("Detect was called %d times, want once", counts.Detect)
		}
		fixture.wantState(test, faultinjection.ModuleID, StateFailed, ReasonTimedOut)
	})
}

// AC-5: a Configure that hangs fails the module, and the apply still returns
// a second after the Configure deadline.
func TestHungConfigureFailsTheModuleInTime(test *testing.T) {
	for _, fault := range []string{faultinjection.FaultHang, faultinjection.FaultSlow} {
		test.Run(fault, func(test *testing.T) {
			synctest.Test(test, func(test *testing.T) {
				fixture := newFixture(test, nil)
				started := time.Now()
				statuses := fixture.apply(test, enable(fmt.Sprintf(`{"configure":%q}`, fault), 1))
				if took := time.Since(started); took > configureTimeout+gracePeriod {
					test.Errorf("the apply took %v", took)
				}
				want := Status{ID: faultinjection.ModuleID, State: StateFailed, Reason: ReasonTimedOut, Revision: 1}
				if len(statuses) != 1 || statuses[0] != want {
					test.Errorf("the apply returned %+v, want %+v", statuses, want)
				}
				if counts := fixture.probe.Counts(); counts.Events != 0 {
					test.Errorf("a module whose Configure timed out got %d event streams", counts.Events)
				}
			})
		})
	}
}

// AC-5 (settled: the grace): a call that returns within a second of its
// deadline fails with a timeout, and the module stays running.
func TestLateCallsTimeOutAndTheModuleKeepsRunning(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		fixture := newFixture(test, nil)
		fixture.apply(test, enable(`{"collect":"slow","detect":"slow"}`, 1))
		started := time.Now()
		if _, executeError := fixture.execute(faultinjection.CapabilitySlow, `{}`); !errors.Is(executeError, ErrTimedOut) {
			test.Errorf("Execute returned %v, want ErrTimedOut", executeError)
		}
		if took := time.Since(started); took != executeTimeout+faultinjection.SlowOverrun {
			test.Errorf("Execute answered after %v", took)
		}
		if samples := fixture.host.Collect(context.Background()); len(samples) != 0 {
			test.Errorf("collected %d samples from a late call", len(samples))
		}
		detections := fixture.host.Detect(context.Background())
		if len(detections) != 1 || detections[0].Availability != (sdk.Availability{Reason: detectTimedOutReason}) {
			test.Errorf("detected %+v, want a timeout", detections)
		}
		fixture.wantState(test, faultinjection.ModuleID, StateRunning, "")
		if output, executeError := fixture.execute(faultinjection.CapabilityEcho, `{"text":"still here"}`); executeError != nil || string(output) != `{"text":"still here"}` {
			test.Errorf("Execute returned %s, %v", output, executeError)
		}
	})
}

// AC-5: output over its size limit or not matching its schema is refused;
// the call fails and the module stays running. Refusals are logged once
// while they go on, not each time.
func TestOutputOverItsLimitsOrNotMatchingItsSchemaIsRefused(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		fixture := newFixture(test, nil)
		fixture.apply(test, enable(`{}`, 1))
		calls := []struct {
			capability, input string
			want              error
		}{
			{faultinjection.CapabilityOversizedOutput, `{}`, sdk.ErrTooLarge},
			{faultinjection.CapabilityMalformedOutput, `{"form":"notJson"}`, ErrOutputInvalid},
			{faultinjection.CapabilityMalformedOutput, `{"form":"wrongType"}`, ErrOutputInvalid},
			{faultinjection.CapabilityError, `{}`, ErrModuleError},
		}
		for _, call := range calls {
			output, executeError := fixture.execute(call.capability, call.input)
			if !errors.Is(executeError, call.want) || output != nil {
				test.Errorf("%s %s returned %.64s, %v; want %v", call.capability, call.input, output, executeError, call.want)
			}
			if executeError != nil && strings.Contains(executeError.Error(), "fault injection") {
				test.Errorf("the error passes on the module's text: %v", executeError)
			}
		}
		fixture.wantState(test, faultinjection.ModuleID, StateRunning, "")
		if lines := fixture.logs.count(`"msg":"refusing a module's output`); lines != 1 {
			test.Errorf("logged %d lines about refused output, want 1:\n%s", lines, fixture.logs)
		}
		if strings.Contains(fixture.logs.String(), "xxxx") {
			test.Error("the module's output is in the log")
		}
	})
}

// AC-5 (settled: Collect's limit): over 2,000 samples the whole answer is
// refused, and the module stays running.
func TestCollectOverTwoThousandSamplesIsRefused(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		fixture := newFixture(test, nil)
		for index, seriesCount := range []int{maximumSamplesPerCollect, maximumSamplesPerCollect + 1} {
			fixture.apply(test, enable(fmt.Sprintf(`{"seriesCount":%d}`, seriesCount), uint64(index+1)))
			want := seriesCount
			if seriesCount > maximumSamplesPerCollect {
				want = 0
			}
			if samples := fixture.host.Collect(context.Background()); len(samples) != want {
				test.Errorf("%d samples gave %d, want %d", seriesCount, len(samples), want)
			}
			fixture.wantState(test, faultinjection.ModuleID, StateRunning, "")
		}
	})
}

// AC-5: an event stream that ends before it's stopped fails the module
// (crashed).
func TestEventStreamThatEndsFailsTheModule(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		fixture := newFixture(test, nil)
		fixture.apply(test, enable(`{"events":"end"}`, 1))
		synctest.Wait()
		fixture.wantState(test, faultinjection.ModuleID, StateFailed, ReasonCrashed)
	})
}

// AC-5: events are limited per module to a burst of 10 and one a second
// after it; undeclared names and summaries over 256 bytes are dropped
// without using a token. Every drop is counted in the module's status and
// logged, once while they go on.
func TestEventsAreRateLimitedPerModule(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		otherProbe := faultinjection.NewProbe()
		defer otherProbe.Release()
		fixture := newFixture(test, map[string]sdk.Constructor{"other": renamed(otherProbe, "other")})
		flood := func(revision uint64, eventCount int, extra string) {
			test.Helper()
			fixture.apply(test,
				enable(fmt.Sprintf(`{"eventCount":%d%s}`, eventCount, extra), revision),
				Setting{ID: "other", Config: []byte(`{"eventCount":4}`), Revision: revision})
			synctest.Wait()
		}

		floods := []struct {
			eventCount int
			extra      string
			// wantAccepted are the first module's events accepted, and
			// wantDropped those dropped so far.
			wantAccepted int
			wantDropped  uint64
		}{
			{3, `,"eventName":"undeclared"`, 0, 3},
			{2, fmt.Sprintf(`,"eventSummaryBytes":%d`, sdk.MaximumEventSummarySize+1), 0, 5},
			// Its whole burst, which the dropped events didn't use.
			{25, fmt.Sprintf(`,"eventSummaryBytes":%d`, sdk.MaximumEventSummarySize), eventBurst, 20},
		}
		fromOther := 0
		for floodIndex, wanted := range floods {
			flood(uint64(floodIndex+1), wanted.eventCount, wanted.extra)
			fromModule := 0
			for _, event := range fixture.receivedEvents() {
				if event.Module == "other" {
					fromOther++
					continue
				}
				fromModule++
				if event.Name != faultinjection.FloodEvent || !event.Time.Equal(time.Now()) {
					test.Errorf("received %+v", event)
				}
			}
			if fromModule != wanted.wantAccepted {
				test.Errorf("flood %d: accepted %d events, want %d", floodIndex, fromModule, wanted.wantAccepted)
			}
			if dropped := fixture.status(test, faultinjection.ModuleID).DroppedEvents; dropped != wanted.wantDropped {
				test.Errorf("flood %d: counted %d dropped events, want %d", floodIndex, dropped, wanted.wantDropped)
			}
		}
		// The other's twelve: ten in its own burst, whatever the first
		// module sent.
		if fromOther != eventBurst {
			test.Errorf("accepted %d of the other's events, want %d", fromOther, eventBurst)
		}

		time.Sleep(3 * time.Second)
		flood(4, 5, "")
		if received := fixture.receivedEvents(); len(received) != 3+3 {
			test.Errorf("received %d events three seconds later, want 3 of each module", len(received))
		}
		if dropped := fixture.status(test, faultinjection.ModuleID).DroppedEvents; dropped != 22 {
			test.Errorf("counted %d dropped events, want 22", dropped)
		}
		if lines := fixture.logs.count(`"msg":"dropping a module's events`); lines != 2 {
			test.Errorf("logged %d lines about dropped events, want one per module:\n%s", lines, fixture.logs)
		}
	})
}

// AC-5 (settled: the namespace is the Describe ID): a module whose Describe
// fails its check, names another ID, panics or hangs isn't offered: it's
// failed for good, listed in no Description and never configured.
func TestModuleWithAnInvalidDescribeIsNotOffered(test *testing.T) {
	cases := []struct {
		name string
		// describe answers in place of Describe; released is closed as the
		// test ends.
		describe func(description sdk.Description, released <-chan struct{}) (sdk.Description, error)
		want     Reason
	}{
		{name: "invalid", want: ReasonDescribeInvalid, describe: func(description sdk.Description, _ <-chan struct{}) (sdk.Description, error) {
			description.ConfigSchema = []byte(`{"$ref":"https://example.com/schema"}`)
			return description, nil
		}},
		{name: "another ID", want: ReasonDescribeInvalid, describe: func(description sdk.Description, _ <-chan struct{}) (sdk.Description, error) {
			description.ID = "another"
			return description, nil
		}},
		{name: "core", want: ReasonDescribeInvalid, describe: func(description sdk.Description, _ <-chan struct{}) (sdk.Description, error) {
			description.ID = sdk.CoreModuleID
			return description, nil
		}},
		{name: "error", want: ReasonDescribeInvalid, describe: func(sdk.Description, <-chan struct{}) (sdk.Description, error) {
			return sdk.Description{}, errors.New("no")
		}},
		{name: "panic", want: ReasonPanicked, describe: func(sdk.Description, <-chan struct{}) (sdk.Description, error) { panic("no") }},
		{name: "hang", want: ReasonTimedOut, describe: func(description sdk.Description, released <-chan struct{}) (sdk.Description, error) {
			<-released
			return description, nil
		}},
	}
	for _, testCase := range cases {
		test.Run(testCase.name, func(test *testing.T) {
			synctest.Test(test, func(test *testing.T) {
				released := make(chan struct{})
				test.Cleanup(func() { close(released) })
				fixture := newFixtureOf(test, func(probe *faultinjection.Probe) sdk.Constructor {
					return func() sdk.Module {
						implementation := probe.Constructor()()
						return &variant{Module: implementation, describe: func(ctx context.Context) (sdk.Description, error) {
							// The fault-injection module's Describe never fails.
							description, _ := implementation.Describe(ctx)
							return testCase.describe(description, released)
						}}
					}
				}, nil)
				if descriptions := fixture.host.Descriptions(); len(descriptions) != 0 {
					test.Errorf("offered %v", descriptions)
				}
				fixture.apply(test, enable(`{}`, 1))
				fixture.host.Detect(context.Background())
				fixture.wantState(test, faultinjection.ModuleID, StateFailed, testCase.want)
				if counts := fixture.probe.Counts(); counts != (faultinjection.Counts{Describe: 1}) {
					test.Errorf("calls: %+v, want only the first Describe", counts)
				}
			})
		})
	}
}

// unwrapPanicError is an error whose methods panic, as those of a typed nil
// that reach into it do: errors.Is would call its Unwrap.
type unwrapPanicError struct{}

func (*unwrapPanicError) Error() string { panic("Error of a typed nil") }

func (*unwrapPanicError) Unwrap() error { panic("Unwrap of a typed nil") }

// unwrapsItself is an error that unwraps to itself, so errors.Is would never
// return.
type unwrapsItself struct{}

func (*unwrapsItself) Error() string { return "unwraps itself" }

func (itself *unwrapsItself) Unwrap() error { return itself }

// AC-5 (review: a module's error is opaque): the host never runs a module's
// error's methods, which would be outside the call's deadline and recovery:
// errors whose Unwrap panics or never ends are just errors.
func TestModuleErrorsAreOpaque(test *testing.T) {
	hostileErrors := map[string]func() error{
		"Unwrap panics":     func() error { return &unwrapPanicError{} },
		"Unwrap never ends": func() error { return &unwrapsItself{} },
	}
	for name, hostileError := range hostileErrors {
		test.Run(name, func(test *testing.T) {
			synctest.Test(test, func(test *testing.T) {
				refusing := newFixtureOf(test, func(probe *faultinjection.Probe) sdk.Constructor {
					return func() sdk.Module {
						return &variant{Module: probe.Constructor()(), configure: func(context.Context, json.RawMessage) error { return hostileError() }}
					}
				}, nil)
				refusing.apply(test, enable(`{}`, 1))
				refusing.wantState(test, faultinjection.ModuleID, StateFailed, ReasonConfigRefused)

				failing := newFixtureOf(test, func(probe *faultinjection.Probe) sdk.Constructor {
					return func() sdk.Module {
						return &variant{
							Module:  probe.Constructor()(),
							detect:  func(context.Context) (sdk.Availability, error) { return sdk.Availability{}, hostileError() },
							collect: func(context.Context) ([]sdk.Sample, error) { return nil, hostileError() },
							execute: func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
								return nil, hostileError()
							},
						}
					}
				}, nil)
				failing.apply(test, enable(`{}`, 1))
				if _, executeError := failing.execute(faultinjection.CapabilityEcho, `{}`); !errors.Is(executeError, ErrModuleError) {
					test.Errorf("Execute returned %v, want ErrModuleError", executeError)
				}
				if samples := failing.host.Collect(context.Background()); len(samples) != 0 {
					test.Errorf("collected %d samples", len(samples))
				}
				want := []Detection{{ID: faultinjection.ModuleID, Availability: sdk.Availability{Reason: detectFailedReason}}}
				if detections := failing.host.Detect(context.Background()); fmt.Sprint(detections) != fmt.Sprint(want) {
					test.Errorf("detected %+v, want %+v", detections, want)
				}
				failing.wantState(test, faultinjection.ModuleID, StateRunning, "")
			})
		})
	}
}

// hangingStringer is a panic value whose String method never returns.
type hangingStringer struct {
	released <-chan struct{}
}

func (stringer hangingStringer) String() string {
	<-stringer.released
	return "released"
}

// AC-5 (review: the panic value is formatted in the contained goroutine): a
// panic value whose String hangs is covered by the call's deadline: the call
// is abandoned and the module failed, and the host goes on.
func TestPanicValueThatHangsIsContained(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		released := make(chan struct{})
		test.Cleanup(func() { close(released) })
		fixture := newFixtureOf(test, func(probe *faultinjection.Probe) sdk.Constructor {
			return func() sdk.Module {
				return &variant{Module: probe.Constructor()(), collect: func(context.Context) ([]sdk.Sample, error) {
					panic(hangingStringer{released: released})
				}}
			}
		}, nil)
		fixture.apply(test, enable(`{}`, 1))
		started := time.Now()
		fixture.host.Collect(context.Background())
		if took := time.Since(started); took != collectTimeout+gracePeriod {
			test.Errorf("Collect answered after %v", took)
		}
		fixture.wantState(test, faultinjection.ModuleID, StateFailed, ReasonTimedOut)
	})
}

// AC-5 (settled: an abandoned call's events are dropped): an event stream
// that ignores being stopped, on a disable or a reconfigure, is abandoned a
// second later and logged. Close doesn't wait for it, and what it emits
// afterwards reaches neither the queue nor the module's counts.
func TestHungEventStreamIsAbandonedOnceStopped(test *testing.T) {
	cases := map[string][]Setting{
		"disable":     nil,
		"reconfigure": {enable(`{}`, 2)},
	}
	for name, settings := range cases {
		test.Run(name, func(test *testing.T) {
			synctest.Test(test, func(test *testing.T) {
				emits := make(chan func(sdk.Event), 2)
				fixture := newFixtureOf(test, func(probe *faultinjection.Probe) sdk.Constructor {
					return func() sdk.Module {
						implementation := probe.Constructor()()
						return &variant{Module: implementation, events: func(ctx context.Context, emit func(sdk.Event)) error {
							emits <- emit
							return implementation.Events(ctx, emit)
						}}
					}
				}, nil)
				fixture.apply(test, enable(`{"events":"hang"}`, 1))
				oldEmit := <-emits
				fixture.apply(test, settings...)
				synctest.Wait()
				const abandonedLine = "a module's event stream didn't end within a second of being stopped: abandoned"
				if lines := fixture.logs.count(abandonedLine); lines != 0 {
					test.Errorf("abandoned the stream at once:\n%s", fixture.logs)
				}
				time.Sleep(gracePeriod)
				synctest.Wait()
				if lines := fixture.logs.count(abandonedLine); lines != 1 {
					test.Errorf("logged %d abandoned streams a second later, want 1:\n%s", lines, fixture.logs)
				}

				oldEmit(sdk.Event{Name: faultinjection.FloodEvent, Summary: "from the old instance"})
				if received := fixture.receivedEvents(); len(received) != 0 {
					test.Errorf("the old instance's event was queued: %+v", received)
				}
				if dropped := fixture.status(test, faultinjection.ModuleID).DroppedEvents; dropped != 0 {
					test.Errorf("the old instance's event was counted: %d", dropped)
				}
				if len(settings) > 0 {
					newEmit := <-emits
					newEmit(sdk.Event{Name: faultinjection.FloodEvent, Summary: "from the new instance"})
					if received := fixture.receivedEvents(); len(received) != 1 {
						test.Errorf("received %d of the new instance's events, want 1", len(received))
					}
				}

				started := time.Now()
				fixture.host.Close()
				if took := time.Since(started); took > gracePeriod {
					test.Errorf("Close took %v", took)
				}
				if active := fixture.probe.Counts().ActiveStreams; active != 1 {
					test.Errorf("%d streams run after Close, want the hung one still", active)
				}
			})
		})
	}
}

// AC-5 (review: a caller's cancellation never fails a module): a caller that
// gives up doesn't cut short a module that answers in time, and the module
// keeps running.
func TestCancelledCallerLeavesAModuleInTimeRunning(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		// Answers after two seconds, or with ctx's error if it ends first.
		inTwoSeconds := func(ctx context.Context) error {
			select {
			case <-time.After(2 * time.Second):
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		fixture := newFixtureOf(test, func(probe *faultinjection.Probe) sdk.Constructor {
			return func() sdk.Module {
				implementation := probe.Constructor()()
				return &variant{
					Module: implementation,
					detect: func(ctx context.Context) (sdk.Availability, error) {
						return sdk.Availability{Available: true}, inTwoSeconds(ctx)
					},
					collect: func(ctx context.Context) ([]sdk.Sample, error) {
						return []sdk.Sample{{Name: "series", Value: 1}}, inTwoSeconds(ctx)
					},
					execute: func(ctx context.Context, _ string, _ json.RawMessage) (json.RawMessage, error) {
						return json.RawMessage(`{"text":"done"}`), inTwoSeconds(ctx)
					},
				}
			}
		}, nil)
		fixture.apply(test, enable(`{}`, 1))
		cancelledSoon := func() context.Context {
			callerContext, cancelCaller := context.WithCancel(context.Background())
			time.AfterFunc(time.Second, cancelCaller)
			return callerContext
		}
		if output, executeError := fixture.host.Execute(cancelledSoon(), faultinjection.ModuleID, faultinjection.CapabilityEcho, []byte(`{}`)); executeError != nil || string(output) != `{"text":"done"}` {
			test.Errorf("Execute returned %s, %v", output, executeError)
		}
		if samples := fixture.host.Collect(cancelledSoon()); len(samples) != 1 {
			test.Errorf("collected %d samples, want 1", len(samples))
		}
		if detections := fixture.host.Detect(cancelledSoon()); len(detections) != 1 || !detections[0].Availability.Available {
			test.Errorf("detected %+v, want available", detections)
		}
		fixture.wantState(test, faultinjection.ModuleID, StateRunning, "")
	})
}

// AC-5 (review): Execute after Close refuses the call instead of reaching
// for an instance that's gone.
func TestExecuteAfterCloseIsRefused(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		fixture := newFixture(test, nil)
		fixture.apply(test, enable(`{}`, 1))
		fixture.host.Close()
		if _, executeError := fixture.execute(faultinjection.CapabilityEcho, `{"text":"hello"}`); !errors.Is(executeError, ErrModuleNotRunning) {
			test.Errorf("Execute returned %v, want ErrModuleNotRunning", executeError)
		}
	})
}

// AC-5 (review: Availability.Reason is bounded): a reason over 256 bytes, or
// with characters that can't be shown, is replaced by the host's own.
func TestDetectReasonsThatCantBeShownAreReplaced(test *testing.T) {
	reasons := map[string]string{
		"fits":         strings.Repeat("r", sdk.MaximumReasonSize),
		"too long":     strings.Repeat("r", sdk.MaximumReasonSize+1),
		"reorders":     "found \u202e it",
		"invalid text": "found \xff",
		"two lines":    "found\nit",
	}
	for name, reason := range reasons {
		test.Run(name, func(test *testing.T) {
			synctest.Test(test, func(test *testing.T) {
				fixture := newFixtureOf(test, func(probe *faultinjection.Probe) sdk.Constructor {
					return func() sdk.Module {
						return &variant{Module: probe.Constructor()(), detect: func(context.Context) (sdk.Availability, error) {
							return sdk.Availability{Available: true, Reason: reason}, nil
						}}
					}
				}, nil)
				want := sdk.Availability{Available: true, Reason: detectReasonInvalid}
				if name == "fits" {
					want.Reason = reason
				}
				if detections := fixture.host.Detect(context.Background()); len(detections) != 1 || detections[0].Availability != want {
					test.Errorf("detected %+v, want %+v", detections, want)
				}
			})
		})
	}
}

// AC-5 (settled: shutdown reaches module calls): closing the host cancels a
// call in progress, so a Collect that hangs is given up a second after the
// host stops, not at its deadline; and one that minds its context returns
// at once.
func TestClosingTheHostEndsCallsInProgress(test *testing.T) {
	for fault, want := range map[string]time.Duration{
		faultinjection.FaultHang: time.Second + gracePeriod,
		faultinjection.FaultSlow: time.Second + faultinjection.SlowOverrun,
	} {
		test.Run(fault, func(test *testing.T) {
			synctest.Test(test, func(test *testing.T) {
				fixture := newFixture(test, nil)
				fixture.apply(test, enable(fmt.Sprintf(`{"collect":%q}`, fault), 1))
				started := time.Now()
				time.AfterFunc(time.Second, fixture.host.Close)
				fixture.host.Collect(context.Background())
				if took := time.Since(started); took != want {
					test.Errorf("Collect returned after %v, want %v", took, want)
				}
			})
		})
	}
}

// AC-5 (settled: deadlines): Detect and Collect keep their own deadlines
// whatever the caller's; only Execute takes a caller's shorter one.
func TestDetectAndCollectKeepTheirOwnDeadlines(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		// Answers after three seconds, within both of their own deadlines.
		inThreeSeconds := func(ctx context.Context) error {
			select {
			case <-time.After(3 * time.Second):
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		fixture := newFixtureOf(test, func(probe *faultinjection.Probe) sdk.Constructor {
			return func() sdk.Module {
				return &variant{
					Module: probe.Constructor()(),
					detect: func(ctx context.Context) (sdk.Availability, error) {
						return sdk.Availability{Available: true}, inThreeSeconds(ctx)
					},
					collect: func(ctx context.Context) ([]sdk.Sample, error) {
						return []sdk.Sample{{Name: "series", Value: 1}}, inThreeSeconds(ctx)
					},
				}
			}
		}, nil)
		fixture.apply(test, enable(`{}`, 1))
		callerContext, cancelCaller := context.WithTimeout(context.Background(), time.Second)
		defer cancelCaller()
		if samples := fixture.host.Collect(callerContext); len(samples) != 1 {
			test.Errorf("collected %d samples, want 1", len(samples))
		}
		callerContext, cancelCaller = context.WithTimeout(context.Background(), time.Second)
		defer cancelCaller()
		if detections := fixture.host.Detect(callerContext); len(detections) != 1 || !detections[0].Availability.Available {
			test.Errorf("detected %+v, want available", detections)
		}
		fixture.wantState(test, faultinjection.ModuleID, StateRunning, "")
	})
}

// AC-5 (task b's errors): a host in process answers as the plugin adapter
// does out of process: an undeclared capability gets sdk.ErrUnknownCapability
// without the module being called, and input over its size limit
// sdk.ErrTooLarge, as does output (above).
func TestExecuteErrorsMatchTheAdapters(test *testing.T) {
	synctest.Test(test, func(test *testing.T) {
		fixture := newFixture(test, nil)
		fixture.apply(test, enable(`{}`, 1))
		if _, executeError := fixture.execute("undeclared", `{}`); !errors.Is(executeError, sdk.ErrUnknownCapability) {
			test.Errorf("an undeclared capability returned %v, want sdk.ErrUnknownCapability", executeError)
		}
		oversized := fmt.Sprintf(`{"text":%q}`, strings.Repeat("x", sdk.MaximumInputSize))
		_, executeError := fixture.execute(faultinjection.CapabilityEcho, oversized)
		if !errors.Is(executeError, sdk.ErrTooLarge) || !errors.Is(executeError, ErrInputInvalid) {
			test.Errorf("oversized input returned %v, want sdk.ErrTooLarge and ErrInputInvalid", executeError)
		}
		if counts := fixture.probe.Counts(); counts.Execute != 0 {
			test.Errorf("Execute reached the module %d times", counts.Execute)
		}
		// The module itself, as the conformance suite calls it.
		module := faultinjection.NewProbe().Constructor()()
		if _, moduleError := module.Execute(context.Background(), "undeclared", []byte(`{}`)); !errors.Is(moduleError, sdk.ErrUnknownCapability) {
			test.Errorf("the fault-injection module returned %v, want sdk.ErrUnknownCapability", moduleError)
		}
	})
}
