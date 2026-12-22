// Test cases for naming.yml. Run with: semgrep --test .semgrep
// The go tool ignores directories starting with ".", so this file is never built.
package naming

import (
	"context"
	"os"
	"time"
)

func examples(ctx context.Context, values map[string]int) {
	// ruleid: elohim-descriptive-error-and-boolean-names
	file, err := os.Open("x")
	_, _ = file, err

	// ok: elohim-descriptive-error-and-boolean-names
	settingsFile, openError := os.Open("x")
	_, _ = settingsFile, openError

	// ruleid: elohim-descriptive-error-and-boolean-names
	value, ok := values["x"]
	_, _ = value, ok

	// ok: elohim-descriptive-error-and-boolean-names
	count, found := values["x"]
	_, _ = count, found

	// ruleid: elohim-descriptive-error-and-boolean-names
	if err := os.Remove("x"); err != nil {
		return
	}

	// ok: elohim-descriptive-error-and-boolean-names
	if removeError := os.Remove("x"); removeError != nil {
		return
	}

	// ruleid: elohim-descriptive-error-and-boolean-names
	var error error
	_ = error

	// ruleid: elohim-ctx-only-as-parameter
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()

	// ok: elohim-ctx-only-as-parameter
	timeoutContext, cancelTimeout := context.WithTimeout(ctx, time.Second)
	defer cancelTimeout()
	_ = timeoutContext
}

// ctx as a struct field, in every kind of struct.

type contextFields struct {
	name string
	// ruleid: elohim-ctx-only-as-parameter
	ctx context.Context
}

type alignedContextField struct {
	// ruleid: elohim-ctx-only-as-parameter
	ctx            context.Context // the caller's
	longerThanThat string
}

type taggedContextField struct {
	// ruleid: elohim-ctx-only-as-parameter
	ctx context.Context `json:"-"`
}

type severalContextFields struct {
	// ruleid: elohim-ctx-only-as-parameter
	ctx, parentContext context.Context
	// ruleid: elohim-ctx-only-as-parameter
	firstContext, ctx, lastContext context.Context
	// ruleid: elohim-ctx-only-as-parameter
	otherContext, ctx context.Context
}

// ruleid: elohim-ctx-only-as-parameter
type oneLineContextField struct{ ctx context.Context }

// ruleid: elohim-ctx-only-as-parameter
type oneLineSecondContextField struct{ name string; ctx context.Context }

type nestedContextField struct {
	inner struct {
		// ruleid: elohim-ctx-only-as-parameter
		ctx context.Context
	}
}

// ruleid: elohim-ctx-only-as-parameter
func anonymousStructParameter(holder struct{ ctx context.Context }) {}

func contextFieldsInTables() {
	cases := []struct {
		name string
		// ruleid: elohim-ctx-only-as-parameter
		ctx context.Context
	}{{"background", context.Background()}}

	casesByName := map[string]struct {
		// ruleid: elohim-ctx-only-as-parameter
		ctx, parentContext context.Context
	}{}

	var single struct {
		// ruleid: elohim-ctx-only-as-parameter
		ctx context.Context
	}
	_, _, _ = cases, casesByName, single
}

type contextsWithOtherNames struct {
	// ok: elohim-ctx-only-as-parameter
	requestContext context.Context
	// ok: elohim-ctx-only-as-parameter
	firstContext, secondContext context.Context
	// ok: elohim-ctx-only-as-parameter
	ctxKey string
	// ok: elohim-ctx-only-as-parameter
	run func(ctx context.Context) error
}

// ok: elohim-ctx-only-as-parameter
type contextFunction func(ctx context.Context, name string) error

type multilineContextFunction func(
	// ok: elohim-ctx-only-as-parameter
	ctx context.Context,
	name string,
) error

type contextInterface interface {
	// ok: elohim-ctx-only-as-parameter
	Run(ctx context.Context) error
	RunMultiline(
		// ok: elohim-ctx-only-as-parameter
		ctx context.Context,
		name string,
	) error
}

func multilineContextParameters(name string,
	// ok: elohim-ctx-only-as-parameter
	ctx context.Context) error {
	// ok: elohim-ctx-only-as-parameter
	_ = func(ctx context.Context) error { return nil }
	// ok: elohim-ctx-only-as-parameter
	return run(
		// ok: elohim-ctx-only-as-parameter
		ctx,
		name)
}

