package plugin

import (
	"context"
	"errors"
	"unicode/utf8"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"elohim/sdk"
)

// maximumErrorTextSize bounds the text of an error that crosses from a
// module's process: it comes from the module, so it's hostile like
// everything else it sends.
const maximumErrorTextSize = 1 << 10

// statusOf turns a module's error into the status its process answers with:
// each error the protocol names gets its fixed code, and any other is
// UNKNOWN. The text is the error's, cut to maximumErrorTextSize bytes, which
// is all the agent receives.
func statusOf(moduleError error) error {
	if moduleError == nil {
		return nil
	}
	code := codes.Unknown
	switch {
	case errors.Is(moduleError, context.DeadlineExceeded):
		code = codes.DeadlineExceeded
	case errors.Is(moduleError, context.Canceled):
		code = codes.Canceled
	case errors.Is(moduleError, sdk.ErrTooLarge):
		code = codes.ResourceExhausted
	case errors.Is(moduleError, sdk.ErrUnknownCapability):
		code = codes.NotFound
	}
	return status.Error(code, boundedText(moduleError.Error()))
}

// errorOf turns the error of a call to a module's process back into what the
// module's call would have returned in process: each code the protocol names
// is its error, whatever text the module sent with it, and anything else is
// an error with the status's text, cut to maximumErrorTextSize bytes. A
// failure of the connection itself is such an error too.
func errorOf(callError error) error {
	if callError == nil {
		return nil
	}
	answer, _ := status.FromError(callError) // a non-status error is UNKNOWN with its text
	switch answer.Code() {
	case codes.DeadlineExceeded:
		return context.DeadlineExceeded
	case codes.Canceled:
		return context.Canceled
	case codes.ResourceExhausted:
		return sdk.ErrTooLarge
	case codes.NotFound:
		return sdk.ErrUnknownCapability
	}
	return errors.New(boundedText(answer.Message()))
}

// boundedText cuts text to maximumErrorTextSize bytes, on a character
// boundary.
func boundedText(text string) string {
	if len(text) <= maximumErrorTextSize {
		return text
	}
	const marker = " … (cut)"
	cut := maximumErrorTextSize - len(marker)
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + marker
}
