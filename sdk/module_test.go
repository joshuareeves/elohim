package sdk

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
)

// AC-1: the Module interface has exactly the contract's six methods, each
// taking a context first. A change here breaks every module, in process and
// out, so it must be deliberate: this test then changes with it.
func TestModuleHasTheContractsMethods(test *testing.T) {
	want := map[string]reflect.Type{
		"Describe":  reflect.TypeFor[func(context.Context) (Description, error)](),
		"Detect":    reflect.TypeFor[func(context.Context) (Availability, error)](),
		"Configure": reflect.TypeFor[func(context.Context, json.RawMessage) error](),
		"Collect":   reflect.TypeFor[func(context.Context) ([]Sample, error)](),
		"Execute":   reflect.TypeFor[func(context.Context, string, json.RawMessage) (json.RawMessage, error)](),
		"Events":    reflect.TypeFor[func(context.Context, func(Event)) error](),
	}
	moduleType := reflect.TypeFor[Module]()
	if moduleType.NumMethod() != len(want) {
		test.Errorf("Module has %d methods, want %d", moduleType.NumMethod(), len(want))
	}
	for methodIndex := range moduleType.NumMethod() {
		method := moduleType.Method(methodIndex)
		if method.Type != want[method.Name] {
			test.Errorf("Module.%s is %s, want %v", method.Name, method.Type, want[method.Name])
		}
	}
	if constructorType := reflect.TypeFor[Constructor](); constructorType.NumIn() != 0 || constructorType.NumOut() != 1 || constructorType.Out(0) != moduleType {
		test.Errorf("Constructor is %s, want a func() Module", constructorType)
	}
}
