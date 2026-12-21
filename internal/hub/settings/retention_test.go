package settings

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"elohim/internal/hub/audit"
)

// Tests for spec m1/metrics-store; AC numbers refer to it.

func setHours(hours int) *HoursChange { return &HoursChange{Hours: hours} }

// retentionHours returns the three retention settings, raw first.
func retentionHours(values Values) [3]int {
	return [3]int{values.MetricsRawRetentionHours, values.MetricsOneMinuteRetentionHours, values.MetricsTenMinuteRetentionHours}
}

// invalidNames returns the fields that updateError, which must be an
// *InvalidUpdateError or nil, names, in order.
func invalidNames(test *testing.T, updateError error) []Name {
	test.Helper()
	if updateError == nil {
		return nil
	}
	invalidUpdate, isInvalid := errors.AsType[*InvalidUpdateError](updateError)
	if !isInvalid {
		test.Fatalf("Update returned %v, want an *InvalidUpdateError", updateError)
	}
	names := make([]Name, 0, len(invalidUpdate.Fields))
	for _, field := range invalidUpdate.Fields {
		names = append(names, field.Name)
		if field.Detail == "" {
			test.Errorf("%s has no detail", field.Name)
		}
	}
	return names
}

// AC-10: the retention settings start at 24 hours, 7 days and 30 days, can
// be changed, and go back to those when cleared.
func TestRetentionSettingsHaveDefaults(test *testing.T) {
	store := newTestStore(test)
	if hours := retentionHours(store.mustGet(test)); hours != [3]int{24, 168, 720} {
		test.Errorf("new settings keep %v hours, want 24, 168 and 720", hours)
	}

	updatedValues := store.mustUpdate(test, Update{MetricsRawRetentionHours: setHours(48), MetricsTenMinuteRetentionHours: setHours(8760)})
	if hours := retentionHours(updatedValues); hours != [3]int{48, 168, 8760} || !reflect.DeepEqual(store.mustGet(test), updatedValues) {
		test.Errorf("Update returned %v and stored %v, want 48, 168 and 8760", hours, retentionHours(store.mustGet(test)))
	}

	defaults := &HoursChange{SetsDefault: true}
	clearedValues := store.mustUpdate(test, Update{
		MetricsRawRetentionHours: defaults, MetricsOneMinuteRetentionHours: defaults, MetricsTenMinuteRetentionHours: defaults,
	})
	if !reflect.DeepEqual(clearedValues, DefaultValues()) || !reflect.DeepEqual(store.mustGet(test), DefaultValues()) {
		test.Errorf("after clearing, Update returned %+v, want %+v", clearedValues, DefaultValues())
	}
}

// AC-10: the bounds of each retention setting, each with the other two set
// so that their order is right. A refused change names only its own field.
func TestRetentionSettingsHaveBounds(test *testing.T) {
	widest := Update{MetricsOneMinuteRetentionHours: setHours(168), MetricsTenMinuteRetentionHours: setHours(17_520)}
	cases := map[Name]struct {
		maximum int
		update  func(hours int) Update
	}{
		NameMetricsRawRetentionHours: {168, func(hours int) Update { return Update{MetricsRawRetentionHours: setHours(hours)} }},
		NameMetricsOneMinuteRetentionHours: {720, func(hours int) Update {
			return Update{MetricsOneMinuteRetentionHours: setHours(hours)}
		}},
		NameMetricsTenMinuteRetentionHours: {17_520, func(hours int) Update {
			return Update{MetricsOneMinuteRetentionHours: setHours(24), MetricsTenMinuteRetentionHours: setHours(hours)}
		}},
	}
	for name, testCase := range cases {
		test.Run(string(name), func(test *testing.T) {
			for _, hours := range []int{24, testCase.maximum} {
				store := newTestStore(test)
				store.mustUpdate(test, widest)
				if _, updateError := store.Update(context.Background(), testCase.update(hours), nil, testSourceIP); updateError != nil {
					test.Errorf("%d hours refused: %v", hours, updateError)
				}
			}
			for _, hours := range []int{-24, 0, 23, testCase.maximum + 1} {
				store := newTestStore(test)
				before := store.mustUpdate(test, widest)
				_, updateError := store.Update(context.Background(), testCase.update(hours), nil, testSourceIP)
				if names := invalidNames(test, updateError); !reflect.DeepEqual(names, []Name{name}) {
					test.Errorf("%d hours: invalid fields %v, want %s", hours, names, name)
				}
				if after := store.mustGet(test); !reflect.DeepEqual(after, before) {
					test.Errorf("%d hours: settings %+v after a refused change, want %+v", hours, after, before)
				}
			}
		})
	}
}

