package vm

import (
	"errors"
	"fmt"
	"math"
	"math/cmplx"
	"math/rand/v2"
	"slices"
)

// The state-vector simulator, chapter 08 §Execution.
//
// Each task has its own. No qubit can cross to another task (rules L5 and R28),
// so no two of them can ever be entangled, and there is nothing to lock.

// maxQubits bounds the state vector at 4 GiB. Each further qubit doubles it.
const maxQubits = 28

// A qstate is the joint state of every qubit a task holds.
//
// ponytail: one vector for all of them, entangled or not, so 28 independent
// qubits cost as much as 28 entangled ones. Keep one vector per entangled group,
// and merge two when a gate spans them, if programs want many small registers.
type qstate struct {
	amps  []complex128 // 2^n amplitudes; bit i of an index is the qubit live[i]
	live  []int64      // qubit handles, by position
	next  int64
	rng   *rand.Rand
	tapes [][]gateOp // gates held back by OpGateBegin, innermost last
}

// A gateOp is a 2x2 unitary on one qubit, applied where every control is 1. Every
// gate there is comes down to these.
type gateOp struct {
	controls []int64
	target   int64
	u        [4]complex128
}

func (q *qstate) alloc() (int64, error) {
	if len(q.live) == maxQubits {
		return 0, fmt.Errorf("a task can hold at most %d qubits at once", maxQubits)
	}
	if q.amps == nil {
		q.amps = []complex128{1}
	}
	amps := make([]complex128, 2*len(q.amps)) // the new qubit is the top bit, at 0
	copy(amps, q.amps)
	q.amps = amps
	q.next++
	q.live = append(q.live, q.next)
	return q.next, nil
}

// bit returns the index mask of a qubit.
func (q *qstate) bit(id int64) int {
	i := slices.Index(q.live, id)
	if i < 0 {
		panic(fmt.Sprintf("internal: qubit %d was already consumed", id))
	}
	return 1 << i
}

// apply runs a gate, or holds it back for the innermost open combinator.
func (q *qstate) apply(op gateOp) error {
	for i, id := range append(op.controls, op.target) {
		if slices.Contains(op.controls[:min(i, len(op.controls))], id) {
			return errors.New("a gate needs distinct qubits, and was given one twice")
		}
	}
	if n := len(q.tapes); n > 0 {
		q.tapes[n-1] = append(q.tapes[n-1], op)
		return nil
	}
	on, t := 0, q.bit(op.target)
	for _, id := range op.controls {
		on |= q.bit(id)
	}
	for i := range q.amps {
		if i&t == 0 && i&on == on {
			a, b := q.amps[i], q.amps[i|t]
			q.amps[i] = op.u[0]*a + op.u[1]*b
			q.amps[i|t] = op.u[2]*a + op.u[3]*b
		}
	}
	return nil
}

// endTape applies what the innermost combinator held back: its inverse, or the
// same gates under one more control.
func (q *qstate) endTape(control *int64) error {
	n := len(q.tapes) - 1
	ops := q.tapes[n]
	q.tapes = q.tapes[:n]
	if control == nil {
		slices.Reverse(ops)
	}
	for _, op := range ops {
		if control == nil {
			// The inverse of a unitary is its conjugate transpose.
			u := op.u
			op.u = [4]complex128{cmplx.Conj(u[0]), cmplx.Conj(u[2]), cmplx.Conj(u[1]), cmplx.Conj(u[3])}
		} else {
			op.controls = append([]int64{*control}, op.controls...)
		}
		if err := q.apply(op); err != nil {
			return err
		}
	}
	return nil
}

// measure projects a qubit onto 0 or 1, and removes it from the state.
func (q *qstate) measure(id int64) bool {
	bit := q.bit(id)
	var p0, p1 float64
	for i, a := range q.amps {
		p := real(a)*real(a) + imag(a)*imag(a)
		if i&bit == 0 {
			p0 += p
		} else {
			p1 += p
		}
	}
	if q.rng == nil {
		q.rng = rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64()))
	}
	// Against the total, not 1, so that rounding never picks an outcome of
	// probability 0.
	one := q.rng.Float64()*(p0+p1) < p1
	keep, p := 0, p0
	if one {
		keep, p = bit, p1
	}
	scale := complex(1/math.Sqrt(p), 0)
	amps := make([]complex128, 0, len(q.amps)/2)
	for i, a := range q.amps {
		if i&bit == keep {
			amps = append(amps, a*scale)
		}
	}
	q.amps = amps
	q.live = slices.DeleteFunc(q.live, func(x int64) bool { return x == id })
	return one
}

