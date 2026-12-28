package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"elohim/internal/shared/version"
)

const fixtureIndex = "<!doctype html><title>fixture app</title>"

var fixtureUI = fstest.MapFS{
	"index.html":             {Data: []byte(fixtureIndex)},
	"assets/index-abc123.js": {Data: []byte("console.log('fixture')")},
	"favicon.ico":            {Data: []byte("fixture icon")},
}

// failingOperations is an API implementation whose operations fail with an
// error carrying text that must never reach a client.
type failingOperations struct{}

const internalErrorText = "secret internal detail: /var/lib/elohim/master.key"

func (failingOperations) GetVersion(context.Context, GetVersionRequestObject) (GetVersionResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) GetSetup(context.Context, GetSetupRequestObject) (GetSetupResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) CompleteSetup(context.Context, CompleteSetupRequestObject) (CompleteSetupResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) GetSignedInUser(context.Context, GetSignedInUserRequestObject) (GetSignedInUserResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) SignIn(context.Context, SignInRequestObject) (SignInResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) SignOut(context.Context, SignOutRequestObject) (SignOutResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) ChangePassword(context.Context, ChangePasswordRequestObject) (ChangePasswordResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) GetSignInStep(context.Context, GetSignInStepRequestObject) (GetSignInStepResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) StartSignInOver(context.Context, StartSignInOverRequestObject) (StartSignInOverResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) EnterSignInCode(context.Context, EnterSignInCodeRequestObject) (EnterSignInCodeResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) ChooseNewPassword(context.Context, ChooseNewPasswordRequestObject) (ChooseNewPasswordResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) GetSignInSetup(context.Context, GetSignInSetupRequestObject) (GetSignInSetupResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) ConfirmSignInSetup(context.Context, ConfirmSignInSetupRequestObject) (ConfirmSignInSetupResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) GetSecondFactor(context.Context, GetSecondFactorRequestObject) (GetSecondFactorResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) TurnOnSecondFactor(context.Context, TurnOnSecondFactorRequestObject) (TurnOnSecondFactorResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) ReplaceAuthenticator(context.Context, ReplaceAuthenticatorRequestObject) (ReplaceAuthenticatorResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) GetAuthenticatorSetup(context.Context, GetAuthenticatorSetupRequestObject) (GetAuthenticatorSetupResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) CancelAuthenticatorSetup(context.Context, CancelAuthenticatorSetupRequestObject) (CancelAuthenticatorSetupResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) ConfirmAuthenticator(context.Context, ConfirmAuthenticatorRequestObject) (ConfirmAuthenticatorResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) RenewRecoveryCodes(context.Context, RenewRecoveryCodesRequestObject) (RenewRecoveryCodesResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) TurnOffSecondFactor(context.Context, TurnOffSecondFactorRequestObject) (TurnOffSecondFactorResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) GetScreen(context.Context, GetScreenRequestObject) (GetScreenResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) ListMachines(context.Context, ListMachinesRequestObject) (ListMachinesResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) GetMachine(context.Context, GetMachineRequestObject) (GetMachineResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) ChangeMachine(context.Context, ChangeMachineRequestObject) (ChangeMachineResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) GetMachineMetrics(context.Context, GetMachineMetricsRequestObject) (GetMachineMetricsResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) GetLatestMetrics(context.Context, GetLatestMetricsRequestObject) (GetLatestMetricsResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) GetMeterThresholds(context.Context, GetMeterThresholdsRequestObject) (GetMeterThresholdsResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) GetOverview(context.Context, GetOverviewRequestObject) (GetOverviewResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) RegisterMachine(context.Context, RegisterMachineRequestObject) (RegisterMachineResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) RequestMachineUpdate(context.Context, RequestMachineUpdateRequestObject) (RequestMachineUpdateResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) IssueMachineToken(context.Context, IssueMachineTokenRequestObject) (IssueMachineTokenResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) GetBackups(context.Context, GetBackupsRequestObject) (GetBackupsResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) CreateBackup(context.Context, CreateBackupRequestObject) (CreateBackupResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) RestoreBackup(context.Context, RestoreBackupRequestObject) (RestoreBackupResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) DeleteReplacedData(context.Context, DeleteReplacedDataRequestObject) (DeleteReplacedDataResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) GetRestoreNotice(context.Context, GetRestoreNoticeRequestObject) (GetRestoreNoticeResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) DismissRestoreNotice(context.Context, DismissRestoreNoticeRequestObject) (DismissRestoreNoticeResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) GetSettings(context.Context, GetSettingsRequestObject) (GetSettingsResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) UpdateSettings(context.Context, UpdateSettingsRequestObject) (UpdateSettingsResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) ListMachineModules(context.Context, ListMachineModulesRequestObject) (ListMachineModulesResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) SaveMachineModule(context.Context, SaveMachineModuleRequestObject) (SaveMachineModuleResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) RunModuleCapability(context.Context, RunModuleCapabilityRequestObject) (RunModuleCapabilityResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) ListModuleEvents(context.Context, ListModuleEventsRequestObject) (ListModuleEventsResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) GetModule(context.Context, GetModuleRequestObject) (GetModuleResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) GetRelease(context.Context, GetReleaseRequestObject) (GetReleaseResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) ListZones(context.Context, ListZonesRequestObject) (ListZonesResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) CreateZone(context.Context, CreateZoneRequestObject) (CreateZoneResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) GetZone(context.Context, GetZoneRequestObject) (GetZoneResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) ChangeZone(context.Context, ChangeZoneRequestObject) (ChangeZoneResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

func (failingOperations) DeleteZone(context.Context, DeleteZoneRequestObject) (DeleteZoneResponseObject, error) {
	return nil, errors.New(internalErrorText)
}

// panickingOperations is an API implementation whose operations panic, as a
// bug would.
type panickingOperations struct{}

func (panickingOperations) GetVersion(context.Context, GetVersionRequestObject) (GetVersionResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) GetSetup(context.Context, GetSetupRequestObject) (GetSetupResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) CompleteSetup(context.Context, CompleteSetupRequestObject) (CompleteSetupResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) GetSignedInUser(context.Context, GetSignedInUserRequestObject) (GetSignedInUserResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) SignIn(context.Context, SignInRequestObject) (SignInResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) SignOut(context.Context, SignOutRequestObject) (SignOutResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) ChangePassword(context.Context, ChangePasswordRequestObject) (ChangePasswordResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) GetSignInStep(context.Context, GetSignInStepRequestObject) (GetSignInStepResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) StartSignInOver(context.Context, StartSignInOverRequestObject) (StartSignInOverResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) EnterSignInCode(context.Context, EnterSignInCodeRequestObject) (EnterSignInCodeResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) ChooseNewPassword(context.Context, ChooseNewPasswordRequestObject) (ChooseNewPasswordResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) GetSignInSetup(context.Context, GetSignInSetupRequestObject) (GetSignInSetupResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) ConfirmSignInSetup(context.Context, ConfirmSignInSetupRequestObject) (ConfirmSignInSetupResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) GetSecondFactor(context.Context, GetSecondFactorRequestObject) (GetSecondFactorResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) TurnOnSecondFactor(context.Context, TurnOnSecondFactorRequestObject) (TurnOnSecondFactorResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) ReplaceAuthenticator(context.Context, ReplaceAuthenticatorRequestObject) (ReplaceAuthenticatorResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) GetAuthenticatorSetup(context.Context, GetAuthenticatorSetupRequestObject) (GetAuthenticatorSetupResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) CancelAuthenticatorSetup(context.Context, CancelAuthenticatorSetupRequestObject) (CancelAuthenticatorSetupResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) ConfirmAuthenticator(context.Context, ConfirmAuthenticatorRequestObject) (ConfirmAuthenticatorResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) RenewRecoveryCodes(context.Context, RenewRecoveryCodesRequestObject) (RenewRecoveryCodesResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) TurnOffSecondFactor(context.Context, TurnOffSecondFactorRequestObject) (TurnOffSecondFactorResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) GetScreen(context.Context, GetScreenRequestObject) (GetScreenResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) ListMachines(context.Context, ListMachinesRequestObject) (ListMachinesResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) GetMachine(context.Context, GetMachineRequestObject) (GetMachineResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) ChangeMachine(context.Context, ChangeMachineRequestObject) (ChangeMachineResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) GetMachineMetrics(context.Context, GetMachineMetricsRequestObject) (GetMachineMetricsResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) GetLatestMetrics(context.Context, GetLatestMetricsRequestObject) (GetLatestMetricsResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) GetMeterThresholds(context.Context, GetMeterThresholdsRequestObject) (GetMeterThresholdsResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) GetOverview(context.Context, GetOverviewRequestObject) (GetOverviewResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) RegisterMachine(context.Context, RegisterMachineRequestObject) (RegisterMachineResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) RequestMachineUpdate(context.Context, RequestMachineUpdateRequestObject) (RequestMachineUpdateResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) IssueMachineToken(context.Context, IssueMachineTokenRequestObject) (IssueMachineTokenResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) GetBackups(context.Context, GetBackupsRequestObject) (GetBackupsResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) CreateBackup(context.Context, CreateBackupRequestObject) (CreateBackupResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) RestoreBackup(context.Context, RestoreBackupRequestObject) (RestoreBackupResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) DeleteReplacedData(context.Context, DeleteReplacedDataRequestObject) (DeleteReplacedDataResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) GetRestoreNotice(context.Context, GetRestoreNoticeRequestObject) (GetRestoreNoticeResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) DismissRestoreNotice(context.Context, DismissRestoreNoticeRequestObject) (DismissRestoreNoticeResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) GetSettings(context.Context, GetSettingsRequestObject) (GetSettingsResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) UpdateSettings(context.Context, UpdateSettingsRequestObject) (UpdateSettingsResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) ListMachineModules(context.Context, ListMachineModulesRequestObject) (ListMachineModulesResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) SaveMachineModule(context.Context, SaveMachineModuleRequestObject) (SaveMachineModuleResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) RunModuleCapability(context.Context, RunModuleCapabilityRequestObject) (RunModuleCapabilityResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) ListModuleEvents(context.Context, ListModuleEventsRequestObject) (ListModuleEventsResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) GetModule(context.Context, GetModuleRequestObject) (GetModuleResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) GetRelease(context.Context, GetReleaseRequestObject) (GetReleaseResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) ListZones(context.Context, ListZonesRequestObject) (ListZonesResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) CreateZone(context.Context, CreateZoneRequestObject) (CreateZoneResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) GetZone(context.Context, GetZoneRequestObject) (GetZoneResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) ChangeZone(context.Context, ChangeZoneRequestObject) (ChangeZoneResponseObject, error) {
	panic(internalErrorText)
}

func (panickingOperations) DeleteZone(context.Context, DeleteZoneRequestObject) (DeleteZoneResponseObject, error) {
	panic(internalErrorText)
}

// fixtureBoundAddress is where the handler under test believes it listens.
var fixtureBoundAddress = &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8443}

