package check_test

import (
	"strings"
	"testing"

	"github.com/bjornaer/ymir/compiler/check"
	"github.com/bjornaer/ymir/compiler/parser"
	"github.com/bjornaer/ymir/compiler/types"
)

// checkSrc parses and checks a source string, failing the test if it does not
// parse. It is the helper every later milestone's tests build on.
func checkSrc(t *testing.T, src string) (*check.Info, string) {
	t.Helper()
	file, errs := parser.ParseFile("test.ymr", src)
	if !errs.Empty() {
		t.Fatalf("source does not parse:\n%s", errs.Render())
	}
	info, errs := check.Check(file, "test.ymr", src)
	return info, errs.Render()
}

// wrap puts statements inside a module and a main function.
func wrap(stmts string) string {
	return "module t\n\nfunc main() {\n" + stmts + "\n}\n"
}

func TestCheckReturnsUsableInfo(t *testing.T) {
	info, rendered := checkSrc(t, wrap("    print(1)"))
	if rendered != "" {
		t.Fatalf("unexpected diagnostics:\n%s", rendered)
	}
	if info == nil {
		t.Fatal("Check returned a nil Info")
	}
	if info.Types == nil || info.Defs == nil || info.Uses == nil {
		t.Error("Info maps must be allocated, so callers can read them without a nil check")
	}
}

func TestTypeOfIsInvalidForUnvisitedNodes(t *testing.T) {
	// A missing key means "never visited", and must not be mistaken for a
	// successfully inferred type. Nothing is visited yet at this milestone.
	info, _ := checkSrc(t, wrap("    print(1)"))
	if got := info.TypeOf(nil); got != types.Type(types.Invalid) {
		t.Errorf("TypeOf(unvisited) = %s, want invalid type", got)
	}
	if info.ObjectOf(nil) != nil {
		t.Error("ObjectOf(unknown) must be nil")
	}
}

func TestObjKindStrings(t *testing.T) {
	// These appear verbatim in diagnostics, so they are part of the contract.
	for kind, want := range map[check.ObjKind]string{
		check.Var:      "variable",
		check.Const:    "constant",
		check.Func:     "function",
		check.TypeName: "type",
		check.Module:   "module",
		check.Builtin:  "builtin",
	} {
		if got := kind.String(); got != want {
			t.Errorf("ObjKind(%d).String() = %q, want %q", kind, got, want)
		}
	}
}

func TestCheckToleratesAnEmptyFile(t *testing.T) {
	_, rendered := checkSrc(t, "module t\n")
	if strings.TrimSpace(rendered) != "" {
		t.Errorf("a module with no declarations must check clean, got:\n%s", rendered)
	}
}

func TestRangeLoopVariablesAreTyped(t *testing.T) {
	// Chapter 05 §for: `for x in xs` over array[T] binds x: T. The variable
	// used to be declared with the invalid type, which is assignable both
	// ways, so any type error inside a range loop body went unreported.
	_, errs := checkSrc(t, wrap(`    for x in [1, 2] {
        s := x + "a"
        print(s)
    }`))
	if errs == "" {
		t.Fatal("int + string inside a range loop was accepted")
	}

	_, errs = checkSrc(t, wrap(`    for i in range(0, 3) {
        print(i + 1)
    }`))
	if errs != "" {
		t.Errorf("a well-typed range loop was rejected:\n%s", errs)
	}
}

