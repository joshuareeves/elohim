package httpserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"elohim/internal/hub/history"
	"elohim/internal/hub/settings"
	"elohim/internal/shared/agentprotocol"
)

// Tests for spec m1/metrics-store; AC numbers refer to it.

// metricAPI is the real operations over a registry with one machine and a
// metric store, both fresh.
type metricAPI struct {
	*machineAPI
	machineID string
	store     *history.SQLiteStore
}

func newMetricAPI(test *testing.T) metricAPI {
	test.Helper()
	api := newMachineAPI(test)
	store, openError := history.Open(context.Background(), history.Config{
		Path: filepath.Join(test.TempDir(), "metrics.db"), IsFirstStart: true,
		Settings: settings.NewStore(api.mainDatabase, api.auditLog, make(chan struct{}, 1)),
		Now:      func() time.Time { return api.current }, Logger: slog.New(slog.DiscardHandler),
	})
	if openError != nil {
		test.Fatal(openError)
	}
	test.Cleanup(func() {
		if closeError := store.Close(); closeError != nil {
			test.Error(closeError)
		}
	})
	api.operations.metrics = store
	return metricAPI{machineAPI: api, machineID: api.register(test, `{"address": "nas.example.com", "displayName": "NAS", "platform": "docker"}`).MachineID, store: store}
}

// storeDiskSample stores one sample of core.disk_used_bytes, taken age ago.
func (api metricAPI) storeDiskSample(test *testing.T, machineID string, age time.Duration, value float64, labels map[string]string) {
	test.Helper()
	drops, writeError := api.store.Write(context.Background(), machineID, []*agentprotocol.MetricSample{{
		Namespace: "core", Name: "disk_used_bytes", Labels: labels, TimestampUnixMilliseconds: api.current.Add(-age).UnixMilli(), Value: value,
	}})
	if writeError != nil || drops != (history.Drops{}) {
		test.Fatalf("storing a sample dropped %+v and returned %v", drops, writeError)
	}
}

// get returns the status and the body of a GET of target, and checks that a
// 400 or 404 is a problem.
func (api metricAPI) get(test *testing.T, target string) (status int, body string) {
	test.Helper()
	response, _ := serve(api.operations, newRequest(http.MethodGet, target, nil))
	if response.Code != http.StatusOK {
		checkProblem(test, response, response.Code)
	}
	return response.Code, strings.TrimSpace(response.Body.String())
}

// historyPath is the path of the machine's history with a query of the last
// hour's disk_used_bytes, which parameters, if any, are added to.
func (api metricAPI) historyPath(parameters string) string {
	return fmt.Sprintf("/api/v1/machines/%s/metrics?name=core.disk_used_bytes&from=%d&to=%d%s",
		api.machineID, api.current.Add(-time.Hour).UnixMilli(), api.current.UnixMilli(), parameters)
}

