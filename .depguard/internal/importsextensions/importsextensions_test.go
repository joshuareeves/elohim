package importsextensions

import (
	"testing"

	"elohim/extensions/fixture"
)

// Tests may import extensions.
func TestValue(test *testing.T) {
	if Value != fixture.Value {
		test.Error("Value isn't the fixture's")
	}
}
