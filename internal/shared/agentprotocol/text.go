package agentprotocol

import "elohim/sdk"

// IsForbiddenTextCharacter reports whether character may not appear in text
// that is shown to a user: a ConnectionReport's strings, a MetricSample's
// label values, and a machine's display name. Forbidden are control and
// format characters and line and paragraph separators (Unicode Cc, Cf, Zl,
// Zp), which could hide, reorder or break text where it is shown, and
// U+FFFD, the replacement character.
//
// Ranging over a string yields U+FFFD for every byte that isn't valid
// UTF-8, so a loop that refuses or drops what this reports also refuses or
// drops invalid UTF-8. The hub's validation and the agent's sanitising both
// call it, so they can't drift apart; it delegates to
// sdk.IsForbiddenTextCharacter, the one definition of the set, which module
// titles use too.
func IsForbiddenTextCharacter(character rune) bool {
	return sdk.IsForbiddenTextCharacter(character)
}