// Error-name rules: one case per declaration kind, for the exact names
// (elohim-descriptive-error-and-boolean-names: err, ok, error, context,
// everywhere) and for names starting with err (elohim-error-prefixed-local-names:
// inside functions only).
//
// Known gap, not marked here (Semgrep reports a "todoruleid" as a miss in CI):
// named results (func f() (err error)) and parameters in interface and
// function types are not checked. Review catches them.

// Package level: the exact names stay banned, sentinel errors are allowed.

// ruleid: elohim-descriptive-error-and-boolean-names
var err = errors.New("x")

// ruleid: elohim-descriptive-error-and-boolean-names
var ok = true

// ok: elohim-error-prefixed-local-names
var errConnectionSpent = errors.New("x")

// ok: elohim-error-prefixed-local-names
var errConnectionSpentTyped error = errors.New("x")

var (
	// ok: elohim-error-prefixed-local-names
	errFirstSentinel = errors.New("x")
	// ok: elohim-error-prefixed-local-names
	errSecondSentinel error = errors.New("x")
)

// ok: elohim-error-prefixed-local-names
const errSentinelText = "x"

// ok: elohim-error-prefixed-local-names
var errHandler = func() { _ = 1 }

// Function parameters.

// ruleid: elohim-descriptive-error-and-boolean-names
func exactParameter(err error) {}

// ruleid: elohim-error-prefixed-local-names
func prefixedParameter(count int, errRefused error) {}

// ruleid: elohim-error-prefixed-local-names
func prefixedGrouped(count, errRefused error) {}

// ruleid: elohim-error-prefixed-local-names
func prefixedVariadic(errList ...error) {}

// ruleid: elohim-error-prefixed-local-names
func prefixedWithResult(errRefused error) int { return 0 }

// ruleid: elohim-descriptive-error-and-boolean-names
func (holder) exactMethodParameter(ok bool) {}

// ruleid: elohim-error-prefixed-local-names
func (holder) prefixedMethodParameter(errRefused error) {}

// ruleid: elohim-error-prefixed-local-names
func (holder) prefixedMethodResult(errRefused error) int { return 0 }

// ruleid: elohim-error-prefixed-local-names
func (holder) prefixedMethodVariadic(errList ...error) {}

// ruleid: elohim-descriptive-error-and-boolean-names
var exactLiteral = func(error error) {}

// ruleid: elohim-error-prefixed-local-names
var prefixedLiteral = func(errRefused error) {}

// ok: elohim-error-prefixed-local-names
func nearMissParameters(errorCount int, errand string, errors []error, openErr error) {}

// ok: elohim-descriptive-error-and-boolean-names
func nearMissExactParameters(errors []error, errorCount int, okay bool, contexts int) {}

