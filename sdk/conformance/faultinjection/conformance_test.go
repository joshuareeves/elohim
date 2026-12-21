//go:build faultinjection

package faultinjection_test

import (
	"encoding/json"
	"testing"

	"elohim/sdk/conformance"
	"elohim/sdk/conformance/faultinjection"
)

func TestMain(testMain *testing.M) {
	conformance.Main(testMain, faultinjection.NewProbe().Constructor())
}

// AC-4: the fault-injection module keeps the contract, in process and out,
// when no fault is asked for: its config asks for none, and only echo runs.
func TestConformance(test *testing.T) {
	const asksForAFault = "asks for a fault"
	conformance.Run(test, conformance.Options{
		Constructor: faultinjection.NewProbe().Constructor(),
		Config:      json.RawMessage(`{"eventCount":3}`),
		Inputs:      map[string]json.RawMessage{faultinjection.CapabilityEcho: json.RawMessage(`{"text":"hello"}`)},
		NotRun: map[string]string{
			faultinjection.CapabilityPanic:           asksForAFault,
			faultinjection.CapabilityHang:            asksForAFault,
			faultinjection.CapabilitySlow:            asksForAFault,
			faultinjection.CapabilityError:           asksForAFault,
			faultinjection.CapabilityOversizedOutput: asksForAFault,
			faultinjection.CapabilityMalformedOutput: asksForAFault,
		},
	})
}
