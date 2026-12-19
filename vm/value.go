// Package vm executes Ymir bytecode.
//
// There is exactly one execution engine. No interpreter mode, no fallback path,
// no "fast path" that handles a subset. Legacy's worst defect was `func main()`
// running under one engine and silently doing nothing under the other, and the
// only reliable way not to have that bug is not to have a second engine.
//
// `ymir run` type-checks before it compiles, so nothing the checker rejects ever
// reaches this package. Every panic here is therefore a bug in the compiler or
// the VM, not a program error the checker should have caught — except the ones
// chapter 06 §panic enumerates, which are genuine runtime failures.
package vm

import (
	"math"
	"strconv"
	"strings"

	"github.com/bjornaer/ymir/compiler/bytecode"
)

// Kind tags a runtime value.
type Kind uint8

const (
	KindNil Kind = iota
	KindBool
	KindInt
	KindFloat
	KindComplex
	KindString
	KindEnum
	KindStruct
	KindArray
	KindMap
	KindFunc
	KindTuple
	KindCell // a captured binding's box; never a user-visible value
	KindMatrix
	KindChan
	KindQubit // N is a handle into the task's qstate
)

// A Value is any Ymir value at runtime.
//
// Resolved question R10: one uniform tagged representation, not unboxed
// primitives. That dissolves the `?int` problem R3 flagged rather than solving
// it — `?int` needs no special case, because absent is KindNil and present is
// KindInt, and every opcode that touches one already handles both kinds.
//
// The cost is memory and speed against a bare int64. Non-goal 1 already accepts
// that a bytecode VM is 10-50x slower than optimized native code; this is part
// of the same bill. Unboxing stays available later behind frozen semantics.
type Value struct {
	Kind Kind
	N    int64   // KindInt, and 0/1 for KindBool
	F    float64 // KindFloat, and the real part of KindComplex
	G    float64 // the imaginary part of KindComplex
	Ref  any     // KindString holds a string, KindEnum an *Enum, KindStruct a *Struct,
	// KindArray an *Array, KindMap a *Map, KindFunc a *Closure, KindTuple a
	// *Tuple, KindCell a *Cell, KindChan a *Chan
}

// A Cell holds a binding some closure captures, so the binding outlives its
// frame and every closure over it shares it (see bytecode/funcs.go).
type Cell struct{ V Value }

// A reference is what the slot of a boxed binding or a `mut` parameter holds
// (bytecode.OpRefLocal): somewhere a value lives. The others besides Cell never
// outlive the call they were made for, since a closure may not capture a `mut`
// parameter and a spawned call may not have one.
type reference interface {
	load() Value
	store(Value)
}

func (c *Cell) load() Value   { return c.V }
func (c *Cell) store(x Value) { c.V = x }

// slotRef is a local of a caller. An index, because the stack may move.
type slotRef struct {
	vm   *VM
	slot int
}

func (r slotRef) load() Value   { return r.vm.stack[r.slot] }
func (r slotRef) store(x Value) { r.vm.stack[r.slot] = x }

// placeRef is a global or a struct field, neither of which ever moves.
type placeRef struct{ at *Value }

func (r placeRef) load() Value   { return *r.at }
func (r placeRef) store(x Value) { *r.at = x }

// elemRef is an array element. The array may be appended to while it is held,
// which moves its elements but never removes one.
type elemRef struct {
	a *Array
	i int64
}

func (r elemRef) load() Value   { return r.a.Elems[r.i] }
func (r elemRef) store(x Value) { r.a.Elems[r.i] = x }

// entryRef is a map entry. If the entry is deleted while it is held, a read
// still needs a value, so it keeps the last one; a write puts the entry back.
type entryRef struct {
	m         *Map
	key, last Value
}

func (r *entryRef) load() Value {
	if x, ok := r.m.Get(r.key); ok {
		r.last = x
	}
	return r.last
}
func (r *entryRef) store(x Value) { r.m.Set(r.key, x) }

