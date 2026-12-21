package sdk

import (
	"strings"
	"testing"
)

// AC-1: a module ID is [a-z][a-z0-9_]*, at most 32 bytes, never core.
func TestCheckModuleID(test *testing.T) {
	for _, id := range []string{"a", "docker", "truenas_api", "a" + strings.Repeat("0", 31), "core_extra"} {
		if checkError := CheckModuleID(id); checkError != nil {
			test.Errorf("CheckModuleID(%q) = %v, want it accepted", id, checkError)
		}
	}
	for _, id := range []string{"", "core", "Docker", "9lives", "_hidden", "a-b", "a.b", "a" + strings.Repeat("0", 32), "café"} {
		if checkError := CheckModuleID(id); checkError == nil {
			test.Errorf("CheckModuleID(%q) accepted it", id)
		}
	}
}

// AC-1: a capability or event name is [a-z][a-z0-9_]{0,63}.
func TestCheckName(test *testing.T) {
	for _, name := range []string{"echo", "round_trip", "a" + strings.Repeat("9", 63)} {
		if checkError := CheckName(name); checkError != nil {
			test.Errorf("CheckName(%q) = %v, want it accepted", name, checkError)
		}
	}
	for _, name := range []string{"", "Echo", "1st", "a b", "a\n", "a" + strings.Repeat("9", 64)} {
		if checkError := CheckName(name); checkError == nil {
			test.Errorf("CheckName(%q) accepted it", name)
		}
	}
}

// The length is checked before the pattern, so a hostile value is neither
// matched nor quoted in the error.
func TestChecksTestTheLengthFirst(test *testing.T) {
	hostile := strings.Repeat("a", 1<<20)
	for _, checkError := range []error{CheckModuleID(hostile), CheckName(hostile)} {
		if checkError == nil || !strings.Contains(checkError.Error(), "1048576 bytes, over the") || len(checkError.Error()) > 100 {
			test.Errorf("a 1 MiB value: %.200v, want a short length error", checkError)
		}
	}
}