// newRequestWithoutSession builds a request as a browser on the hub's own address
// would send it while nobody is signed in.
func newRequestWithoutSession(method, target string, body io.Reader) *http.Request {
	request := httptest.NewRequestWithContext(context.Background(), method, target, body)
	request.Host = fixtureBoundAddress.String()
	return request
}

// serve runs one request through the full handler stack and returns the
// response and everything logged while serving it.
func serve(api StrictServerInterface, request *http.Request) (*httptest.ResponseRecorder, string) {
	return serveBoundTo(fixtureBoundAddress, api, request)
}

func serveBoundTo(boundAddress net.Addr, api StrictServerInterface, request *http.Request) (*httptest.ResponseRecorder, string) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	recorder := httptest.NewRecorder()
	// No test served this way reaches the live channel (live_test.go).
	newHandler(logger, api, fixtureSessions{}, fixtureUI, boundAddress, nil).ServeHTTP(recorder, request)
	return recorder, logs.String()
}

// checkProblem asserts an RFC 9457 problem response with the given status,
// and returns its detail.
func checkProblem(test *testing.T, response *httptest.ResponseRecorder, wantStatus int) string {
	test.Helper()
	body := response.Body.String()
	if response.Code != wantStatus {
		test.Errorf("status %d, want %d (body %s)", response.Code, wantStatus, body)
	}
	if contentType := response.Header().Get("Content-Type"); contentType != problemContentType {
		test.Errorf("Content-Type %q, want %q", contentType, problemContentType)
	}
	var problem Problem
	if decodeError := json.Unmarshal([]byte(body), &problem); decodeError != nil {
		test.Fatalf("body %q isn't a problem: %v", body, decodeError)
	}
	if problem.Type != "about:blank" || problem.Status != wantStatus || problem.Title != http.StatusText(wantStatus) || problem.Detail == nil {
		test.Errorf("problem %+v, want type about:blank, status %d, title %q and a detail", problem, wantStatus, http.StatusText(wantStatus))
		return ""
	}
	return *problem.Detail
}

