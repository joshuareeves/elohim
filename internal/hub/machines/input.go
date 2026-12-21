package machines

import (
	"fmt"
	"net/netip"
	"strings"
	"unicode"
	"unicode/utf8"

	"elohim/internal/shared/agentprotocol"
)

const (
	// DefaultAgentPort is the agent's port when a registration names none.
	DefaultAgentPort = 7475

	maximumPort               = 65535
	maximumHostnameLength     = 253
	maximumLabelLength        = 63
	maximumDisplayNameLength  = 64
	addressFormDetail         = "Enter a hostname or an IP address."
	addressNotUsableDetail    = "Must not be an unspecified or multicast address, or an IPv6 address with a zone."
	portDetail                = "Must be a whole number from 1 to 65535."
	displayNameLengthDetail   = "Must be 1 to 64 characters."
	displayNameContentDetail  = "Must not contain control or format characters, line separators or the replacement character."
	displayNameTrimmingDetail = "Must not start or end with whitespace."
	platformDetail            = "Must be docker, linux or windows."
	chipColorDetail           = "Must be aqua, violet, pink, teal, orchid, mint, magenta or periwinkle."
	iconOverrideDetail        = "Must be raspberryPi, linuxServer, windows, nas or null."
	zoneUnknownDetail         = "No zone has this ID."
)

// Platform is what a machine's agent is installed on, which decides the form
// of its install bundle, with the values of the API's Platform.
type Platform string

const (
	// PlatformDocker is a Docker host, where the agent runs as a container.
	PlatformDocker Platform = "docker"
	// PlatformLinux is a Linux machine with systemd, where the agent runs as
	// a service.
	PlatformLinux Platform = "linux"
	// PlatformWindows is a Windows machine, where the agent runs as a service.
	PlatformWindows Platform = "windows"
)

// Field names a part of what Register, IssueToken and Change are given, by its
// name in the API.
type Field string

// The fields of a Registration, of which IssueToken takes the platform, and of
// a Change.
const (
	FieldAddress      Field = "address"
	FieldPort         Field = "port"
	FieldDisplayName  Field = "displayName"
	FieldPlatform     Field = "platform"
	FieldChipColor    Field = "chipColor"
	FieldIconOverride Field = "iconOverride"
	FieldZoneID       Field = "zoneId"
)

// InvalidField is one field that broke a rule. Detail is
// written for the API's client and never quotes the input.
type InvalidField struct {
	Field  Field
	Detail string
}

// InvalidInputError is returned by Register and Change for input that breaks a
// field's rules or names a zone that doesn't exist, and by IssueToken for an
// unknown platform. Fields has at least one entry, in the order of the Field
// constants. Whether a zone exists is only looked up once every other field is
// right, so that one always comes alone.
type InvalidInputError struct {
	Fields []InvalidField
}

func (inputError *InvalidInputError) Error() string {
	names := make([]string, 0, len(inputError.Fields))
	for _, field := range inputError.Fields {
		names = append(names, string(field.Field))
	}
	return fmt.Sprintf("invalid input: %s", strings.Join(names, ", "))
}

// normalizeAddress returns the form of address that is stored and compared
// for uniqueness, or the reason it isn't acceptable as detail.
//
// An IP literal becomes its canonical text, with an IPv4-mapped IPv6 address
// unmapped, so one host can't be registered twice under two spellings.
// Anything else must be an RFC 1123 hostname and is lower-cased.
func normalizeAddress(address string) (normalized string, detail string) {
	if literal, parseError := netip.ParseAddr(address); parseError == nil {
		// The zone is checked before unmapping, which drops it.
		if literal.Zone() != "" {
			return "", addressNotUsableDetail
		}
		literal = literal.Unmap()
		if literal.IsUnspecified() || literal.IsMulticast() {
			return "", addressNotUsableDetail
		}
		return literal.String(), ""
	}
	if len(address) == 0 || len(address) > maximumHostnameLength {
		return "", addressFormDetail
	}
	hostname := strings.ToLower(address)
	labels := strings.Split(hostname, ".")
	for _, label := range labels {
		if !isHostnameLabel(label) {
			return "", addressFormDetail
		}
	}
	// A name ending in a number is one that some resolvers read as an IPv4
	// address in a legacy form ("127.1", "010.0.0.1", "0x7f000001"), which
	// netip refused above: it would reach a host other than the one the name
	// suggests, such as one already registered by its IP.
	if endsInNumber(labels[len(labels)-1]) {
		return "", addressFormDetail
	}
	return hostname, ""
}