// AC-10: each tier is kept at least as long as the one before, judged by the
// values as they would be after the change. A refusal names the fields that
// were sent and break the order.
func TestRetentionTiersStayInOrder(test *testing.T) {
	const raw, oneMinute, tenMinute = NameMetricsRawRetentionHours, NameMetricsOneMinuteRetentionHours, NameMetricsTenMinuteRetentionHours
	setsDefault := &HoursChange{SetsDefault: true}
	for name, testCase := range map[string]struct {
		update Update
		want   []Name
	}{
		"all equal": {Update{
			MetricsRawRetentionHours: setHours(100), MetricsOneMinuteRetentionHours: setHours(100), MetricsTenMinuteRetentionHours: setHours(100),
		}, nil},
		"raised together, though raw passes the old one-minute age": {Update{
			MetricsRawRetentionHours: setHours(168), MetricsOneMinuteRetentionHours: setHours(200),
		}, nil},
		"raw above the stored one-minute age":        {Update{MetricsRawRetentionHours: setHours(121)}, []Name{raw}},
		"one-minute below the stored raw age":        {Update{MetricsOneMinuteRetentionHours: setHours(47)}, []Name{oneMinute}},
		"one-minute above the stored ten-minute age": {Update{MetricsOneMinuteRetentionHours: setHours(241)}, []Name{oneMinute}},
		"ten-minute below the stored one-minute age": {Update{MetricsTenMinuteRetentionHours: setHours(119)}, []Name{tenMinute}},
		"both of a pair sent": {Update{
			MetricsRawRetentionHours: setHours(60), MetricsOneMinuteRetentionHours: setHours(59),
		}, []Name{raw, oneMinute}},
		"a field that breaks nothing isn't named": {Update{
			MetricsRawRetentionHours: setHours(50), MetricsTenMinuteRetentionHours: setHours(110),
		}, []Name{tenMinute}},
		"all the wrong way round": {Update{
			MetricsRawRetentionHours: setHours(100), MetricsOneMinuteRetentionHours: setHours(90), MetricsTenMinuteRetentionHours: setHours(80),
		}, []Name{raw, oneMinute, tenMinute}},
		"a default that passes the stored ten-minute age": {Update{
			MetricsOneMinuteRetentionHours: setsDefault, MetricsTenMinuteRetentionHours: setHours(150),
		}, []Name{oneMinute, tenMinute}},
	} {
		test.Run(name, func(test *testing.T) {
			store := newTestStore(test)
			before := store.mustUpdate(test, Update{
				MetricsRawRetentionHours: setHours(48), MetricsOneMinuteRetentionHours: setHours(120), MetricsTenMinuteRetentionHours: setHours(240),
			})
			// A valid change to another setting, refused along with the rest.
			testCase.update.AgentImageRepository = set("ghcr.io/owner/elohim-agent")

			_, updateError := store.Update(context.Background(), testCase.update, nil, testSourceIP)

			if names := invalidNames(test, updateError); !reflect.DeepEqual(names, testCase.want) {
				test.Errorf("invalid fields %v, want %v", names, testCase.want)
			}
			if after := store.mustGet(test); testCase.want != nil && !reflect.DeepEqual(after, before) {
				test.Errorf("settings %+v after a refused change, want %+v", after, before)
			}
		})
	}
}

// AC-10: each changed retention setting is audited with its old and new
// hours, the default included. A refused change and one to the same value
// aren't.
func TestRetentionChangesAreAudited(test *testing.T) {
	store := newTestStore(test)
	store.mustUpdate(test, Update{MetricsRawRetentionHours: setHours(24)})
	store.mustUpdate(test, Update{MetricsRawRetentionHours: setHours(48), MetricsTenMinuteRetentionHours: setHours(8760)})
	_, updateError := store.Update(context.Background(), Update{MetricsOneMinuteRetentionHours: setHours(47)}, nil, testSourceIP)
	if len(invalidNames(test, updateError)) != 1 {
		test.Error("an age below the raw one was accepted")
	}
	store.mustUpdate(test, Update{MetricsRawRetentionHours: &HoursChange{SetsDefault: true}, MetricsOneMinuteRetentionHours: &HoursChange{SetsDefault: true}})

	type audited struct {
		target             string
		oldHours, newHours any
	}
	records := store.auditRecords(test)
	got := make([]audited, 0, len(records))
	for _, record := range records {
		if record.Action != "setting.changed" || record.SourceIP != testSourceIP || record.Result != audit.ResultSuccess {
			test.Errorf("audit record %+v, want setting.changed from %s", record, testSourceIP)
		}
		got = append(got, audited{record.TargetID, record.Details["old"], record.Details["new"]})
	}
	want := []audited{
		{"metricsRawRetentionHours", 24.0, 48.0},
		{"metricsTenMinuteRetentionHours", 720.0, 8760.0},
		{"metricsRawRetentionHours", 48.0, 24.0},
	}
	if !reflect.DeepEqual(got, want) {
		test.Errorf("audited %+v, want %+v", got, want)
	}
}

// AC-10: a value outside the bounds is reported with the other invalid
// fields, in the order of the settings.
func TestRetentionBoundsAreReportedWithOtherInvalidFields(test *testing.T) {
	store := newTestStore(test)
	_, updateError := store.Update(context.Background(), Update{
		AgentImageRepository: set("not a repository"), MetricsTenMinuteRetentionHours: setHours(23), MetricsRawRetentionHours: setHours(169),
	}, nil, testSourceIP)
	want := []Name{NameAgentImageRepository, NameMetricsRawRetentionHours, NameMetricsTenMinuteRetentionHours}
	if names := invalidNames(test, updateError); !reflect.DeepEqual(names, want) {
		test.Errorf("invalid fields %v, want %v", names, want)
	}
	if updateError == nil || !strings.Contains(updateError.Error(), "metricsRawRetentionHours") {
		test.Errorf("the error %v doesn't name the fields", updateError)
	}
}