func TestPhase4DecisionsAreChecked(t *testing.T) {
	// The rules R12-R27 put in the checker rather than the compiler, so that
	// `ymir check` reports them too.
	for src, want := range map[string]string{
		// R21: a complex converts with real()/imag(), never by int()/float().
		wrap("    z := 1.0 + 2.0i\n    print(int(z))"):   "cannot convert complex to int",
		wrap("    z := 1.0 + 2.0i\n    print(float(z))"): "cannot convert complex to float",

		// R12: a function and a channel have no rendering.
		"module t\n\nfunc f() {\n}\n\nfunc main() {\n    print(f)\n}\n":                  "cannot render",
		"module t\n\nfunc g(c: chan[int]) {\n    print(str(c))\n}\n\nfunc main() {\n}\n": "cannot render",
		// Reachable through a container, too.
		"module t\n\nfunc g(cs: array[chan[int]]) {\n    print(cs)\n}\n\nfunc main() {\n}\n": "cannot render",

		// R25: nothing reached through a non-mut parameter is assignable.
		"module t\n\nfunc f(xs: array[int]) {\n    xs[0] = 1\n}\n\nfunc main() {\n    f([1])\n}\n":                                "not mutable",
		"module t\n\nfunc f(m: map[string, int]) {\n    m[\"a\"] = 1\n}\n\nfunc main() {\n    f({\"a\": 1})\n}\n":                 "not mutable",
		"module t\n\nstruct P { xs: array[int], }\n\nfunc f(p: P) {\n    p.xs[0] = 1\n}\n\nfunc main() {\n    f(P{xs: [1]})\n}\n": "not mutable",
		"module t\n\nfunc f(xs: array[int]) {\n    xs[0]++\n}\n\nfunc main() {\n    f([1])\n}\n":                                  "not mutable",

		// R18: the two-value map form needs a zero value for V.
		"module t\n\nenum E { A, }\n\nfunc main() {\n    var m: map[string, E] = {}\n    v, ok := m[\"x\"]\n    print(ok)\n}\n": "zero value",

		// Static matrix shapes (chapter 02 §matrix).
		wrap("    m := [[1.0, 2.0]] @ [[1.0, 2.0]]\n    print(m == m)"): "shapes 1x2 and 1x2 cannot be multiplied",
		wrap("    m := [[1.0]] + [[1.0, 2.0]]\n    print(m == m)"):      "one shape",

		// ++ is x += 1, so it is defined only on int.
		wrap("    s := \"a\"\n    s++"): "only on int",
	} {
		_, errs := checkSrc(t, src)
		if !strings.Contains(errs, want) {
			t.Errorf("diagnostics do not mention %q:\n%s\nsource:\n%s", want, errs, src)
		}
	}
}

func TestShapesAreOnlyKnownWhenTheyAre(t *testing.T) {
	// A binding's shape is not tracked, so a mismatch through one is a runtime
	// panic, not a compile error (chapter 02 §matrix).
	_, errs := checkSrc(t, wrap("    a := [[1.0, 2.0]]\n    b := [[1.0, 2.0]]\n    c := a @ b\n    print(c == c)"))
	if errs != "" {
		t.Errorf("a mismatch through bindings must not be reported statically:\n%s", errs)
	}
}

func TestModuleVarInitializersCannotLookForward(t *testing.T) {
	// R29: an initializer may name only module-level vars declared above it.
	// Before this, a forward reference silently read the type's zero value.
	for src, want := range map[string]string{
		"module t\n\nvar a: int = later\nvar later: int = 7\n\nfunc main() {\n    print(a)\n}\n": "declared below",
		"module t\n\nvar a: int = a\n\nfunc main() {\n    print(a)\n}\n":                         "its own initializer",
	} {
		_, errs := checkSrc(t, src)
		if !strings.Contains(errs, want) {
			t.Errorf("diagnostics do not mention %q:\n%s\nsource:\n%s", want, errs, src)
		}
	}

	// What stays legal: a backward reference, a const, and a function or type
	// declared below, which are visible regardless of order (chapter 03 §Scope).
	legal := "module t\n\nvar first: int = 1\nvar second: int = first + 1\nconst K: int = 5\n" +
		"var third: int = K\nvar f := helper()\n\nfunc helper() -> int {\n    return 9\n}\n\n" +
		"func main() {\n    print(second, third, f)\n}\n"
	if _, errs := checkSrc(t, legal); errs != "" {
		t.Errorf("a legal set of initializers was rejected:\n%s", errs)
	}

	// A `var` with no initializer is its zero value and names nothing.
	if _, errs := checkSrc(t, "module t\n\nvar n: int\nvar m: int = 1\n\nfunc main() {\n    print(n, m)\n}\n"); errs != "" {
		t.Errorf("an uninitialized module var was rejected:\n%s", errs)
	}
}
