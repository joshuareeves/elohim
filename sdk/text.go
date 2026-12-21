package sdk

import (
	"unicode"
	"unicode/utf8"
)

// IsForbiddenTextCharacter reports whether character may not appear in text
// that is shown to a user, such as a module's title, and through
// internal/shared/agentprotocol, which delegates to it, what an agent
// reports: control and format characters and line and paragraph separators
// (Unicode Cc, Cf, Zl, Zp), which could hide, reorder or break text where it
// is shown, and U+FFFD, the replacement character. Ranging over a string
// yields U+FFFD for every byte that isn't valid UTF-8, so a loop that refuses
// or drops what this reports also refuses or drops invalid UTF-8. It is the
// one definition of the set.
func IsForbiddenTextCharacter(character rune) bool {
	return character == utf8.RuneError || unicode.In(character, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp)
}