// isPort reports whether port is a port an agent can have.
func isPort(port int) bool {
	return port >= 1 && port <= maximumPort
}

// isHostnameLabel reports whether label, already lower-cased, is an RFC 1123
// label: 1 to 63 ASCII letters, digits and hyphens, with no hyphen at either
// end. Non-ASCII names must come as Punycode. An empty label, as a trailing
// or doubled dot leaves, is refused.
func isHostnameLabel(label string) bool {
	if len(label) == 0 || len(label) > maximumLabelLength {
		return false
	}
	if label[0] == '-' || label[len(label)-1] == '-' {
		return false
	}
	for _, character := range []byte(label) {
		isLetter := character >= 'a' && character <= 'z'
		isDigit := character >= '0' && character <= '9'
		if !isLetter && !isDigit && character != '-' {
			return false
		}
	}
	return true
}

// endsInNumber reports whether lastLabel, already lower-cased, is a number
// as the WHATWG URL standard's "ends in a number" check reads one: all
// decimal digits, or "0x" and then only hex digits (none included).
func endsInNumber(lastLabel string) bool {
	digits, isHexadecimal := strings.CutPrefix(lastLabel, "0x")
	for _, character := range []byte(digits) {
		isDigit := character >= '0' && character <= '9'
		isHexadecimalLetter := isHexadecimal && character >= 'a' && character <= 'f'
		if !isDigit && !isHexadecimalLetter {
			return false
		}
	}
	return true
}

// CheckDisplayName returns why displayName isn't acceptable, or "" if it is, as
// a sentence for the API's client that never quotes it. Register and Change
// apply it themselves; use it for the names of other things that follow the
// same rules, as zones do. A name is acceptable if it's 1 to 64 code points of
// valid UTF-8, none of them a control or format character or a line or
// paragraph separator (which could hide, reorder or break text where the name
// is shown), nor U+FFFD, which is what a JSON decoder leaves of an escaped lone
// surrogate; and no whitespace at either end.
func CheckDisplayName(displayName string) (detail string) {
	if !utf8.ValidString(displayName) {
		return displayNameContentDetail
	}
	length := utf8.RuneCountInString(displayName)
	if length < 1 || length > maximumDisplayNameLength {
		return displayNameLengthDetail
	}
	for _, character := range displayName {
		if agentprotocol.IsForbiddenTextCharacter(character) {
			return displayNameContentDetail
		}
	}
	first, _ := utf8.DecodeRuneInString(displayName)
	last, _ := utf8.DecodeLastRuneInString(displayName)
	if unicode.IsSpace(first) || unicode.IsSpace(last) {
		return displayNameTrimmingDetail
	}
	return ""
}

// checkPlatform returns why platform isn't acceptable, or "" if it is.
func checkPlatform(platform Platform) (detail string) {
	if platform != PlatformDocker && platform != PlatformLinux && platform != PlatformWindows {
		return platformDetail
	}
	return ""
}

// normalize checks registration against every rule and returns it with its
// address in stored form, or an *InvalidInputError naming each field
// that failed. The zone isn't looked up.
func (registration Registration) normalize() (Registration, error) {
	var invalidFields []InvalidField
	address, addressDetail := normalizeAddress(registration.Address)
	if addressDetail != "" {
		invalidFields = append(invalidFields, InvalidField{Field: FieldAddress, Detail: addressDetail})
	}
	if !isPort(registration.Port) {
		invalidFields = append(invalidFields, InvalidField{Field: FieldPort, Detail: portDetail})
	}
	if displayNameDetail := CheckDisplayName(registration.DisplayName); displayNameDetail != "" {
		invalidFields = append(invalidFields, InvalidField{Field: FieldDisplayName, Detail: displayNameDetail})
	}
	if detail := checkPlatform(registration.Platform); detail != "" {
		invalidFields = append(invalidFields, InvalidField{Field: FieldPlatform, Detail: detail})
	}
	if registration.ChipColor != nil && !isChipColor(*registration.ChipColor) {
		invalidFields = append(invalidFields, InvalidField{Field: FieldChipColor, Detail: chipColorDetail})
	}
	if len(invalidFields) > 0 {
		return Registration{}, &InvalidInputError{Fields: invalidFields}
	}
	registration.Address = address
	return registration, nil
}
