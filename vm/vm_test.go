package vm

import (
	"errors"
	"strings"
	"testing"

	"github.com/bjornaer/ymir/compiler/bytecode"
	"github.com/bjornaer/ymir/compiler/check"
	"github.com/bjornaer/ymir/compiler/parser"
)

// runProgram executes a hand-built program and returns its stdout.
func runProgram(t *testing.T, p *bytecode.Program) (string, Value, error) {
	t.Helper()
	var out strings.Builder
	result, err := New(p, &out).Run()
	return out.String(), result, err
}

// mainWith builds a one-function program from a chunk builder.
func mainWith(results int, build func(c *bytecode.Chunk)) *bytecode.Program {
	fn := &bytecode.Function{Name: "main", Results: results}
	build(&fn.Chunk)
	return &bytecode.Program{
		File:             "t.ymr",
		Funcs:            []*bytecode.Function{fn},
		Main:             0,
		Init:             -1,
		MainReturnsError: results > 0,
	}
}

func TestPrintsConstants(t *testing.T) {
	p := mainWith(0, func(c *bytecode.Chunk) {
		c.Emit(bytecode.OpConst, c.AddConst(bytecode.Const{Kind: bytecode.ConstString, S: "main ran"}), 1)
		c.Emit(bytecode.OpPrint, 1, 1)
		c.Emit(bytecode.OpReturn, 0, 2)
	})
	out, _, err := runProgram(t, p)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if out != "main ran\n" {
		t.Errorf("stdout = %q, want %q", out, "main ran\n")
	}
}

func TestPrintIsVariadicAndSpaceSeparated(t *testing.T) {
	p := mainWith(0, func(c *bytecode.Chunk) {
		c.Emit(bytecode.OpConst, c.AddConst(bytecode.Const{Kind: bytecode.ConstInt, I: 1}), 1)
		c.Emit(bytecode.OpConst, c.AddConst(bytecode.Const{Kind: bytecode.ConstString, S: "x"}), 1)
		c.Emit(bytecode.OpPrint, 2, 1)
		c.Emit(bytecode.OpReturn, 0, 2)
	})
	out, _, err := runProgram(t, p)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if out != "1 x\n" {
		t.Errorf("stdout = %q, want %q", out, "1 x\n")
	}
}

func TestMainReturningAnErrorSurfacesIt(t *testing.T) {
	// R9's second form: the result reaches the caller, which prints it to
	// stderr and exits 1.
	p := mainWith(1, func(c *bytecode.Chunk) {
		c.Emit(bytecode.OpConst, c.AddConst(bytecode.Const{Kind: bytecode.ConstString, S: "boom"}), 1)
		c.Emit(bytecode.OpReturn, 1, 1)
	})
	_, result, err := runProgram(t, p)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.IsNil() {
		t.Fatal("main's error result was lost")
	}
	if got := result.Display(); got != "boom" {
		t.Errorf("result = %q, want %q", got, "boom")
	}

	// And returning nil is the success path.
	p = mainWith(1, func(c *bytecode.Chunk) {
		c.Emit(bytecode.OpNil, 0, 1)
		c.Emit(bytecode.OpReturn, 1, 1)
	})
	_, result, err = runProgram(t, p)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !result.IsNil() {
		t.Errorf("returning nil produced %s, want nil", result.Display())
	}
}

func TestPanicCarriesAStackTrace(t *testing.T) {
	// Chapter 06 §panic: the message and a stack trace to stderr, non-zero
	// exit. Legacy exited 0 and printed nothing.
	p := mainWith(0, func(c *bytecode.Chunk) {
		c.Emit(bytecode.OpConst, c.AddConst(bytecode.Const{Kind: bytecode.ConstString, S: "deliberate"}), 7)
		c.Emit(bytecode.OpPanic, 0, 7)
	})
	_, _, err := runProgram(t, p)
	if err == nil {
		t.Fatal("expected a panic")
	}
	var pan *Panic
	if !asPanic(err, &pan) {
		t.Fatalf("error is %T, want *vm.Panic", err)
	}
	if pan.Msg != "deliberate" {
		t.Errorf("message = %q, want %q", pan.Msg, "deliberate")
	}
	if len(pan.Trace) != 1 || pan.Trace[0].Func != "main" {
		t.Fatalf("trace = %+v, want one frame in main", pan.Trace)
	}
	if pan.Trace[0].Line != 7 {
		t.Errorf("trace line = %d, want 7", pan.Trace[0].Line)
	}

	var rendered strings.Builder
	pan.Report(&rendered, "t.ymr")
	for _, want := range []string{"panic: deliberate", "main (t.ymr:7)"} {
		if !strings.Contains(rendered.String(), want) {
			t.Errorf("report does not contain %q:\n%s", want, rendered.String())
		}
	}
}