// A Closure is a function value: the function, and the cells it captured. A
// declared function is a Closure with no cells.
type Closure struct {
	Fn     *bytecode.Function
	Upvals []*Cell
	Recv   *Value // the receiver of a method value, `p.get`; else nil
}

// A Tuple is immutable (chapter 02 §tuple), so copies of the Value may share
// it; a struct element is copied when it is read out.
type Tuple struct{ Elems []Value }

// An Array is the storage a KindArray value points at. Arrays have reference
// semantics (chapter 02 §array[T]): every copy of the Value shares it, and
// append grows it in place so every reference sees the new element.
type Array struct {
	Elems []Value
}

// A Struct is the object a KindStruct value points at.
//
// Structs have value semantics (chapter 02 §Structs) but live behind a
// pointer, so the compiler keeps each object owned by exactly one place: reads
// copy (Copy), and assignment overwrites in place (Overwrite). See
// bytecode.OpMakeStruct.
type Struct struct {
	Type   *bytecode.Struct
	Fields []Value
}

// An Enum is the payload of a KindEnum value: which variant, and its payload.
//
// The variant is a pointer into Program.Variants, so identity is pointer
// identity and two enums sharing a variant name never compare equal. Error
// values are enum values (R1); there is nothing else to represent.
//
// Immutable once built: nothing in the language mutates an enum in place, so
// copying a Value that points at one is a copy of the value.
type Enum struct {
	Variant *bytecode.Variant
	Payload []Value
}

// Constructors. Used by the VM and by tests; a Value is never built field-wise
// outside this file, so an inconsistent Kind cannot be spelled by accident.

func Nil() Value            { return Value{Kind: KindNil} }
func Int(n int64) Value     { return Value{Kind: KindInt, N: n} }
func Float(f float64) Value { return Value{Kind: KindFloat, F: f} }
func Str(s string) Value    { return Value{Kind: KindString, Ref: s} }

func MakeEnum(v *bytecode.Variant, payload []Value) Value {
	return Value{Kind: KindEnum, Ref: &Enum{Variant: v, Payload: payload}}
}

func MakeStruct(t *bytecode.Struct, fields []Value) Value {
	return Value{Kind: KindStruct, Ref: &Struct{Type: t, Fields: fields}}
}

// AsStruct returns the struct a KindStruct value holds, or nil for any other
// kind.
func (v Value) AsStruct() *Struct {
	s, _ := v.Ref.(*Struct)
	return s
}

// Copy returns a value with no struct object in common with v: structs are
// copied field by field, recursively. Every other kind is either immutable
// (string, enum) or has reference semantics by specification (array, map), so
// it is shared.
func (v Value) Copy() Value {
	s := v.AsStruct()
	if s == nil {
		return v
	}
	fields := make([]Value, len(s.Fields))
	for i, f := range s.Fields {
		fields[i] = f.Copy()
	}
	return MakeStruct(s.Type, fields)
}

func MakeArray(elems []Value) Value {
	return Value{Kind: KindArray, Ref: &Array{Elems: elems}}
}

// AsArray returns the storage a KindArray value holds, or nil for any other
// kind.
func (v Value) AsArray() *Array {
	a, _ := v.Ref.(*Array)
	return a
}

// Clone is copy(): an array or map gets new storage, and a struct is copied. Elements
// are copied as values are — a struct element deeply, anything else shared —
// so a struct is never owned by two arrays' storage.
func (v Value) Clone() Value {
	if m := v.AsMap(); m != nil {
		n := NewMap()
		for h, e := range m.entries {
			n.entries[h] = mapEntry{key: e.key.Copy(), val: e.val.Copy()}
		}
		return MakeMap(n)
	}
	a := v.AsArray()
	if a == nil {
		return v.Copy()
	}
	elems := make([]Value, len(a.Elems))
	for i, e := range a.Elems {
		elems[i] = e.Copy()
	}
	return MakeArray(elems)
}

