package vm

import "testing"

func TestClosuresCaptureByReference(t *testing.T) {
	// Chapter 03 §Functions as values, and closures. A captured binding lives
	// in a cell that outlives its frame and is shared by every closure over it.
	// A captured struct is a place: writes through the closure land on it, and
	// a copy taken outside is unaffected. A range variable is a fresh binding
	// per iteration, so each closure sees its own.
	out := runSrc(t, `module t

struct P { x: int, }

func adder(base: int) -> func(int) -> int {
    acc := base
    return func(n: int) -> int {
        acc += n
        return acc
    }
}

func main() {
    a := adder(10)
    print(a(1), a(2))

    p := P{x: 1}
    bump := func() { p.x += 1 }
    bump()
    q := p
    bump()
    print(p.x, q.x)

    fs := [func() -> int { return 100 }]
    for i in range(0, 3) {
        append(fs, func() -> int { return i })
    }
    total := 0
    for f in fs {
        total += f()
    }
    print(total)

    var rec: func(int) -> int = func(k: int) -> int { return 0 }
    rec = func(k: int) -> int {
        if k == 0 {
            return 0
        }
        return k + rec(k - 1)
    }
    print(rec(4), a == a)
}
`)
	want := "11 13\n3 2\n103\n10 true\n"
	if out != want {
		t.Errorf("stdout =\n%s\nwant\n%s", out, want)
	}
}

func TestAssignmentForms(t *testing.T) {
	// Chapter 05 §Assignment: a tuple assignment evaluates every right-hand
	// value before any store; compound assignment and ++ work on fields,
	// elements and map entries.
	out := runSrc(t, `module t

struct P { x: int, }

func main() {
    xs := [1, 2, 3]
    xs[0], xs[2] = xs[2], xs[0]
    p := P{x: 1}
    m := {"a": 1}
    xs[1] *= 10
    m["a"] += 4
    p.x++
    t := (1, P{x: 7})
    u := t.1
    u.x = 9
    print(xs[0], xs[1], xs[2], m["a"], p.x, t.1.x)
}
`)
	if want := "3 20 1 5 2 7\n"; out != want {
		t.Errorf("stdout = %q, want %q", out, want)
	}
}