func TestMissingMainIsAnError(t *testing.T) {
	p := &bytecode.Program{File: "t.ymr", Main: -1, Init: -1}
	if _, _, err := runProgram(t, p); err == nil {
		t.Error("a program with no main must fail rather than silently succeed")
	}
}

func asPanic(err error, target **Panic) bool {
	p, ok := err.(*Panic)
	if ok {
		*target = p
	}
	return ok
}

func TestValueDisplay(t *testing.T) {
	// print and str() output is observable behaviour the conformance suite
	// asserts, so it is part of the language.
	tests := []struct {
		v    Value
		want string
	}{
		{Nil(), "nil"},
		{Bool(true), "true"},
		{Bool(false), "false"},
		{Int(-7), "-7"},
		{Float(3.5), "3.5"},
		// A whole float keeps its point, or a float and an int would be
		// indistinguishable in output.
		{Float(4), "4.0"},
		{Complex(1, 2), "1.0+2.0i"},
		{Complex(1, -2), "1.0-2.0i"},
		{Str("hi"), "hi"},
		// R11: the bare variant name, payload in parentheses joined by ", ",
		// and the predeclared error's Msg is its message alone.
		{MakeEnum(closed, nil), "Closed"},
		{MakeEnum(code, []Value{Int(4), Int(2)}), "Code(4, 2)"},
		{MakeEnum(notFound, []Value{Str("/etc/x")}), "NotFound(/etc/x)"},
		{MakeEnum(msg, []Value{Str("could not start")}), "could not start"},
		{MakeEnum(notFound, []Value{MakeEnum(msg, []Value{Str("x")})}), "NotFound(x)"},
	}
	for _, tc := range tests {
		if got := tc.v.Display(); got != tc.want {
			t.Errorf("Display() = %q, want %q", got, tc.want)
		}
	}
}

func TestEquality(t *testing.T) {
	// Chapter 04: == is defined on any unrestricted type; float equality is
	// IEEE, so nan != nan.
	nan := Float(0)
	nan.F = nan.F / zero()

	tests := []struct {
		a, b Value
		want bool
	}{
		{Int(1), Int(1), true},
		{Int(1), Int(2), false},
		{Float(1.5), Float(1.5), true},
		{Str("a"), Str("a"), true},
		{Str("a"), Str("b"), false},
		{Bool(true), Bool(true), true},
		{Nil(), Nil(), true},
		{Nil(), Int(0), false},
		{Int(1), Float(1), false}, // different kinds never compare equal
		{nan, nan, false},
		{MakeEnum(closed, nil), MakeEnum(closed, nil), true},
		{MakeEnum(code, []Value{Int(4)}), MakeEnum(code, []Value{Int(4)}), true},
		{MakeEnum(code, []Value{Int(4)}), MakeEnum(code, []Value{Int(5)}), false},
		// Same name, different enum: identity is the variant, not its name.
		{MakeEnum(closed, nil), MakeEnum(otherClosed, nil), false},
		{MakeEnum(closed, nil), Nil(), false},
		// Chapter 04: == on arrays is deep structural equality, not identity.
		{MakeArray([]Value{Int(1), Int(2)}), MakeArray([]Value{Int(1), Int(2)}), true},
		{MakeArray([]Value{Int(1)}), MakeArray([]Value{Int(1), Int(2)}), false},
		{MakeArray(nil), MakeArray([]Value{}), true},
	}
	for _, tc := range tests {
		if got := Equal(tc.a, tc.b); got != tc.want {
			t.Errorf("Equal(%s, %s) = %v, want %v", tc.a.Display(), tc.b.Display(), got, tc.want)
		}
	}
}

