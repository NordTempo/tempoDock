package cli

import (
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/pflag"
)

// enumValue is a string flag that takes only the values it lists, so a
// wrong one fails as the command line is parsed.
type enumValue[T ~string] struct {
	p       *T
	allowed []T
}

// enumVar defines a flag like pflag's StringVar that takes only allowed.
func enumVar[T ~string](fs *pflag.FlagSet, p *T, name string, def T, allowed []T, usage string) {
	*p = def
	fs.Var(&enumValue[T]{p, allowed}, name, usage)
}

func (v *enumValue[T]) String() string { return string(*v.p) }

func (v *enumValue[T]) Type() string { return "string" }

func (v *enumValue[T]) values() []string {
	words := make([]string, len(v.allowed))
	for i, a := range v.allowed {
		words[i] = string(a)
	}
	return words
}

func (v *enumValue[T]) Set(s string) error {
	if !slices.Contains(v.allowed, T(s)) {
		return fmt.Errorf("%q isn't one of %s", s, strings.Join(v.values(), ", "))
	}
	*v.p = T(s)
	return nil
}