// A Map is the storage a KindMap value points at. Reference semantics, like
// Array (chapter 02 §map[K, V]).
//
// Entries are keyed by keyOf, not by the Value: a struct key is a pointer, and
// two equal structs must find the same entry.
type Map struct {
	entries map[any]mapEntry
}

type mapEntry struct{ key, val Value }

func NewMap() *Map { return &Map{entries: map[any]mapEntry{}} }

func (m *Map) Len() int { return len(m.entries) }

func (m *Map) Get(k Value) (Value, bool) {
	e, ok := m.entries[keyOf(k)]
	return e.val, ok
}

// Set stores v under k. A struct already stored there is overwritten in place,
// so a map element keeps its identity the way an array element does.
func (m *Map) Set(k, v Value) {
	h := keyOf(k)
	if old, ok := m.entries[h]; ok {
		if dst, src := old.val.AsStruct(), v.AsStruct(); dst != nil && src != nil {
			copy(dst.Fields, src.Fields)
			return
		}
	}
	m.entries[h] = mapEntry{key: k, val: v}
}

func (m *Map) Delete(k Value) { delete(m.entries, keyOf(k)) }

// Entries returns the keys and the values, in one order.
//
// Chapter 02: "Iteration order is unspecified and implementations SHOULD
// randomize it." Ranging over a Go map is randomized per range, so this
// inherits that for free — a program cannot come to depend on an order.
func (m *Map) Entries() (keys, vals []Value) {
	for _, e := range m.entries {
		keys = append(keys, e.key)
		vals = append(vals, e.val)
	}
	return keys, vals
}

// keyOf maps a key to a comparable Go value with the same equality as `==`.
//
// A map key is a primitive or a struct of primitives (chapter 02 §map[K, V],
// enforced by the checker). A primitive Value is already comparable — a
// string's Ref holds the string itself. A struct is encoded field by field.
// -0.0 and 0.0 are one key, as `==` says they are equal.
//
// ponytail: a NaN in a struct key encodes equal to another NaN, where `==`
// says it is not; a primitive NaN key behaves as IEEE says. Encode NaNs
// uniquely if anyone ever keys a map by a struct holding one.
func keyOf(v Value) any {
	switch v.Kind {
	case KindFloat, KindComplex:
		if v.F == 0 {
			v.F = 0
		}
		if v.G == 0 {
			v.G = 0
		}
		return v
	case KindStruct:
		s := v.AsStruct()
		var b strings.Builder
		b.WriteString(s.Type.Name)
		for _, f := range s.Fields {
			b.WriteByte('|')
			b.WriteString(strconv.Itoa(int(f.Kind)))
			b.WriteByte(':')
			b.WriteString(strconv.Quote(keyText(f)))
		}
		return b.String()
	}
	return v
}

// keyText renders a primitive losslessly for keyOf.
func keyText(v Value) string {
	f := keyOf(v).(Value)
	switch f.Kind {
	case KindFloat:
		return strconv.FormatFloat(f.F, 'g', -1, 64)
	case KindComplex:
		return strconv.FormatFloat(f.F, 'g', -1, 64) + "," + strconv.FormatFloat(f.G, 'g', -1, 64)
	}
	return f.Display()
}

func MakeMap(m *Map) Value { return Value{Kind: KindMap, Ref: m} }

// AsMap returns the storage a KindMap value holds, or nil for any other kind.
func (v Value) AsMap() *Map {
	m, _ := v.Ref.(*Map)
	return m
}

func MakeCell(v Value) Value { return Value{Kind: KindCell, Ref: &Cell{V: v}} }

// AsCell returns the cell a KindCell value holds, or nil.
func (v Value) AsCell() *Cell {
	c, _ := v.Ref.(*Cell)
	return c
}

func MakeFunc(c *Closure) Value { return Value{Kind: KindFunc, Ref: c} }

// AsFunc returns the closure a KindFunc value holds, or nil.
func (v Value) AsFunc() *Closure {
	c, _ := v.Ref.(*Closure)
	return c
}

