package version

import "testing"

func TestStringDefaultsToDevForLocalBuilds(test *testing.T) {
	if reported := String(); reported != "dev" {
		test.Fatalf("String() = %q, want %q", reported, "dev")
	}
}