// AC-11: the history comes as the contract has it: merged into as many
// points as asked for, 300 by default, with the labels and the distance
// between points.
func TestMachineMetricsReturnsTheHistory(test *testing.T) {
	api := newMetricAPI(test)
	api.storeDiskSample(test, api.machineID, 30*time.Second, 4, map[string]string{"mount": "/var"})
	api.storeDiskSample(test, api.machineID, 15*time.Second, 1.5, map[string]string{"mount": "/var"})
	api.storeDiskSample(test, api.machineID, 15*time.Second, 7, nil)
	now := api.current.UnixMilli()

	status, body := api.get(test, api.historyPath(""))
	want := fmt.Sprintf(`{"pointIntervalMilliseconds":15000,"series":[`+
		`{"labels":{"mount":"/var"},"name":"core.disk_used_bytes","points":[[%d,4,4,4],[%d,1.5,1.5,1.5]]},`+
		`{"labels":{},"name":"core.disk_used_bytes","points":[[%d,7,7,7]]}]}`, now-30_000, now-15_000, now-15_000)
	if status != http.StatusOK || body != want {
		test.Errorf("the history is %d %s, want 200 %s", status, body, want)
	}

	// The test's clock stands at a whole half hour: two buckets of it.
	status, body = api.get(test, api.historyPath("&points=2&label[mount]=/var"))
	want = fmt.Sprintf(`{"pointIntervalMilliseconds":1800000,"series":[`+
		`{"labels":{"mount":"/var"},"name":"core.disk_used_bytes","points":[[%d,2.75,1.5,4]]}]}`, now-1_800_000)
	if status != http.StatusOK || body != want {
		test.Errorf("the history in two points is %d %s, want 200 %s", status, body, want)
	}

	// The limits themselves are allowed.
	for _, query := range []string{"from=0&to=253402300799999&points=1", "from=253402300799998&to=253402300799999&points=1000"} {
		target := fmt.Sprintf("/api/v1/machines/%s/metrics?name=core.disk_used_bytes&%s", api.machineID, query)
		if status, body := api.get(test, target); status != http.StatusOK {
			test.Errorf("%s gave %d %s, want 200", query, status, body)
		}
	}
	// Without points it's 300: one collection more than that is merged.
	for collectionCount, wantInterval := range map[int64]int{300: 15_000, 301: 30_000} {
		target := fmt.Sprintf("/api/v1/machines/%s/metrics?name=core.disk_used_bytes&from=%d&to=%d", api.machineID, now-collectionCount*15_000, now)
		if _, body := api.get(test, target); !strings.HasPrefix(body, fmt.Sprintf(`{"pointIntervalMilliseconds":%d,`, wantInterval)) {
			test.Errorf("%d collections without points are %s, want a point every %d ms", collectionCount, body, wantInterval)
		}
	}
}

// AC-11, AC-12: whatever matches nothing is an empty list, never null, and an
// unknown machine is a 404.
func TestMetricsOfNothing(test *testing.T) {
	api := newMetricAPI(test)
	api.storeDiskSample(test, api.machineID, 15*time.Second, 7, map[string]string{"mount": "/var"})
	for target, want := range map[string]string{
		api.historyPath("&label[mount]=/srv"):                              `{"pointIntervalMilliseconds":15000,"series":[]}`,
		strings.Replace(api.historyPath(""), "disk_used", "disk_total", 1): `{"pointIntervalMilliseconds":15000,"series":[]}`,
		"/api/v1/metrics/latest?name=core.uptime_seconds":                  `{"samples":[]}`,
	} {
		if status, body := api.get(test, target); status != http.StatusOK || body != want {
			test.Errorf("%s gave %d %s, want 200 %s", target, status, body, want)
		}
	}
	for _, machineID := range []string{"aaaaaaaaaaaaaaaaaaaaaaaaaa", "nothing", "%27"} {
		if status, body := api.get(test, strings.Replace(api.historyPath(""), api.machineID, machineID, 1)); status != http.StatusNotFound {
			test.Errorf("the history of machine %s gave %d %s, want 404", machineID, status, body)
		}
	}
}

// AC-11: any label name that a series can have works as a filter, also one
// that is a parameter's name, with the brackets encoded or not, and so does
// any value.
func TestLabelFiltersTakeAnyValidLabel(test *testing.T) {
	api := newMetricAPI(test)
	names := []string{"from", "to", "name", "points", "label", "_", "__proto__", "a0_", strings.Repeat("n", 64)}
	values := []string{"/var", "a=b&c", "[x]", "100%", "ü + ö", "null", "0", strings.Repeat("v", 256)}
	for nameIndex, name := range names {
		value := values[nameIndex%len(values)]
		api.storeDiskSample(test, api.machineID, 15*time.Second, float64(nameIndex), map[string]string{name: value, "other": "label"})
		for _, brackets := range [][2]string{{"[", "]"}, {"%5B", "%5D"}} {
			filter := fmt.Sprintf("&label%s%s%s=%s", brackets[0], name, brackets[1], url.QueryEscape(value))
			status, body := api.get(test, api.historyPath(filter+"&label[other]=label"))
			wantPoint := fmt.Sprintf(`,%d,%d,%d]]}]}`, nameIndex, nameIndex, nameIndex)
			if status != http.StatusOK || strings.Count(body, `"labels"`) != 1 || !strings.HasSuffix(body, wantPoint) {
				test.Errorf("%s gave %d %s, want the one series with this label", filter, status, body)
			}
		}
	}
}