func MakeTuple(elems []Value) Value { return Value{Kind: KindTuple, Ref: &Tuple{Elems: elems}} }

// AsTuple returns the tuple a KindTuple value holds, or nil.
func (v Value) AsTuple() *Tuple {
	t, _ := v.Ref.(*Tuple)
	return t
}

// AsEnum returns the enum a KindEnum value holds, or nil for any other kind.
func (v Value) AsEnum() *Enum {
	e, _ := v.Ref.(*Enum)
	return e
}
func Complex(re, im float64) Value {
	return Value{Kind: KindComplex, F: re, G: im}
}

func Bool(b bool) Value {
	v := Value{Kind: KindBool}
	if b {
		v.N = 1
	}
	return v
}

// IsNil reports whether a value is the absent one. This is the only test the
// runtime makes about nullability: the checker has already proved that a `nil`
// can only reach a location whose type admits it (rule N3).
func (v Value) IsNil() bool { return v.Kind == KindNil }

// IsTrue reports the truth of a bool. It is not a truthiness test — the checker
// has already required the value to be a bool (chapter 05 §if), so anything
// else here is a compiler bug.
func (v Value) IsTrue() bool { return v.Kind == KindBool && v.N != 0 }

// String returns the string a KindString holds. Calling it on another kind is a
// compiler bug, and returning "" would hide it, so it reports what it got.
func (v Value) String() string {
	if v.Kind != KindString {
		return v.Display()
	}
	s, _ := v.Ref.(string)
	return s
}

// Display renders a value the way `print` and `str()` do.
//
// This is user-visible output, so it is part of the language's observable
// behaviour and the conformance suite asserts it.
//
// A value that contains itself shows `...` where it repeats (R30).
func (v Value) Display() string {
	if cyclic(v) {
		return v.render(&[]Value{})
	}
	return v.render(nil)
}

// render is Display. path is what is being rendered around v, outermost first,
// or nil for a value known not to contain itself.
func (v Value) render(path *[]Value) string {
	if path != nil && (v.Kind == KindArray || v.Kind == KindMap || v.Kind == KindStruct) {
		for _, p := range *path {
			if same(p, v) {
				return "..."
			}
		}
		*path = append(*path, v)
		defer func() { *path = (*path)[:len(*path)-1] }()
	}
	switch v.Kind {
	case KindNil:
		return "nil"
	case KindBool:
		if v.N != 0 {
			return "true"
		}
		return "false"
	case KindInt:
		return strconv.FormatInt(v.N, 10)
	case KindFloat:
		return formatFloat(v.F)
	case KindComplex:
		// The sign comes from the imaginary part's sign bit, so -0.0 renders
		// as `-0.0i` rather than `+-0.0i`.
		return formatFloat(v.F) + signOf(v.G) + formatFloat(math.Abs(v.G)) + "i"
	case KindString:
		s, _ := v.Ref.(string)
		return s
	case KindEnum:
		return v.AsEnum().display(path)
	case KindStruct:
		s := v.AsStruct()
		var b strings.Builder
		b.WriteString(s.Type.Name)
		b.WriteByte('{')
		for i, f := range s.Fields {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(s.Type.Fields[i])
			b.WriteString(": ")
			b.WriteString(f.element(path))
		}
		b.WriteByte('}')
		return b.String()
	case KindArray:
		return "[" + joinElements(v.AsArray().Elems, path) + "]"
	case KindTuple:
		elems := v.AsTuple().Elems
		if len(elems) == 1 {
			// A one-element tuple is written `(a,)`, and renders that way.
			return "(" + elems[0].element(path) + ",)"
		}
		return "(" + joinElements(elems, path) + ")"
	case KindMap:
		m := v.AsMap()
		keys, vals := m.Entries()
		parts := make([]string, len(keys))
		for i := range keys {
			parts[i] = keys[i].element(path) + ": " + vals[i].element(path)
		}
		return "{" + strings.Join(parts, ", ") + "}"
	case KindMatrix:
		m := v.AsMatrix()
		rows := make([]string, m.Rows)
		for i := range rows {
			rows[i] = "[" + joinElements(m.Elems[i*m.Cols:(i+1)*m.Cols], path) + "]"
		}
		return "[" + strings.Join(rows, ", ") + "]"
	}
	// A function or a channel has no rendering, and the checker rejects
	// printing one (chapter 02 §Rendering), so reaching here is a bug.
	return "<value>"
}