// ---------------------------------------------------------------------------
// Instructions

func (v *VM) newQubits(n int) (Value, error) {
	ids := make([]Value, max(n, 1))
	for i := range ids {
		id, err := v.q.alloc()
		if err != nil {
			return Nil(), v.newPanic(err.Error())
		}
		ids[i] = Value{Kind: KindQubit, N: id}
	}
	if n == 0 {
		return ids[0], nil
	}
	return MakeArray(ids), nil
}

func (v *VM) measure(x Value) Value {
	if a := x.AsArray(); a != nil {
		bits := make([]Value, len(a.Elems))
		for i, e := range a.Elems {
			bits[i] = v.measure(e)
		}
		return MakeArray(bits)
	}
	which := 0
	if v.q.measure(x.N) {
		which = 1
	}
	return MakeEnum(v.prog.Bit[which], nil)
}

// release frees qubits. Measuring one and telling nobody is what losing it does
// to whatever it was entangled with.
func (v *VM) release(x Value) {
	for _, id := range qubitsIn(x, nil) {
		v.q.measure(id)
	}
}

func qubitsIn(x Value, ids []int64) []int64 {
	var parts []Value
	switch x.Kind {
	case KindQubit:
		return append(ids, x.N)
	case KindArray:
		parts = x.AsArray().Elems
	case KindStruct:
		parts = x.AsStruct().Fields
	case KindEnum:
		parts = x.AsEnum().Payload
	}
	for _, p := range parts {
		ids = qubitsIn(p, ids)
	}
	return ids
}

// distinct is OpDistinct.
func (v *VM) distinct(mask int32) error {
	var ids []int64
	for i := 0; mask>>i != 0; i++ {
		if mask>>i&1 == 1 {
			ids = qubitsIn(v.stack[len(v.stack)-1-i], ids)
		}
	}
	slices.Sort(ids)
	if len(slices.Compact(slices.Clone(ids))) != len(ids) {
		return v.panicf("two mut borrows in one call must be distinct, and share a qubit")
	}
	return nil
}

// ---------------------------------------------------------------------------
// stdlib.quantum

var (
	gateX = [4]complex128{0, 1, 1, 0}
	gateZ = [4]complex128{1, 0, 0, -1}
)

func init() {
	r := complex(math.Sqrt2/2, 0)
	for name, u := range map[string][4]complex128{
		"h": {r, r, r, -r},
		"x": gateX,
		"y": {0, -1i, 1i, 0},
		"z": gateZ,
		"s": {1, 0, 0, 1i},
		"t": {1, 0, 0, cmplx.Exp(1i * math.Pi / 4)},
	} {
		natives["stdlib.quantum."+name] = func(v *VM, a []Value) ([]Value, error) {
			return nil, v.q.apply(gateOp{target: a[0].N, u: u})
		}
	}
	for name, u := range map[string]func(sin, cos complex128) [4]complex128{
		"rx": func(s, c complex128) [4]complex128 { return [4]complex128{c, -1i * s, -1i * s, c} },
		"ry": func(s, c complex128) [4]complex128 { return [4]complex128{c, -s, s, c} },
		"rz": func(s, c complex128) [4]complex128 { return [4]complex128{c - 1i*s, 0, 0, c + 1i*s} },
	} {
		natives["stdlib.quantum."+name] = func(v *VM, a []Value) ([]Value, error) {
			theta := a[1].F
			if math.IsNaN(theta) || math.IsInf(theta, 0) {
				return nil, fmt.Errorf("cannot rotate by %s", a[1].Display())
			}
			sin, cos := math.Sincos(theta / 2)
			return nil, v.q.apply(gateOp{target: a[0].N, u: u(complex(sin, 0), complex(cos, 0))})
		}
	}
	// The last qubit is the target, and the others are controls.
	for name, u := range map[string][4]complex128{"cnot": gateX, "cz": gateZ, "toffoli": gateX} {
		natives["stdlib.quantum."+name] = func(v *VM, a []Value) ([]Value, error) {
			op := gateOp{target: a[len(a)-1].N, u: u}
			for _, c := range a[:len(a)-1] {
				op.controls = append(op.controls, c.N)
			}
			return nil, v.q.apply(op)
		}
	}
	natives["stdlib.quantum.seed"] = func(v *VM, a []Value) ([]Value, error) {
		v.q.rng = rand.New(rand.NewPCG(uint64(a[0].N), 0))
		return nil, nil
	}
}