func zero() float64 { return 0 }

// Variants for the enum tests. Identity is the pointer, as in a compiled
// program's Variants table.
var (
	closed      = &bytecode.Variant{Enum: "IOError", Name: "Closed"}
	otherClosed = &bytecode.Variant{Enum: "Door", Name: "Closed"}
	code        = &bytecode.Variant{Enum: "IOError", Name: "Code", Arity: 2}
	notFound    = &bytecode.Variant{Enum: "IOError", Name: "NotFound", Arity: 1}
	msg         = &bytecode.Variant{Enum: "error", Name: "Msg", Arity: 1, IsError: true}
)

func TestCompositeRendering(t *testing.T) {
	// Chapter 02 §Rendering (R12): composites render literal-like, and a
	// string in element position is quoted so the output reads back as the
	// same literal. A top-level string is not.
	pt := &bytecode.Struct{Name: "P", Fields: []string{"x", "s"}}
	m := NewMap()
	m.Set(Str("a"), Int(1))
	for _, tc := range []struct {
		v    Value
		want string
	}{
		{Str("a, b"), "a, b"},
		{MakeArray([]Value{Int(1), Int(2)}), "[1, 2]"},
		{MakeArray([]Value{Str("a"), Str("b, c")}), `["a", "b, c"]`},
		{MakeArray(nil), "[]"},
		{MakeStruct(pt, []Value{Int(1), Str("q")}), `P{x: 1, s: "q"}`},
		{MakeMap(m), `{"a": 1}`},
		{MakeTuple([]Value{Int(1), Str("x")}), `(1, "x")`},
		{MakeTuple([]Value{Int(2)}), "(2,)"},
		{MakeMatrix(&Matrix{Rows: 2, Cols: 1, Elems: []Value{Float(1), Float(2.5)}}), "[[1.0], [2.5]]"},
		// An enum payload keeps R11's unquoted form, even inside a composite.
		{MakeArray([]Value{MakeEnum(notFound, []Value{Str("/x")})}), "[NotFound(/x)]"},
		{MakeEnum(notFound, []Value{MakeArray([]Value{Str("a")})}), `NotFound(["a"])`},
		{MakeArray([]Value{Str("say \"hi\"\n\t\\"), Str("\x01"), Str("é")}), `["say \"hi\"\n\t\\", "\u{1}", "é"]`},
		{MakeArray([]Value{Nil(), Bool(true)}), "[nil, true]"},
	} {
		if got := tc.v.Display(); got != tc.want {
			t.Errorf("Display() = %s, want %s", got, tc.want)
		}
	}
}

func TestComplexSignUsesTheSignBit(t *testing.T) {
	// R23: -0.0 imaginary renders as `-0.0i`, not `+-0.0i`.
	negZero := Float(0)
	negZero.F = -negZero.F
	if got := Complex(1, negZero.F).Display(); got != "1.0-0.0i" {
		t.Errorf("Display() = %s, want 1.0-0.0i", got)
	}
}

func TestCyclicValuesPanicRatherThanCrash(t *testing.T) {
	// A struct field of array type shares storage, so a value can contain
	// itself. Rendering or comparing one recursed until the process died;
	// it is a panic now (open question Q28).
	src := `module t

struct Node { kids: array[Node], }

func main() {
    n := Node{kids: []}
    append(n.kids, n)
    print("built")
    print(n)
}
`
	file, _ := parser.ParseFile("t.ymr", src)
	info, errs := check.Check(file, "t.ymr", src)
	if !errs.Empty() {
		t.Fatalf("check:\n%s", errs.Render())
	}
	prog, errs := bytecode.Compile(file, info, "t.ymr", src)
	if !errs.Empty() {
		t.Fatalf("compile:\n%s", errs.Render())
	}
	out, _, err := runProgram(t, prog)
	var p *Panic
	if !errors.As(err, &p) || !strings.Contains(p.Msg, "contains itself") {
		t.Fatalf("err = %v, want a panic about a self-containing value", err)
	}
	if out != "built\n" {
		t.Errorf("stdout = %q, want %q", out, "built\n")
	}
}