// element renders a value in element position — inside a struct, array, map,
// tuple or matrix — where a string is quoted so the output reads back as the
// same literal (chapter 02 §Rendering, resolved question R12). Everything else,
// an enum included, renders by its own str().
func (v Value) element(path *[]Value) string {
	if v.Kind == KindString {
		return quote(v.String())
	}
	return v.render(path)
}

func joinElements(vs []Value, path *[]Value) string {
	parts := make([]string, len(vs))
	for i, v := range vs {
		parts[i] = v.element(path)
	}
	return strings.Join(parts, ", ")
}

// quote writes a string as an Ymir string literal, using chapter 01's escapes.
func quote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case 0:
			b.WriteString(`\0`)
		default:
			if r < 0x20 || r == 0x7f {
				b.WriteString(`\u{` + strconv.FormatInt(int64(r), 16) + "}")
				continue
			}
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// display renders an enum per resolved question R11: the bare variant name,
// never qualified, with any payload in parentheses, each element by its own
// str() and joined by ", ". The predeclared error's Msg renders as its message
// alone, so `main` returning Error("could not start") writes exactly that.
func (e *Enum) display(path *[]Value) string {
	if e.Variant.IsError && len(e.Payload) == 1 {
		return e.Payload[0].render(path)
	}
	if len(e.Payload) == 0 {
		return e.Variant.Name
	}
	parts := make([]string, len(e.Payload))
	for i, p := range e.Payload {
		parts[i] = p.render(path)
	}
	return e.Variant.Name + "(" + strings.Join(parts, ", ") + ")"
}

// A pair is two arrays or two maps being compared.
type pair struct{ a, b any }

func allEqual(a, b []Value, seen *map[pair]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !equal(a[i], b[i], seen) {
			return false
		}
	}
	return true
}

// formatFloat renders a float so that a whole number keeps a decimal point.
//
// `3.5` prints as "3.5" and `4.0` as "4.0", not "4" — otherwise a float and an
// int would be indistinguishable in output, and case
// types/float_literal_arithmetic asserts the difference.
func formatFloat(f float64) string {
	s := strconv.FormatFloat(f, 'g', -1, 64)
	if !strings.ContainsAny(s, ".eE") && !strings.Contains(s, "Inf") && !strings.Contains(s, "NaN") {
		s += ".0"
	}
	return s
}

func signOf(f float64) string {
	if math.Signbit(f) {
		return "-"
	}
	return "+"
}

// Equal implements `==`, which chapter 04 defines on any unrestricted type.
//
// Float and complex equality is IEEE, so nan != nan. Deep structural equality
// is chapter 04's rule for array, map, struct and enum: an array is equal when
// its elements are, an enum when it is the same variant with equal payloads, a
// struct when it is the same type with equal fields, a map when it has the same
// keys with equal values.
//
// Every cycle goes through an array or a map, so a pair of those met again is
// taken as equal, which ends the comparison (R30): had it been found unequal,
// the whole comparison would already be over.
func Equal(a, b Value) bool {
	var seen map[pair]bool // allocated by the first array or map
	return equal(a, b, &seen)
}