// AC-9: the version endpoint is served through the generated interface.
func TestGetVersionReturnsTheBuildVersion(test *testing.T) {
	response, _ := serve(operations{}, newRequest(http.MethodGet, "/api/v1/version", nil))

	body := response.Body.String()
	if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "application/json" {
		test.Fatalf("status %d, Content-Type %q, want 200 application/json", response.Code, response.Header().Get("Content-Type"))
	}
	var decoded map[string]any
	if decodeError := json.Unmarshal([]byte(body), &decoded); decodeError != nil {
		test.Fatal(decodeError)
	}
	if len(decoded) != 1 || decoded["version"] != version.String() {
		test.Errorf("body %s, want {\"version\": %q}", body, version.String())
	}
}

// AC-11: unknown API paths and wrong methods are problem details.
func TestUnmatchedAPIRequestsAreProblems(test *testing.T) {
	cases := []struct {
		method, path string
		wantStatus   int
		wantAllow    string
	}{
		{http.MethodGet, "/api/v1/nothing-here", http.StatusNotFound, ""},
		{http.MethodGet, "/api/", http.StatusNotFound, ""},
		{http.MethodDelete, "/api/v2/version", http.StatusNotFound, ""},
		{http.MethodPost, "/api/v1/version", http.StatusMethodNotAllowed, "GET, HEAD"},
	}
	for _, testCase := range cases {
		test.Run(fmt.Sprintf("%s %s", testCase.method, testCase.path), func(test *testing.T) {
			response, _ := serve(operations{}, newRequest(testCase.method, testCase.path, nil))
			checkProblem(test, response, testCase.wantStatus)
			if allow := response.Header().Get("Allow"); allow != testCase.wantAllow {
				test.Errorf("Allow %q, want %q", allow, testCase.wantAllow)
			}
		})
	}
}

