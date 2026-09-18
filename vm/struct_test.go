package vm

import "testing"

func TestStructsHaveValueSemantics(t *testing.T) {
	// Chapter 02 §Structs: assignment copies, deeply; a non-mut receiver gets
	// a copy; a mut receiver or parameter is a reference to the caller's
	// binding, including when the whole binding is reassigned. A struct bound
	// out of an enum payload is the binding's own.
	out := runSrc(t, `module t

struct Inner { v: int, }
struct Point { x: int, y: int, i: Inner, }
enum Box { Holds(Point), }

var g: Point

func (p: mut Point) scale(k: int) {
    p.x = p.x * k
}

func (p: Point) sum() -> int {
    return p.x + p.y
}

func clear(p: mut Point) {
    p = Point{y: 0, x: 0, i: Inner{v: 0}}
}

func bump() -> int {
    g = Point{x: 50, y: 50, i: Inner{v: 50}}
    return 7
}

func main() {
    p := Point{x: 1, y: 2, i: Inner{v: 3}}
    q := p
    q.x = 100
    q.i.v = 300
    print(p.x, p.i.v, q.x, q.i.v)

    p.scale(10)
    print(p.x, p.sum())

    r := p.i
    r.v = 42
    print(p.i.v)

    b := Holds(p)
    match b {
        Holds(h) => { h.x = 77 },
    }
    match b {
        Holds(h) => print(h.x),
    }

    clear(p)
    print(p.x, p.y, p == Point{x: 0, y: 0, i: Inner{v: 0}})

    g.x = bump()
    print(g.x, g.y)
}
`)
	want := "1 3 100 300\n" +
		"10 12\n" +
		"3\n" +
		"10\n" +
		"0 0 true\n" +
		// The store into g.x lands on g's object after bump() overwrote it:
		// a place keeps its object, so evaluation order cannot lose a write.
		"7 50\n"
	if out != want {
		t.Errorf("stdout =\n%s\nwant\n%s", out, want)
	}
}

func TestZeroValuedStructsAreWritable(t *testing.T) {
	// "struct is field-wise zero" (chapter 02 §Zero values), for a local and
	// for a global with no initializer alike.
	out := runSrc(t, `module t

struct P { x: int, s: string, ok: bool, }

var g: P

func main() {
    var p: P
    g.x = 5
    print(p.x, p.s == "", p.ok, g.x)
}
`)
	if want := "0 true false 5\n"; out != want {
		t.Errorf("stdout = %q, want %q", out, want)
	}
}