func equal(a, b Value, seen *map[pair]bool) bool {
	if a.Kind != b.Kind {
		// Only nil compares across kinds, and the checker has already required
		// the other side to be nullable (rule N3).
		return false
	}
	if a.Kind == KindArray || a.Kind == KindMap {
		p := pair{a.Ref, b.Ref}
		if (*seen)[p] {
			return true
		}
		if *seen == nil {
			*seen = map[pair]bool{}
		}
		(*seen)[p] = true
	}
	switch a.Kind {
	case KindNil:
		return true
	case KindBool, KindInt:
		return a.N == b.N
	case KindFloat:
		return a.F == b.F
	case KindComplex:
		return a.F == b.F && a.G == b.G
	case KindString:
		return a.String() == b.String()
	case KindEnum:
		x, y := a.AsEnum(), b.AsEnum()
		return x.Variant == y.Variant && allEqual(x.Payload, y.Payload, seen)
	case KindStruct:
		x, y := a.AsStruct(), b.AsStruct()
		return x.Type == y.Type && allEqual(x.Fields, y.Fields, seen)
	case KindArray:
		return allEqual(a.AsArray().Elems, b.AsArray().Elems, seen)
	case KindTuple:
		return allEqual(a.AsTuple().Elems, b.AsTuple().Elems, seen)
	case KindFunc:
		// Reference identity (chapter 04). A declared function is one
		// Closure per program (VM.funcRef), so `f == f` holds.
		return a.AsFunc() == b.AsFunc()
	case KindChan:
		// Reference identity (chapter 04).
		return a.AsChan() == b.AsChan()
	case KindMatrix:
		// "Equal shape and equal elements; different shapes are unequal"
		// (chapter 04 §Operand typing, resolved question R22).
		x, y := a.AsMatrix(), b.AsMatrix()
		return x.Rows == y.Rows && x.Cols == y.Cols && allEqual(x.Elems, y.Elems, seen)
	case KindMap:
		x, y := a.AsMap(), b.AsMap()
		if x.Len() != y.Len() {
			return false
		}
		for h, e := range x.entries {
			f, ok := y.entries[h]
			if !ok || !equal(e.val, f.val, seen) {
				return false
			}
		}
		return true
	}
	return false
}

// cyclic reports whether a value contains itself, directly or through the
// arrays and maps it holds.
//
// Structs have value semantics, but a struct field of array type shares
// storage, so `append(n.kids, n)` builds a value that contains itself.
func cyclic(v Value) bool { return findCycle(v, map[any]bool{}) }

func findCycle(v Value, path map[any]bool) bool {
	var kids []Value
	switch v.Kind {
	case KindArray:
		kids = v.AsArray().Elems
	case KindStruct:
		kids = v.AsStruct().Fields
	case KindTuple:
		kids = v.AsTuple().Elems
	case KindEnum:
		kids = v.AsEnum().Payload
	case KindMap:
		keys, vals := v.AsMap().Entries()
		kids = append(keys, vals...)
	case KindMatrix:
		return false // elements are floats or complexes
	default:
		return false
	}
	if v.Ref != nil {
		if path[v.Ref] {
			return true
		}
		path[v.Ref] = true
		defer delete(path, v.Ref)
	}
	for _, k := range kids {
		if findCycle(k, path) {
			return true
		}
	}
	return false
}

// same reports whether two values are one, which is what makes a repeat in a
// rendering. An array or a map is itself by identity. A struct is a value with
// no identity of its own, so it is the same when its fields are.
func same(a, b Value) bool {
	if a.Kind != b.Kind {
		return false
	}
	all := func(x, y []Value) bool {
		for i := range x {
			if len(x) != len(y) || !same(x[i], y[i]) {
				return false
			}
		}
		return len(x) == len(y)
	}
	switch a.Kind {
	case KindStruct:
		x, y := a.AsStruct(), b.AsStruct()
		return x == y || x.Type == y.Type && all(x.Fields, y.Fields)
	case KindEnum:
		x, y := a.AsEnum(), b.AsEnum()
		return x == y || x.Variant == y.Variant && all(x.Payload, y.Payload)
	case KindTuple:
		return all(a.AsTuple().Elems, b.AsTuple().Elems)
	}
	return a == b // primitives by value, the rest by identity
}