// AC-11: a server error is a 500 problem with a generic detail; the error
// itself goes to the log only.
func TestServerErrorsAreGenericProblemsAndLogged(test *testing.T) {
	response, logs := serve(failingOperations{}, newRequest(http.MethodGet, "/api/v1/version", nil))

	detail := checkProblem(test, response, http.StatusInternalServerError)
	if strings.Contains(detail, "secret") {
		test.Errorf("detail %q leaks the internal error", detail)
	}
	if !strings.Contains(logs, internalErrorText) {
		test.Errorf("the internal error wasn't logged; logs:\n%s", logs)
	}
}

// AC-11: a panicking handler gives a 500 problem with the generic detail,
// and the panic is logged with its stack.
func TestPanicsAreGenericProblemsAndLoggedWithTheirStack(test *testing.T) {
	response, logs := serve(panickingOperations{}, newRequest(http.MethodGet, "/api/v1/version", nil))

	detail := checkProblem(test, response, http.StatusInternalServerError)
	if detail != internalErrorDetail {
		test.Errorf("detail %q, want the generic %q", detail, internalErrorDetail)
	}
	if response.Header().Get("Content-Security-Policy") == "" {
		test.Error("the 500 after a panic has no security headers")
	}
	var panicEntry map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(logs), "\n") {
		var entry map[string]any
		if decodeError := json.Unmarshal([]byte(line), &entry); decodeError != nil {
			test.Fatalf("log line %q isn't JSON: %v", line, decodeError)
		}
		if entry["msg"] == "HTTP handler panicked" {
			panicEntry = entry
		}
	}
	stack, _ := panicEntry["stack"].(string)
	if panicEntry["panic"] != internalErrorText || !strings.Contains(stack, "panickingOperations") {
		test.Errorf("panic log %v, want the panic value and a stack through panickingOperations", panicEntry)
	}
}

