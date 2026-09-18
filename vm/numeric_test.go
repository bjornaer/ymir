package vm

import (
	"errors"
	"testing"

	"github.com/bjornaer/ymir/compiler/bytecode"
	"github.com/bjornaer/ymir/compiler/check"
	"github.com/bjornaer/ymir/compiler/parser"
)

func TestMatrixOps(t *testing.T) {
	// Chapter 02 §matrix[T]: `@` is matrix multiplication, * is element-wise.
	// No Ymir program can observe a matrix's elements yet (printing is Q16,
	// indexing is unspecified), so this runs the opcodes directly and reads
	// the result off main's return.
	build := func(op bytecode.Op) *bytecode.Program {
		return mainWith(1, func(c *bytecode.Chunk) {
			for _, f := range []float64{1, 2, 3, 4} {
				c.Emit(bytecode.OpConst, c.AddConst(bytecode.Const{Kind: bytecode.ConstFloat, F: f}), 1)
			}
			c.Emit(bytecode.OpConst, c.AddConst(bytecode.Const{Kind: bytecode.ConstInt, I: 2}), 1)
			c.Emit(bytecode.OpMakeMatrix, 2, 1)
			c.Emit(bytecode.OpDup, 1, 1)
			c.Emit(op, 0, 1)
			c.Emit(bytecode.OpReturn, 1, 1)
		})
	}
	for op, want := range map[bytecode.Op][]float64{
		bytecode.OpMatMul:    {7, 10, 15, 22},
		bytecode.OpMulMatrix: {1, 4, 9, 16},
		bytecode.OpSubMatrix: {0, 0, 0, 0},
	} {
		_, result, err := runProgram(t, build(op))
		if err != nil {
			t.Fatalf("%s: %v", op, err)
		}
		m := result.AsMatrix()
		if m == nil || m.Rows != 2 || m.Cols != 2 {
			t.Fatalf("%s: result is not a 2x2 matrix", op)
		}
		for i, w := range want {
			if m.Elems[i].Kind != KindFloat || m.Elems[i].F != w {
				t.Errorf("%s: element %d = %s, want %v", op, i, m.Elems[i].Display(), w)
			}
		}
	}
}

func TestIntOfFloatRange(t *testing.T) {
	// -2^63 converts; 2^63 (which is what 9223372036854775807.0 rounds to) is
	// out of range. Truncation is toward zero.
	out := runSrc(t, `module t

func main() {
    print(int(-9223372036854775808.0), int(-0.5), int(0.99))
    z := (1.0 + 2.0i) / (0.0 + 1.0i)
    print(real(z), imag(z), -z)
}
`)
	if want := "-9223372036854775808 0 0\n2.0 -1.0 -2.0+1.0i\n"; out != want {
		t.Errorf("stdout = %q, want %q", out, want)
	}

	for _, src := range []string{
		"module t\n\nfunc main() {\n    print(int(9223372036854775807.0))\n}\n",
		"module t\n\nfunc main() {\n    a := [[1.0, 2.0]]\n    b := a @ a\n}\n",
		"module t\n\nfunc main() {\n    a := [[1.0, 2.0]]\n    b := [[1.0], [2.0]]\n    c := a + b\n}\n",
	} {
		file, _ := parser.ParseFile("t.ymr", src)
		info, errs := check.Check(file, "t.ymr", src)
		if !errs.Empty() {
			t.Fatalf("check:\n%s", errs.Render())
		}
		prog, errs := bytecode.Compile(file, info, "t.ymr", src)
		if !errs.Empty() {
			t.Fatalf("compile:\n%s", errs.Render())
		}
		_, _, err := runProgram(t, prog)
		var p *Panic
		if !errors.As(err, &p) {
			t.Errorf("err = %v, want a panic\nsource:\n%s", err, src)
		}
	}
}