func errorNames(channel chan error, value any, items []error) {
	// := with one, two and three names, the prefixed name in each position.

	// ruleid: elohim-error-prefixed-local-names
	errRefused := 1

	// ruleid: elohim-error-prefixed-local-names
	err2 := 1

	// ruleid: elohim-error-prefixed-local-names
	errRefusedFirst, secondValue := 1, 2

	// ruleid: elohim-error-prefixed-local-names
	firstValue, errRefusedSecond := 1, 2

	// ruleid: elohim-error-prefixed-local-names
	errThreeFirst, secondOfThree, thirdOfThree := 1, 2, 3

	// ruleid: elohim-error-prefixed-local-names
	firstOfThree, errThreeSecond, thirdOfThree := 1, 2, 3

	// ruleid: elohim-error-prefixed-local-names
	firstOfThree, secondOfThree, errThreeThird := 1, 2, 3

	// ruleid: elohim-descriptive-error-and-boolean-names
	secondValue, ok := 1, 2

	// ruleid: elohim-descriptive-error-and-boolean-names
	context, secondValue, thirdOfThree := 1, 2, 3

	// ruleid: elohim-descriptive-error-and-boolean-names
	firstOfThree, error, thirdOfThree := 1, 2, 3

	// ruleid: elohim-descriptive-error-and-boolean-names
	firstValue, secondValue, ok := 1, 2, 3

	// Headers.

	// ruleid: elohim-error-prefixed-local-names
	if errRefused := os.Remove("x"); errRefused != nil {
		return
	}

	// ruleid: elohim-error-prefixed-local-names
	if found, errRefused := os.Open("x"); found != nil {
		return
	}

	// ruleid: elohim-error-prefixed-local-names
	for errCounter := 0; errCounter < 3; errCounter++ {
	}

	// ruleid: elohim-error-prefixed-local-names
	switch errKind := os.Remove("x"); errKind {
	}

	// ruleid: elohim-error-prefixed-local-names
	switch errValue := value.(type) {
	case int:
		_ = errValue
	}

	// var and const, single names and in groups.

	// ruleid: elohim-error-prefixed-local-names
	var errTyped int

	// ruleid: elohim-error-prefixed-local-names
	var errAssigned = 1

	// ruleid: elohim-error-prefixed-local-names
	var errBoth int = 1

	// ruleid: elohim-error-prefixed-local-names
	const errConstant = 1

	// ruleid: elohim-error-prefixed-local-names
	const errTypedConstant int = 1

	// ruleid: elohim-error-prefixed-local-names
	var firstListed, errListed int

	// ruleid: elohim-error-prefixed-local-names
	const firstConstant, errConstantListed = 1, 2

	// ruleid: elohim-descriptive-error-and-boolean-names
	var error int

	// ruleid: elohim-descriptive-error-and-boolean-names
	var context = 1

	// ruleid: elohim-descriptive-error-and-boolean-names
	const err = 1

	// ruleid: elohim-descriptive-error-and-boolean-names
	const ok int = 1

	var (
		// ruleid: elohim-error-prefixed-local-names
		errGroupFirst int
		// ruleid: elohim-error-prefixed-local-names
		errGroupSecond = 2
	)

	// Range variables.

	// ruleid: elohim-error-prefixed-local-names
	for errItem := range items {
		_ = errItem
	}

	// ruleid: elohim-error-prefixed-local-names
	for position, errItem := range items {
		_, _ = position, errItem
	}

	// ruleid: elohim-error-prefixed-local-names
	for errPosition, item := range items {
		_, _ = errPosition, item
	}

	// ruleid: elohim-descriptive-error-and-boolean-names
	for _, err := range items {
		_ = err
	}

	// ruleid: elohim-descriptive-error-and-boolean-names
	for ok := range items {
		_ = ok
	}

	// select cases.

	// ruleid: elohim-error-prefixed-local-names
	select {
	case errReceived := <-channel:
		_ = errReceived
	}

	// ruleid: elohim-error-prefixed-local-names
	select {
	case errReceived, closed := <-channel:
		_, _ = errReceived, closed
	}

	// ruleid: elohim-error-prefixed-local-names
	select {
	case received, errClosed := <-channel:
		_, _ = received, errClosed
	}

	// Function literals and nested functions.

	// ruleid: elohim-error-prefixed-local-names
	_ = func(errRefused error) {}

	_ = func() {
		// ruleid: elohim-error-prefixed-local-names
		errInsideLiteral := 1
		_ = errInsideLiteral
	}

	// ruleid: elohim-error-prefixed-local-names
	_ = func(errList ...error) {}

	// ok: elohim-error-prefixed-local-names
	var errorCount, errand, errors, openErr, errorFor, closeErr = 1, 2, 3, 4, 5, 6

	// ok: elohim-error-prefixed-local-names
	errorCount2, errandBoy := 1, 2

	// ok: elohim-descriptive-error-and-boolean-names
	okay, contexts, errors2, errorCount3 := 1, 2, 3, 4

	// Assignments to existing names are not declarations.

	// ok: elohim-error-prefixed-local-names
	errRefused = 2

	// ok: elohim-descriptive-error-and-boolean-names
	err, ok = 1, 2
}

// Function literals with a result, generics and named results.

// ruleid: elohim-descriptive-error-and-boolean-names
var exactLiteralWithResult = func(err error) int { return 0 }

// ruleid: elohim-error-prefixed-local-names
var prefixedLiteralWithResult = func(errRefused error) int { return 0 }

// ruleid: elohim-error-prefixed-local-names
func genericParameter[Value any](errValue Value) {}

func genericLocal[Value any](value Value) {
	// ruleid: elohim-error-prefixed-local-names
	errLocal := value
	_ = errLocal
	// ruleid: elohim-descriptive-error-and-boolean-names
	ok := value
	_ = ok
}

func namedResults() (count int, openError error) {
	// ruleid: elohim-error-prefixed-local-names
	errLocal := 1
	// ruleid: elohim-descriptive-error-and-boolean-names
	err := 1
	return errLocal + err, nil
}