// AC-19: on loopback, a request whose Host doesn't name the hub is refused,
// which blocks DNS rebinding. The hub's own names are accepted on any port,
// or none (port 443, SSH forwards).
func TestLoopbackHubRefusesForeignHostHeaders(test *testing.T) {
	cases := []struct {
		host       string
		wantStatus int
	}{
		{"127.0.0.1:8443", http.StatusOK},
		{"127.0.0.1", http.StatusOK},
		{"localhost:8443", http.StatusOK},
		{"LocalHost:8443", http.StatusOK},
		{"localhost", http.StatusOK},
		{"localhost:9999", http.StatusOK},
		{"[::1]:8443", http.StatusOK},
		{"[::1]", http.StatusOK},
		{"attacker.example:8443", http.StatusForbidden},
		{"attacker.example", http.StatusForbidden},
		{"localhost.attacker.example", http.StatusForbidden},
		{"127.0.0.2:8443", http.StatusForbidden},
		{"", http.StatusForbidden},
	}
	for _, testCase := range cases {
		test.Run(testCase.host, func(test *testing.T) {
			request := newRequest(http.MethodGet, "/api/v1/version", nil)
			request.Host = testCase.host
			response, _ := serve(operations{}, request)
			if testCase.wantStatus == http.StatusOK {
				if response.Code != http.StatusOK {
					test.Errorf("status %d, want 200", response.Code)
				}
				return
			}
			checkProblem(test, response, testCase.wantStatus)
		})
	}
}

// AC-19: the bound loopback address is accepted as a Host too, when it isn't
// one of the usual names.
func TestLoopbackHubAcceptsItsBoundAddressAsHost(test *testing.T) {
	request := newRequest(http.MethodGet, "/api/v1/version", nil)
	request.Host = "127.0.0.2:9000"
	response, _ := serveBoundTo(&net.TCPAddr{IP: net.IPv4(127, 0, 0, 2), Port: 8443}, operations{}, request)
	if response.Code != http.StatusOK {
		test.Errorf("status %d, want 200", response.Code)
	}
}

// AC-19: a hub bound to a network address doesn't check Host.
func TestNetworkBoundHubAcceptsAnyHostHeader(test *testing.T) {
	request := newRequest(http.MethodGet, "/api/v1/version", nil)
	request.Host = "hub.home.example:8443"
	response, _ := serveBoundTo(&net.TCPAddr{IP: net.IPv4zero, Port: 8443}, operations{}, request)
	if response.Code != http.StatusOK {
		test.Errorf("status %d, want 200", response.Code)
	}
}

