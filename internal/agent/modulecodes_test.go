package agent

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"elohim/internal/agent/modules"
	"elohim/internal/shared/agentprotocol"
)

// modulesConstants returns the values of the constants of type typeName that
// package modules declares, read from its source, so that one added there is
// found here.
func modulesConstants(test *testing.T, typeName string) []string {
	test.Helper()
	paths, globError := filepath.Glob(filepath.Join("modules", "*.go"))
	if globError != nil {
		test.Fatal(globError)
	}
	var values []string
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, parseError := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if parseError != nil {
			test.Fatal(parseError)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			specification, isValue := node.(*ast.ValueSpec)
			if !isValue {
				return true
			}
			if declaredType, isNamed := specification.Type.(*ast.Ident); !isNamed || declaredType.Name != typeName {
				return true
			}
			for _, expression := range specification.Values {
				literal, isLiteral := expression.(*ast.BasicLit)
				if !isLiteral {
					test.Fatalf("%s: a %s that isn't a plain text constant, which this test can't read", path, typeName)
				}
				value, unquoteError := strconv.Unquote(literal.Value)
				if unquoteError != nil {
					test.Fatal(unquoteError)
				}
				values = append(values, value)
			}
			return true
		})
	}
	if len(values) == 0 {
		test.Fatalf("package modules declares no constant of type %s", typeName)
	}
	return values
}

// Settled in review of task d: every reason and state the module host can
// give a module has a code of its own in the protocol: the hub shows a failure
// without one as other, and drops a status whose state has none.
func TestEveryModuleReasonAndStateHasACode(test *testing.T) {
	seenFailures := map[agentprotocol.ModuleFailure]string{}
	for _, reason := range modulesConstants(test, "Reason") {
		failure := moduleFailureCodes[modules.Reason(reason)]
		if failure == agentprotocol.ModuleFailure_MODULE_FAILURE_UNSPECIFIED {
			test.Errorf("the reason %q has no code", reason)
		} else if other, isTaken := seenFailures[failure]; isTaken {
			test.Errorf("the reasons %q and %q share the code %s", other, reason, failure)
		}
		seenFailures[failure] = reason
	}
	seenStates := map[agentprotocol.ModuleState]string{}
	for _, state := range modulesConstants(test, "State") {
		code := moduleStateCodes[modules.State(state)]
		if code == agentprotocol.ModuleState_MODULE_STATE_UNSPECIFIED {
			test.Errorf("the state %q has no code", state)
		} else if other, isTaken := seenStates[code]; isTaken {
			test.Errorf("the states %q and %q share the code %s", other, state, code)
		}
		seenStates[code] = state
	}
}
