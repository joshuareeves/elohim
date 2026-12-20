package agent

import "testing"

// AC-6 of m1/agent-update (settled: an agent that nothing would start again
// refuses): only the process that systemd started as a service counts as one,
// not one that merely inherited the service's environment.
func TestOnlyAServiceOfSystemdIsRestartable(test *testing.T) {
	for name, testCase := range map[string]struct {
		invocationID, serviceProcessID string
		isRestartable                  bool
	}{
		"a service":                        {"b2d4", "4321", true},
		"a service of an older systemd":    {"b2d4", "", true},
		"started by hand":                  {"", "", false},
		"started in a service's own shell": {"b2d4", "1234", false},
	} {
		environment := map[string]string{"INVOCATION_ID": testCase.invocationID, "SYSTEMD_EXEC_PID": testCase.serviceProcessID}
		checkError := checkStartedBySystemd(func(name string) string { return environment[name] }, 4321)
		if isRestartable := checkError == nil; isRestartable != testCase.isRestartable {
			test.Errorf("%s: %v, want it restartable: %v", name, checkError, testCase.isRestartable)
		}
	}
}
