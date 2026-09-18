package vm

import (
	"strings"
	"testing"

	"github.com/bjornaer/ymir/compiler/bytecode"
	"github.com/bjornaer/ymir/compiler/check"
	"github.com/bjornaer/ymir/compiler/parser"
)

// runSrc compiles and runs a whole program the way `ymir run` does.
func runSrc(t *testing.T, src string) string {
	t.Helper()
	file, errs := parser.ParseFile("t.ymr", src)
	if !errs.Empty() {
		t.Fatalf("parse:\n%s", errs.Render())
	}
	info, errs := check.Check(file, "t.ymr", src)
	if !errs.Empty() {
		t.Fatalf("check:\n%s", errs.Render())
	}
	prog, errs := bytecode.Compile(file, info, "t.ymr", src)
	if !errs.Empty() {
		t.Fatalf("compile:\n%s", errs.Render())
	}
	out, _, err := runProgram(t, prog)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return out
}

func TestTryReturnsZeroValuesAndTheError(t *testing.T) {
	// Chapter 06 §Propagation: on a non-nil error, try returns that error with
	// the zero value of every other result — of each result's own type.
	// Operands already pushed by the enclosing expression (the "x" + ...) must
	// not leak into the results.
	out := runSrc(t, `module t

enum E { Bad(int), }

func fail() -> (string, ?E) {
    return "", E.Bad(3)
}

func g() -> (int, string, bool, ?int, ?E) {
    s := "x" + try fail()
    return 1, s, true, 7, nil
}

func main() {
    n, s, b, o, err := g()
    print(n, s == "", b, o, str(err))
}
`)
	if want := "0 true false nil Bad(3)\n"; out != want {
		t.Errorf("stdout = %q, want %q", out, want)
	}
}

func TestMatchDispatchesOnVariantIdentity(t *testing.T) {
	// Two enums share the variant name Closed; a match over their union must
	// tell them apart by enum, and bind payloads positionally.
	out := runSrc(t, `module t

enum Door { Closed, Open(int, string), }
enum Valve { Closed, }

func show(x: ?(Door | Valve)) {
    match x {
        nil             => print("none"),
        Door.Closed     => print("door closed"),
        Door.Open(n, s) => print(s, n),
        Valve.Closed    => print("valve closed"),
    }
}

func main() {
    show(Valve.Closed)
    show(Door.Open(2, "open"))
    show(Door.Closed)
    show(nil)
}
`)
	want := "valve closed\nopen 2\ndoor closed\nnone\n"
	if out != want {
		t.Errorf("stdout = %q, want %q", out, want)
	}
	if strings.Contains(out, "internal") {
		t.Errorf("a match fell through: %q", out)
	}
}
