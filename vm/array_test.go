package vm

import (
	"errors"
	"strings"
	"testing"

	"github.com/bjornaer/ymir/compiler/bytecode"
	"github.com/bjornaer/ymir/compiler/check"
	"github.com/bjornaer/ymir/compiler/parser"
)

func TestArraysHaveReferenceSemantics(t *testing.T) {
	// Chapter 02 §array[T]: assignment shares storage, append mutates in
	// place, copy() makes it distinct. Struct elements are still values: a
	// read copies, and copy() gives the new array its own structs. A `mut`
	// array parameter shares the caller's storage, so append reaches it.
	out := runSrc(t, `module t

struct P { x: int, }

func add(xs: mut array[int]) {
    append(xs, 5)
}

func main() {
    xs := [1, 2, 3]
    ys := xs
    ys[0] = 9
    append(ys, 4)
    print(xs[0], len(xs))

    zs := copy(xs)
    zs[1] = 100
    print(xs[1], zs[1])

    add(xs)
    print(len(xs), xs[4])

    ps := [P{x: 1}, P{x: 2}]
    ps[0].x = 10
    p := ps[1]
    p.x = 20
    qs := copy(ps)
    qs[0].x = 99
    for q in ps {
        q.x = 0
    }
    print(ps[0].x, ps[1].x, qs[0].x)
}
`)
	want := "9 4\n2 100\n5 5\n10 2 99\n"
	if out != want {
		t.Errorf("stdout =\n%s\nwant\n%s", out, want)
	}
}

func TestLoopExitsKeepTheStackInStep(t *testing.T) {
	// A break or continue leaves the body mid-block, skipping the pops at its
	// closing brace. Before this was fixed the dead slot stayed on the stack
	// and the next local read it: `after` printed 20.
	out := runSrc(t, `module t

func main() {
    total := 0
    for v in range(0, 10) {
        if v == 2 {
            continue
        }
        w := v * 10
        if v == 5 {
            break
        }
        total = total + w
    }
    while true {
        dead := 20
        break
    }
    after := 1
    print(total, after)
    for v in range(5, 0, -2) {
        print(v)
    }
}
`)
	if want := "80 1\n5\n3\n1\n"; out != want {
		t.Errorf("stdout = %q, want %q", out, want)
	}
}

func TestIndexOutOfRangePanics(t *testing.T) {
	// "Indexing out of range is a panic. There is no unchecked variant."
	for _, src := range []string{
		"module t\n\nfunc main() {\n    xs := [1, 2, 3]\n    print(xs[3])\n}\n",
		"module t\n\nfunc main() {\n    xs := [1, 2, 3]\n    i := 0 - 1\n    print(xs[i])\n}\n",
		"module t\n\nfunc main() {\n    var xs: array[int]\n    xs[0] = 1\n}\n",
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
		if !errors.As(err, &p) || !strings.Contains(p.Msg, "index out of range") {
			t.Errorf("err = %v, want an index-out-of-range panic\nsource:\n%s", err, src)
		}
	}
}