// AC-11: input outside the limits is refused with 400, and so is anything in
// the query that would otherwise be ignored or misread.
func TestMachineMetricsRefusesInvalidInput(test *testing.T) {
	api := newMetricAPI(test)
	now := api.current.UnixMilli()
	base := fmt.Sprintf("/api/v1/machines/%s/metrics?", api.machineID)
	times := fmt.Sprintf("&from=%d&to=%d", now-1000, now)
	var nineLabels strings.Builder
	for labelIndex := range 9 {
		fmt.Fprintf(&nineLabels, "&label[l%d]=x", labelIndex)
	}
	for _, query := range []string{
		"", "name=core.load_average", "name=core.load_average&from=1", "name=core.load_average&to=1", times[1:],
		// Times.
		"name=core.load_average&from=5&to=5", "name=core.load_average&from=6&to=5", "name=core.load_average&from=-1&to=5",
		"name=core.load_average&from=0&to=253402300800000", "name=core.load_average&from=0.5&to=5", "name=core.load_average&from=&to=5",
		"name=core.load_average&from=1e3&to=5000", "name=core.load_average&from=0&to=99999999999999999999",
		// Points.
		"name=core.load_average&points=0" + times, "name=core.load_average&points=1001" + times, "name=core.load_average&points=-1" + times,
		"name=core.load_average&points=" + times, "name=core.load_average&points=ten" + times,
		// Names.
		"name=" + times, "name=load_average" + times, "name=.load_average" + times, "name=core." + times, "name=Core.load_average" + times,
		"name=core.load.average" + times, "name=core.load%00" + times, "name=" + strings.Repeat("c", 33) + ".load" + times,
		"name=core." + strings.Repeat("l", 129) + times,
		// Labels.
		"name=core.load_average&label[mount]=" + times, "name=core.load_average&label[Mount]=/var" + times, "name=core.load_average&label[]=/var" + times,
		"name=core.load_average&label[" + strings.Repeat("l", 65) + "]=/var" + times, "name=core.load_average&label[mount]=a%0Ab" + times,
		"name=core.load_average&label[mount]=%FF" + times, "name=core.load_average&label[mount]=" + strings.Repeat("v", 257) + times,
		fmt.Sprintf("name=core.load_average%s%s", nineLabels.String(), times),
		// Filters written another way.
		"name=core.load_average&label=mount" + times, "name=core.load_average&label[mount=/var" + times, "name=core.load_average&label[[mount]]=/var" + times,
		"name=core.load_average&label[mount][0]=/var" + times, "name=core.load_average&label[mount]x=/var" + times,
		"name=core.load_average&Label[mount]=/var" + times, "name=core.load_average&label.mount=/var" + times,
		// Unknown, or given twice, also with one value or another spelling.
		"name=core.load_average&mount=/var" + times, "name=core.load_average&Points=3" + times, "name=core.load_average&=3" + times,
		"name=core.load_average&name=core.load_average" + times, "name=core.load_average&points=3&points=3" + times, "name=core.load_average&from=1" + times,
		"name=core.load_average&label[mount]=/a&label[mount]=/b" + times, "name=core.load_average&label[mount]=/a&label%5Bmount%5D=/a" + times,
		// Encoded wrongly, which is otherwise left out.
		"name=core.load_average&label[mount]=%zz" + times, "name=core.load_average;points=3" + times,
	} {
		if status, body := api.get(test, base+query); status != http.StatusBadRequest {
			test.Errorf("%q gave %d %s, want 400", query, status, body)
		}
	}

	// The generated code reads this as an empty label, which is refused too,
	// but for a reason that would mislead.
	if _, body := api.get(test, fmt.Sprintf("%sname=core.load_average&label[mount]=/a&label[mount]=/b%s", base, times)); !strings.Contains(body, "a parameter twice") {
		test.Errorf("a label given twice gave %s, want that as the reason", body)
	}
}