// AC-19: state-changing cross-origin API requests are refused (CSRF); the same
// request from the hub's own origin reaches the API.
func TestCrossOriginStateChangingRequestsAreRefused(test *testing.T) {
	crossSite := newRequest(http.MethodPost, "/api/v1/version", nil)
	crossSite.Header.Set("Sec-Fetch-Site", "cross-site")
	response, _ := serve(operations{}, crossSite)
	checkProblem(test, response, http.StatusForbidden)

	sameOrigin := newRequest(http.MethodPost, "/api/v1/version", nil)
	sameOrigin.Header.Set("Sec-Fetch-Site", "same-origin")
	response, _ = serve(operations{}, sameOrigin)
	checkProblem(test, response, http.StatusMethodNotAllowed)

	foreignOrigin := newRequest(http.MethodPost, "/api/v1/version", nil)
	foreignOrigin.Header.Set("Origin", "http://attacker.example")
	response, _ = serve(operations{}, foreignOrigin)
	checkProblem(test, response, http.StatusForbidden)
}

// AC-11, AC-12: a body declared over 1 MiB is refused with 413, on API and
// UI routes alike.
func TestOversizedBodiesAreRefusedWith413(test *testing.T) {
	for _, path := range []string{"/api/v1/version", "/hosts"} {
		test.Run(path, func(test *testing.T) {
			body := bytes.NewReader(make([]byte, maxRequestBodyBytes+1))
			response, _ := serve(operations{}, newRequest(http.MethodPost, path, body))
			if detail := checkProblem(test, response, http.StatusRequestEntityTooLarge); !strings.Contains(detail, "1 MiB") {
				test.Errorf("the detail is %q, want it to name the limit of 1 MiB", detail)
			}
		})
	}
}

// AC-12: a body with no declared length is cut off at 1 MiB when read, and
// the API turns that read error into 413.
func TestUndeclaredOversizedBodiesFailWhenRead(test *testing.T) {
	var readError error
	reader := limitRequestBodies(guardedRoutes{mux: http.NewServeMux()}, http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
		_, readError = io.ReadAll(request.Body)
	}))
	request := newRequest(http.MethodPost, "/api/v1/anything", bytes.NewReader(make([]byte, maxRequestBodyBytes+1)))
	request.ContentLength = -1 // as for a chunked upload
	reader.ServeHTTP(httptest.NewRecorder(), request)
	if _, isTooLarge := errors.AsType[*http.MaxBytesError](readError); !isTooLarge {
		test.Fatalf("reading an oversized body gave %v, want *http.MaxBytesError", readError)
	}

	request = request.WithContext(context.WithValue(request.Context(), loggedRequestKey{}, &loggedRequest{}))
	handlers := problemErrorHandlers{logger: slog.New(slog.DiscardHandler)}
	recorder := httptest.NewRecorder()
	handlers.respondToBodyError(recorder, request, fmt.Errorf("decoding the body: %w", readError))
	checkProblem(test, recorder, http.StatusRequestEntityTooLarge)

	recorder = httptest.NewRecorder()
	handlers.respondToBodyError(recorder, request, errors.New("invalid character 'x'"))
	checkProblem(test, recorder, http.StatusBadRequest)
}

// m2/accounts-and-sessions AC-16: the log says what kind of error a malformed body
// gave, and has nothing of the body, whose first character may be a password's.
func TestMalformedBodiesAreLoggedWithoutTheirContent(test *testing.T) {
	for body, wantText := range map[string]string{
		"~words":               "the body isn't valid JSON",
		`{"password": ~words}`: "the body isn't valid JSON",
		`{"password": "~words`: "the body ends too early",
		"":                     "the body is empty",
	} {
		test.Run(body, func(test *testing.T) {
			request := newRequest(http.MethodPost, sessionPath, strings.NewReader(body))
			request.Header.Set("Content-Type", "application/json")
			response, logs := serve(operations{}, request)
			checkProblem(test, response, http.StatusBadRequest)
			if want := fmt.Sprintf("%q:%q", "error", wantText); !strings.Contains(logs, want) || strings.Contains(logs, "~") {
				test.Errorf("logged %s, want it to have %s and nothing of the body", logs, want)
			}
		})
	}
}

