package agentprotocol_test

import (
	"testing"

	"elohim/internal/shared/agentprotocol"
)

// AC-15 (settled: one shared predicate): control and format characters,
// line and paragraph separators and the replacement character are
// forbidden in reported text; letters, digits, spaces, punctuation and
// characters beyond ASCII aren't.
func TestIsForbiddenTextCharacter(test *testing.T) {
	forbiddenCharacters := map[string]rune{
		"NUL": 0x00, "tab": '\t', "line feed": '\n', "carriage return": '\r', "escape": 0x1b, "delete": 0x7f,
		"C1 control": 0x85, "soft hyphen": 0xad, "zero-width space": 0x200b, "right-to-left override": 0x202e,
		"byte order mark": 0xfeff, "line separator": 0x2028, "paragraph separator": 0x2029, "replacement character": 0xfffd,
	}
	for name, character := range forbiddenCharacters {
		if !agentprotocol.IsForbiddenTextCharacter(character) {
			test.Errorf("%s (U+%04X) is allowed, want forbidden", name, character)
		}
	}
	for _, character := range "aZ09 -_.()/®é日🙂 " {
		if agentprotocol.IsForbiddenTextCharacter(character) {
			test.Errorf("%q (U+%04X) is forbidden, want allowed", character, character)
		}
	}
	// What ranging over invalid UTF-8 yields is forbidden too.
	for _, character := range "\xff" {
		if !agentprotocol.IsForbiddenTextCharacter(character) {
			test.Error("the rune an invalid byte decodes to is allowed, want forbidden")
		}
	}
}
