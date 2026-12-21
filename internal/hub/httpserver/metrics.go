package httpserver

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"elohim/internal/hub/history"
	"elohim/internal/shared/agentprotocol"
)

// Limits on the parameters of the metric operations, as api/openapi.yaml
// gives them.
const (
	// maximumQueryTime is the last millisecond of the year 9999.
	maximumQueryTime     = 253402300799999
	defaultHistoryPoints = 300
	maximumHistoryPoints = 1000
)

// labelFilterPattern is how the query parameter of a label filter is
// written. What is between the brackets is checked as any label name is.
var labelFilterPattern = regexp.MustCompile(`^label\[[^\[\]]*\]$`)

// queryRule is what the query of an operation may hold.
type queryRule struct {
	parameters          map[string]struct{}
	acceptsLabelFilters bool
}

// queryRules are the operations whose queries are checked by
// refuseUnclearQueries, by operation ID as the generated code has it.
var queryRules = map[string]queryRule{
	"GetMachineMetrics": {parameters: map[string]struct{}{"name": {}, "from": {}, "to": {}, "points": {}}, acceptsLabelFilters: true},
	"GetLatestMetrics":  {parameters: map[string]struct{}{"name": {}}},
	"ListModuleEvents":  {parameters: map[string]struct{}{"module": {}, "event": {}}},
	"GetScreen":         {parameters: map[string]struct{}{"machine": {}}},
}

// refuseUnclearQueries is the strict-server middleware that answers 400 to a
// query with a parameter the operation doesn't have or one given twice, for
// the operations in queryRules. The generated code ignores the first (so
// mount=/var would return every mount) and doesn't report the second for a
// label filter. It also takes label[[mount and the like for label[mount]:
// once the names have passed here, what it has read from the query is right.
func refuseUnclearQueries(next StrictHandlerFunc, operationID string) StrictHandlerFunc {
	rule, hasRule := queryRules[operationID]
	if !hasRule {
		return next
	}
	return func(ctx context.Context, writer http.ResponseWriter, request *http.Request, requestObject any) (any, error) {
		if detail := rule.check(request.URL.RawQuery); detail != "" {
			writeProblem(writer, http.StatusBadRequest, detail)
			// The generated code writes nothing more for a nil response.
			return nil, nil
		}
		return next(ctx, writer, request, requestObject)
	}
}

// check returns why rawQuery is refused, or "" if it isn't.
func (rule queryRule) check(rawQuery string) (detail string) {
	parameters, parseError := url.ParseQuery(rawQuery)
	if parseError != nil {
		return "The query isn't correctly encoded."
	}
	for name, values := range parameters {
		_, isParameter := rule.parameters[name]
		if !isParameter && (!rule.acceptsLabelFilters || !labelFilterPattern.MatchString(name)) {
			if rule.acceptsLabelFilters {
				return "The query has an unknown parameter. A label filter is written as label[<name>]=<value>."
			}
			return "The query has an unknown parameter."
		}
		if len(values) > 1 {
			return "The query has a parameter twice."
		}
	}
	return ""
}

// parseMetric splits fullName, a metric's namespace.name. If it or a label
// filter isn't one that a stored series could have, it returns why as detail.
func parseMetric(fullName string, labelFilters map[string]string) (namespace, name, detail string) {
	namespace, name, hasNamespace := strings.Cut(fullName, ".")
	if !hasNamespace {
		return "", "", "The metric's name must be written as namespace.name."
	}
	// Checked as a sample, so that the limits are those of what is stored.
	rejection := agentprotocol.CheckMetricSample(&agentprotocol.MetricSample{Namespace: namespace, Name: name, Labels: labelFilters})
	if rejection != "" {
		return "", "", fmt.Sprintf("No metric can have this name and these labels (%s).", rejection)
	}
	return namespace, name, ""
}

// parseHistoryQuery checks the parameters of GetMachineMetrics and returns
// them as a query to the store, or why they are refused as detail.
func parseHistoryQuery(machineID string, parameters GetMachineMetricsParams) (query history.Query, detail string) {
	var labelFilters map[string]string
	if parameters.Label != nil {
		labelFilters = *parameters.Label
	}
	namespace, name, detail := parseMetric(parameters.Name, labelFilters)
	if detail != "" {
		return history.Query{}, detail
	}
	if parameters.From < 0 || parameters.To > maximumQueryTime {
		return history.Query{}, "The times must be in Unix milliseconds, from 1970 to the year 9999."
	}
	if parameters.From >= parameters.To {
		return history.Query{}, "The start of the range must be before its end."
	}
	points := defaultHistoryPoints
	if parameters.Points != nil {
		points = *parameters.Points
	}
	if points < 1 || points > maximumHistoryPoints {
		return history.Query{}, fmt.Sprintf("The number of points must be from 1 to %d.", maximumHistoryPoints)
	}
	return history.Query{
		MachineID: machineID, Namespace: namespace, Name: name, Labels: labelFilters,
		From: parameters.From, To: parameters.To, Points: points,
	}, ""
}

// GetMachineMetrics returns a metric's history on one machine, downsampled
// for a chart.
func (operations operations) GetMachineMetrics(ctx context.Context, request GetMachineMetricsRequestObject) (GetMachineMetricsResponseObject, error) {
	query, detail := parseHistoryQuery(request.Id, request.Params)
	if detail != "" {
		return GetMachineMetrics400ApplicationProblemPlusJSONResponse{
			ProblemApplicationProblemPlusJSONResponse(newProblem(http.StatusBadRequest, detail)),
		}, nil
	}
	exists, lookupError := operations.machines.Exists(ctx, request.Id)
	if lookupError != nil {
		return nil, lookupError
	}
	if !exists {
		return GetMachineMetrics404ApplicationProblemPlusJSONResponse(newProblem(http.StatusNotFound, "No machine has this ID.")), nil
	}
	answer, readError := operations.metrics.ReadHistory(ctx, query)
	if readError != nil {
		return nil, readError
	}
	series := make([]MetricSeries, 0, len(answer.Series))
	for _, storedSeries := range answer.Series {
		points := make([][]float64, 0, len(storedSeries.Points))
		for _, point := range storedSeries.Points {
			points = append(points, []float64{float64(point.Time), point.Average, point.Minimum, point.Maximum})
		}
		series = append(series, MetricSeries{Name: request.Params.Name, Labels: storedSeries.Labels, Points: points})
	}
	return GetMachineMetrics200JSONResponse{PointIntervalMilliseconds: answer.PointIntervalMilliseconds, Series: series}, nil
}

// GetLatestMetrics returns the newest sample of a metric for every machine
// and series.
func (operations operations) GetLatestMetrics(ctx context.Context, request GetLatestMetricsRequestObject) (GetLatestMetricsResponseObject, error) {
	namespace, name, detail := parseMetric(request.Params.Name, nil)
	if detail != "" {
		return GetLatestMetrics400ApplicationProblemPlusJSONResponse{
			ProblemApplicationProblemPlusJSONResponse(newProblem(http.StatusBadRequest, detail)),
		}, nil
	}
	latestSamples, readError := operations.metrics.ReadLatest(ctx, history.LatestQuery{Namespace: namespace, Names: []string{name}})
	if readError != nil {
		return nil, readError
	}
	samples := make([]LatestMetricSample, 0, len(latestSamples))
	for _, sample := range latestSamples {
		samples = append(samples, LatestMetricSample{MachineId: sample.MachineID, Labels: sample.Labels, Time: sample.Time, Value: sample.Value})
	}
	return GetLatestMetrics200JSONResponse{Samples: samples}, nil
}