// AC-12: the server sets read-header, read and idle timeouts.
func TestNewSetsReadAndIdleTimeouts(test *testing.T) {
	server := New(slog.New(slog.DiscardHandler), nil, fixtureUI, fixtureBoundAddress, nil, nil, nil, nil, nil, "", nil, nil, nil, nil)
	if server.ReadHeaderTimeout <= 0 || server.ReadTimeout <= 0 || server.IdleTimeout <= 0 {
		test.Errorf("ReadHeaderTimeout %v, ReadTimeout %v, IdleTimeout %v, want all set",
			server.ReadHeaderTimeout, server.ReadTimeout, server.IdleTimeout)
	}
}

// AC-13: the SPA is served with index.html as the fallback, hashed assets
// cached forever and everything else revalidated.
func TestUIServing(test *testing.T) {
	cases := []struct {
		path, wantBody, wantCache string
	}{
		{"/", fixtureIndex, "no-cache"},
		{"/hosts/42/overview", fixtureIndex, "no-cache"},
		{"/assets/", fixtureIndex, "no-cache"},
		{"/assets/missing-file.js", fixtureIndex, "no-cache"},
		{"/assets/index-abc123.js", "console.log('fixture')", "public, max-age=31536000, immutable"},
		{"/favicon.ico", "fixture icon", "no-cache"},
	}
	for _, testCase := range cases {
		test.Run(testCase.path, func(test *testing.T) {
			response, _ := serve(operations{}, newRequest(http.MethodGet, testCase.path, nil))
			if body := response.Body.String(); response.Code != http.StatusOK || body != testCase.wantBody {
				test.Errorf("status %d, body %q, want 200 %q", response.Code, body, testCase.wantBody)
			}
			if cache := response.Header().Get("Cache-Control"); cache != testCase.wantCache {
				test.Errorf("Cache-Control %q, want %q", cache, testCase.wantCache)
			}
		})
	}
}

// AC-13: the UI accepts only GET and HEAD.
func TestUIRefusesOtherMethods(test *testing.T) {
	response, _ := serve(operations{}, newRequest(http.MethodPost, "/", nil))
	checkProblem(test, response, http.StatusMethodNotAllowed)
	if allow := response.Header().Get("Allow"); allow != "GET, HEAD" {
		test.Errorf("Allow %q, want \"GET, HEAD\"", allow)
	}
}

// AC-14: every response, API and UI, success and error, carries the
// security headers.
func TestEveryResponseCarriesSecurityHeaders(test *testing.T) {
	requests := []*http.Request{
		newRequest(http.MethodGet, "/api/v1/version", nil),
		newRequest(http.MethodGet, "/api/v1/nothing-here", nil),
		newRequest(http.MethodPost, "/api/v1/version", nil),
		newRequest(http.MethodPost, "/api/v1/version", bytes.NewReader(make([]byte, maxRequestBodyBytes+1))),
		newRequest(http.MethodGet, "/", nil),
		newRequest(http.MethodGet, "/assets/index-abc123.js", nil),
		newRequest(http.MethodPut, "/", nil),
	}
	for _, request := range requests {
		test.Run(fmt.Sprintf("%s %s", request.Method, request.URL.Path), func(test *testing.T) {
			response, _ := serve(operations{}, request)
			policy := response.Header().Get("Content-Security-Policy")
			if !strings.HasPrefix(policy, "default-src 'self';") || !strings.Contains(policy, "frame-ancestors 'none'") {
				test.Errorf("Content-Security-Policy %q, want default-src 'self' and frame-ancestors 'none'", policy)
			}
			if nosniff := response.Header().Get("X-Content-Type-Options"); nosniff != "nosniff" {
				test.Errorf("X-Content-Type-Options %q, want nosniff", nosniff)
			}
			if referrer := response.Header().Get("Referrer-Policy"); referrer != "no-referrer" {
				test.Errorf("Referrer-Policy %q, want no-referrer", referrer)
			}
		})
	}
}
