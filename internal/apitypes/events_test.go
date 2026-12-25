package apitypes

import (
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The web UI is typed by the enum: an event left out of it can't be handled
// there.
func TestEveryEventTypeIsInTheSchema(t *testing.T) {
	t.Parallel()
	f, err := parser.ParseFile(token.NewFileSet(), "apitypes.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	field, _ := reflect.TypeFor[Event]().FieldByName("Type")
	listed := strings.Split(field.Tag.Get("enum"), ",")
	found := 0
	ast.Inspect(f, func(n ast.Node) bool {
		v, ok := n.(*ast.ValueSpec)
		if !ok {
			return true
		}
		if id, ok := v.Type.(*ast.Ident); !ok || id.Name != "EventType" {
			return true
		}
		lit, ok := v.Values[0].(*ast.BasicLit)
		if !ok {
			return true
		}
		name, err := strconv.Unquote(lit.Value)
		if err != nil {
			t.Fatal(err)
		}
		found++
		if !slices.Contains(listed, name) {
			t.Errorf("event type %q isn't in the enum of Event.Type", name)
		}
		return true
	})
	if found == 0 {
		t.Fatal("no EventType constants in apitypes.go")
	}
}