// AC-12: the latest samples come as the contract has it, for all machines.
func TestLatestMetricsReturnsTheNewestOfEachSeries(test *testing.T) {
	api := newMetricAPI(test)
	const otherMachineID = "zzzzzzzzzzzzzzzzzzzzzzzzzz"
	api.storeDiskSample(test, otherMachineID, 20*time.Hour, 3, nil)
	api.storeDiskSample(test, api.machineID, 15*time.Second, 2.5, map[string]string{"mount": "/var"})
	api.storeDiskSample(test, api.machineID, 30*time.Second, 1, map[string]string{"mount": "/var"})
	now := api.current.UnixMilli()

	status, body := api.get(test, "/api/v1/metrics/latest?name=core.disk_used_bytes")
	want := fmt.Sprintf(`{"samples":[{"labels":{"mount":"/var"},"machineId":"%s","time":%d,"value":2.5},`+
		`{"labels":{},"machineId":"%s","time":%d,"value":3}]}`, api.machineID, now-15_000, otherMachineID, now-72_000_000)
	if status != http.StatusOK || body != want {
		test.Errorf("the latest samples are %d %s, want 200 %s", status, body, want)
	}

	for _, query := range []string{
		"", "?name=", "?name=disk_used_bytes", "?name=core.Disk", "?name=core.load_average&name=core.load_average",
		"?name=core.load_average&label[mount]=/var", "?name=core.load_average&machine=x", "?name=core.load_average&x=%zz",
	} {
		if status, body := api.get(test, "/api/v1/metrics/latest"+query); status != http.StatusBadRequest {
			test.Errorf("%q gave %d %s, want 400", query, status, body)
		}
	}
}

// failingMetricsStore is a MetricsStore whose reads fail with readError.
type failingMetricsStore struct {
	history.MetricsStore
	readError error
}

func (store failingMetricsStore) ReadHistory(context.Context, history.Query) (history.Answer, error) {
	return history.Answer{}, store.readError
}

func (store failingMetricsStore) ReadLatest(context.Context, string, string) ([]history.LatestSample, error) {
	return nil, store.readError
}

// AC-11, AC-12: a read that took too long is a 503 with the reason and a
// warning in the log. A read that failed is an error there, also if
// something else than the request was canceled, but not if the client gave
// up on the request.
func TestFailedMetricReadsAreLoggedByWhatEndedThem(test *testing.T) {
	api := newMetricAPI(test)
	canceledContext, cancel := context.WithCancel(context.Background())
	cancel()
	timeoutError := fmt.Errorf("reading: %w: %w", history.ErrReadTimeout, context.DeadlineExceeded)
	for _, example := range []struct {
		name           string
		requestContext context.Context
		store          history.MetricsStore
		wantStatus     int
		wantLevel      string
	}{
		{"took too long", context.Background(), failingMetricsStore{readError: timeoutError}, http.StatusServiceUnavailable, "WARN"},
		{"failed", context.Background(), failingMetricsStore{readError: errors.New(internalErrorText)}, http.StatusInternalServerError, "ERROR"},
		{
			"something else was canceled", context.Background(),
			failingMetricsStore{readError: fmt.Errorf("reading: %w", context.Canceled)}, http.StatusInternalServerError, "ERROR",
		},
		{"something else timed out", context.Background(), failingMetricsStore{readError: context.DeadlineExceeded}, http.StatusInternalServerError, "ERROR"},
		{"client gave up", canceledContext, api.store, statusClientClosedRequest, "INFO"},
		{"client gave up on a slow read", canceledContext, failingMetricsStore{readError: timeoutError}, statusClientClosedRequest, "INFO"},
	} {
		api.operations.metrics = example.store
		for _, target := range []string{api.historyPath(""), "/api/v1/metrics/latest?name=core.disk_used_bytes"} {
			response, logs := serve(api.operations, newRequest(http.MethodGet, target, nil).WithContext(example.requestContext))
			if response.Code != example.wantStatus {
				test.Errorf("%s: %s gave %d, want %d", example.name, target, response.Code, example.wantStatus)
			}
			if example.wantStatus == http.StatusServiceUnavailable {
				if detail := checkProblem(test, response, example.wantStatus); detail != "Reading this metric took too long." {
					test.Errorf("%s: the reason is %q", example.name, detail)
				}
			}
			// The request's own line comes last.
			operationLine, _, _ := strings.Cut(logs, "\n")
			if !strings.Contains(operationLine, fmt.Sprintf(`"level":"%s"`, example.wantLevel)) || !strings.Contains(operationLine, `"error":`) {
				test.Errorf("%s: %s logged %s, want the error at level %s", example.name, target, logs, example.wantLevel)
			}
		}
	}
}