func (holder) methodWithNamedResults() (count int, openError error) {
	// ruleid: elohim-error-prefixed-local-names
	errLocal := 1
	// ruleid: elohim-descriptive-error-and-boolean-names
	err := 1
	return errLocal + err, nil
}

type genericHolder[Value any] struct{}

func (genericHolder[Value]) genericMethod(value Value) {
	// ruleid: elohim-error-prefixed-local-names
	errLocal := value
	_ = errLocal
}

// ruleid: elohim-error-prefixed-local-names
func (genericHolder[Value]) genericMethodParameter(errValue Value) {}

// select and type switches where the declaring clause isn't the first one,
// and in the exact-name rule.
func laterClauses(first, second chan error, value any) {
	// ruleid: elohim-error-prefixed-local-names
	select {
	case <-first:
	case errReceived := <-second:
		_ = errReceived
	}

	// ruleid: elohim-error-prefixed-local-names
	select {
	case <-first:
	case errReceived, closed := <-second:
		_, _ = errReceived, closed
	}

	// ruleid: elohim-error-prefixed-local-names
	select {
	case <-first:
	case received, errClosed := <-second:
		_, _ = received, errClosed
	}

	// ruleid: elohim-descriptive-error-and-boolean-names
	select {
	case <-first:
	case err := <-second:
		_ = err
	}

	// ruleid: elohim-descriptive-error-and-boolean-names
	select {
	case <-first:
	case err, closed := <-second:
		_, _ = err, closed
	}

	// ruleid: elohim-descriptive-error-and-boolean-names
	select {
	case <-first:
	case received, ok := <-second:
		_, _ = received, ok
	}

	// ruleid: elohim-descriptive-error-and-boolean-names
	switch ok := value.(type) {
	case int:
		_ = ok
	}
}

// Abbreviation rule: declaration kinds.

// ruleid: elohim-no-abbreviations
const tmp = 1

// ruleid: elohim-no-abbreviations
const defaultCfg string = "x"

// ruleid: elohim-no-abbreviations
type reqState struct{}

// ruleid: elohim-no-abbreviations
type respAlias = reqState

// ruleid: elohim-no-abbreviations
var buf []byte

// ruleid: elohim-no-abbreviations
var defaultMsg = "x"

// ruleid: elohim-no-abbreviations
func parseArgs() {}

// ruleid: elohim-no-abbreviations
func resolveAddr() error { return nil }

// ruleid: elohim-no-abbreviations
type fields struct {
	stdout         string
	standardOutput string
}

// ok: elohim-no-abbreviations
type okFields struct {
	standardOutput string
	hubURL         string
}

type holder struct{}

// ruleid: elohim-no-abbreviations
func (holder) statError() {}

// ruleid: elohim-no-abbreviations
func (holder) Info() string { return "" }

// ruleid: elohim-no-abbreviations
func (holder) describe(args []string) {}

// ruleid: elohim-no-abbreviations
func withParameter(count int, pkg string, other int) {}

// Known gap: Semgrep cannot bind the names of named results, so these are
// not checked (a "todoruleid" would document it, but Semgrep reports it as a
// miss in CI). Review catches them.

// ruleid: elohim-no-abbreviations
func (holder) withMethodParameter(dir string) string { return dir }

// ok: elohim-no-abbreviations
func (holder) clean(directory string, ctx context.Context) (count int, openError error) {
	return 0, nil
}

func locals(items []string) {
	// ruleid: elohim-no-abbreviations
	idx := 0
	_ = idx

	// ruleid: elohim-no-abbreviations
	first, str := 1, "x"
	_, _ = first, str

	// ruleid: elohim-no-abbreviations
	for idx := range items {
		_ = idx
	}

	// ruleid: elohim-no-abbreviations
	for position, val := range items {
		_, _ = position, val
	}

	// ruleid: elohim-no-abbreviations
	callback := func(cb func()) { cb() }
	_ = callback

	// ruleid: elohim-no-abbreviations
	_ = func(buf []byte) {}

	// ruleid: elohim-no-abbreviations
	if tx := 1; tx > 0 {
		return
	}
}

