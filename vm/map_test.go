package vm

import (
	"testing"

	"github.com/bjornaer/ymir/compiler/bytecode"
)

func TestMapsHaveReferenceSemantics(t *testing.T) {
	// Chapter 02 §map[K, V]: reference semantics, a struct of primitives is a
	// valid key compared by value, the two-value form yields the zero value
	// when absent, and a struct element is still a value when read out.
	// Deleting during a range is safe: the loop walks a snapshot.
	out := runSrc(t, `module t

struct P { x: int, y: int, }

func drop(m: mut map[string, int], k: string) {
    delete(m, k)
}

func main() {
    var ps: map[string, P] = {}
    ps["a"] = P{x: 1, y: 1}
    q := ps["a"]
    q.x = 50
    ps["a"].x = 7
    print(ps["a"].x, q.x)
    v, ok := ps["zz"]
    print(v.x, ok)

    var byPt: map[P, int] = {P{x: 1, y: 2}: 3}
    k := P{x: 1, y: 2}
    byPt[k] = 4
    k.x = 9
    print(len(byPt), byPt[P{x: 1, y: 2}])

    m := {"a": 1, "b": 2}
    n := m
    c := copy(m)
    c["a"] = 10
    n["b"] = 20
    print(m["a"], m["b"], m == {"a": 1, "b": 20}, m == c)
    drop(m, "a")
    for kk, vv in m {
        delete(m, kk)
        print(kk, vv)
    }
    print(len(n))
}
`)
	want := "7 50\n0 false\n1 4\n1 20 true false\nb 20\n0\n"
	if out != want {
		t.Errorf("stdout =\n%s\nwant\n%s", out, want)
	}
}

func TestMapKeysCompareByValue(t *testing.T) {
	pt := &bytecode.Struct{Name: "P", Fields: []string{"x", "y"}}
	m := NewMap()
	m.Set(MakeStruct(pt, []Value{Int(1), Str("a")}), Int(1))
	if _, ok := m.Get(MakeStruct(pt, []Value{Int(1), Str("a")})); !ok {
		t.Error("an equal struct key did not find the entry")
	}
	if _, ok := m.Get(MakeStruct(pt, []Value{Str("1"), Str("a")})); ok {
		t.Error("a string field matched an int field with the same digits")
	}
	// `==` says -0.0 == 0.0, so they are one key.
	m.Set(Float(0), Int(2))
	negZero := Float(0)
	negZero.F = -negZero.F
	if v, ok := m.Get(negZero); !ok || v.N != 2 {
		t.Error("-0.0 did not find the 0.0 entry")
	}
}
