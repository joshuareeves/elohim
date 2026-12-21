package screens

import (
	"encoding/json"
	"testing"

	"elohim/api"
	"elohim/sdk"
)

// AC-1: screen.schema.json repeats the SDK's patterns for module IDs and
// capability and event names (a JSON Schema can't import a Go constant), so
// this keeps them equal: a screen can bind to whatever a Describe answer may
// declare, and nothing else.
func TestScreenSchemaPatternsMatchTheSDK(test *testing.T) {
	var document struct {
		Definitions map[string]struct {
			Pattern string `json:"pattern"`
		} `json:"$defs"`
	}
	if decodeError := json.Unmarshal(api.ScreenSchema(), &document); decodeError != nil {
		test.Fatalf("decoding the screen schema: %v", decodeError)
	}
	for definition, want := range map[string]string{"ModuleID": sdk.ModuleIDPattern, "Name": sdk.NamePattern} {
		if declared := document.Definitions[definition].Pattern; declared != want {
			test.Errorf("screen.schema.json's %s pattern is %q, the SDK's is %q", definition, declared, want)
		}
	}
}