// Abbreviation rule: camelCase boundaries.
func boundaries() {
	// ruleid: elohim-no-abbreviations
	args := 1
	// ruleid: elohim-no-abbreviations
	parsedArgs := 1
	// ruleid: elohim-no-abbreviations
	ArgsFor := 1
	// ruleid: elohim-no-abbreviations
	hubCert2 := 1
	// ruleid: elohim-no-abbreviations
	getenv := 1
	_, _, _, _, _ = args, parsedArgs, ArgsFor, hubCert2, getenv
	// ruleid: elohim-no-abbreviations
	navItems := 1
	// ruleid: elohim-no-abbreviations
	hexDigest := 1
	// ruleid: elohim-no-abbreviations
	crumbs := 1
	// ruleid: elohim-no-abbreviations
	stats := 1
	// ruleid: elohim-no-abbreviations
	memoryStatsBefore := 1
	_, _, _, _, _ = navItems, hexDigest, crumbs, stats, memoryStatsBefore

	// ok: elohim-no-abbreviations
	Argument := 1
	// ok: elohim-no-abbreviations
	information := 1
	// ok: elohim-no-abbreviations
	status := 1
	// ok: elohim-no-abbreviations
	Statement := 1
	// ok: elohim-no-abbreviations
	statistics := 1
	_ = statistics
	// ok: elohim-no-abbreviations
	request := 1
	// ok: elohim-no-abbreviations
	response, certificate := 1, 2
	// ok: elohim-no-abbreviations
	directory := 1
	// ok: elohim-no-abbreviations
	hubDB, RESTful, database := 1, 2, 3
	// ok: elohim-no-abbreviations
	config, id, hubURL := 1, 2, 3
	_, _, _, _, _, _, _, _, _, _ = Argument, information, status, Statement, request, response, certificate, directory, hubDB, RESTful
	_, _, _, _ = database, config, id, hubURL
	// ok: elohim-no-abbreviations
	breadcrumbs, navigation, hexadecimal := 1, 2, 3
	_, _, _ = breadcrumbs, navigation, hexadecimal
}

// Go requires this name; the rule must not flag it.
// ok: elohim-no-abbreviations
func init() {}

// Receiver rule: a receiver is the end of its type's name, ignoring case,
// starting at a word of the type name.
type coreReader struct{}
type sampleLimits struct{}
type schedule struct{}
type fakeAgent struct{}
type Machine struct{}
type collection[T any] struct{}

// ok: elohim-receiver-named-after-type
func (reader *coreReader) pointerReceiver() {}

// ok: elohim-receiver-named-after-type
func (limits sampleLimits) valueReceiver() {}

// ok: elohim-receiver-named-after-type
func (schedule *schedule) wholeName() {}

// ok: elohim-receiver-named-after-type
func (machine Machine) exported() {}

// ok: elohim-receiver-named-after-type
func (CoreREADER *coreReader) caseIsIgnored() {}

// ok: elohim-receiver-named-after-type
func (collection *collection[T]) generic() {}

// ok: elohim-receiver-named-after-type
func (coreReader) unnamed() {}

// ok: elohim-receiver-named-after-type
func (_ coreReader) blank() {}

// ruleid: elohim-receiver-named-after-type
func (collections *schedule) wrongName() {}

// ruleid: elohim-receiver-named-after-type
func (fake *fakeAgent) notTheEnd() {}

// ruleid: elohim-receiver-named-after-type
func (m Machine) abbreviation() {}

// ruleid: elohim-receiver-named-after-type
func (eader *coreReader) notAtAWord() {}

// ruleid: elohim-receiver-named-after-type
func (limit *collection[T]) genericWrong() {}

// ruleid: elohim-receiver-named-after-type
func (self sampleLimits) valueWrong() {}

type AgentCA struct{}
type machineAPI struct{}
type clientHTTP struct{}
type HTTPReader struct{}

// A receiver can't start inside an acronym.
// ruleid: elohim-receiver-named-after-type
func (a *AgentCA) insideAcronym() {}

// ruleid: elohim-receiver-named-after-type
func (pi *machineAPI) insideAcronymAtEnd() {}

// ruleid: elohim-receiver-named-after-type
func (ttp *clientHTTP) insideAcronymAfterWord() {}

// ok: elohim-receiver-named-after-type
func (agentCA *AgentCA) wholeNameWithAcronym() {}

// ok: elohim-receiver-named-after-type
func (ca *AgentCA) acronymAsLastWord() {}

// ok: elohim-receiver-named-after-type
func (api *machineAPI) acronymAsLastWordLower() {}

// ok: elohim-receiver-named-after-type
func (reader *HTTPReader) wordAfterAcronym() {}
