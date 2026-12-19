package vm

import (
	"fmt"
	"io"
	"strings"

	"github.com/bjornaer/ymir/compiler/bytecode"
)

// The machine.
//
// A stack of Values, a stack of frames, and a switch. Nothing clever: Phase 3
// exists to make the semantics real, and every trick makes a divergence between
// what the spec says and what runs harder to see.

// A Panic is a runtime failure that chapter 06 §panic enumerates: an index out
// of range, a map miss, integer division by zero, an overflow (R5), a send on a
// closed channel. It is not catchable — Ymir has no recover.
type Panic struct {
	Msg   string
	Trace []Frame
}

func (p *Panic) Error() string { return p.Msg }

// A Frame names one level of a stack trace.
type Frame struct {
	Func string
	File string
	Line int32
}

// Report writes the message and the stack trace the way the runtime does.
//
// "A panic MUST write the message and a stack trace to stderr and exit with a
// non-zero status." Legacy's CLI exited 0 unconditionally, which made its CI
// structurally incapable of failing; this is the machinery that forecloses it.
func (p *Panic) Report(w io.Writer) {
	var b strings.Builder
	fmt.Fprintf(&b, "panic: %s\n", p.Msg)
	for _, f := range p.Trace {
		fmt.Fprintf(&b, "\t%s (%s:%d)\n", f.Func, f.File, f.Line)
	}
	io.WriteString(w, b.String())
}

// A frame is one active call.
type frame struct {
	fn      *bytecode.Function
	pc      int
	base    int      // index in the value stack of this frame's slot 0
	closure *Closure // the running closure, for its cells; nil for a direct call
}

// VM executes one task of a program: main, or one a `spawn` started (chan.go).
// Tasks share the program and the output; everything else here is the task's
// own. They also see the same globals, which spawned code never touches (R31).
type VM struct {
	// Args is what os.args() returns.
	Args []string

	prog    *bytecode.Program
	stack   []Value
	frames  []frame
	globals []Value
	out     *output
	failed  chan error // the first failure of any spawned task

	// funcRefs holds one Closure per declared function, so a function used
	// as a value twice is the same value (func == is identity, chapter 04).
	funcRefs map[int32]*Closure

	q qstate // the qubits of this task (quantum.go)
}

// New returns a VM that writes program output to out.
func New(prog *bytecode.Program, out io.Writer) *VM {
	return &VM{
		prog:     prog,
		stack:    make([]Value, 0, 256),
		globals:  make([]Value, len(prog.Globals)),
		out:      &output{w: out},
		failed:   make(chan error, 1),
		funcRefs: map[int32]*Closure{},
	}
}

// Run executes the program's entry point.
//
// The returned Value is main's error result under resolved question R9's second
// form, and Nil otherwise. A *Panic means the program failed at runtime.
//
// The program ends when main does, without waiting for spawned tasks (R32), or
// when any task panics or calls os.exit, whatever main is doing at the time
// (R39). An *Exit means the program chose its status.
func (v *VM) Run() (Value, error) {
	type outcome struct {
		result Value
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := v.runMain()
		done <- outcome{result, err}
	}()

	// Tasks still running must not write once the program has ended.
	defer v.out.close()
	select {
	case o := <-done:
		return o.result, o.err
	case err := <-v.failed:
		return Nil(), err
	}
}

func (v *VM) runMain() (Value, error) {
	if v.prog.Main < 0 {
		return Nil(), fmt.Errorf("no main function in module %s", v.prog.File)
	}

	// Module-level `var` initializers run before main. Without this a global
	// holds the zero Value and a program can look correct while its initializer
	// never ran.
	for _, init := range v.prog.Inits {
		v.frames = append(v.frames, frame{fn: v.prog.Funcs[init], base: 0})
		if err := v.run(); err != nil {
			return Nil(), err
		}
		v.stack = v.stack[:0]
	}

	main := v.prog.Funcs[v.prog.Main]
	v.frames = append(v.frames, frame{fn: main, base: 0})

	if err := v.run(); err != nil {
		return Nil(), err
	}

	// `func main() -> ?error` leaves its result on the stack; `func main()`
	// leaves nothing.
	if v.prog.MainReturnsError && len(v.stack) > 0 {
		return v.stack[len(v.stack)-1], nil
	}
	return Nil(), nil
}

func (v *VM) run() error {
	for {
		f := &v.frames[len(v.frames)-1]
		if f.pc >= len(f.fn.Chunk.Code) {
			// Falling off the end of a chunk is a compiler bug: every function
			// is emitted with a trailing Return.
			return v.panicf("internal: ran past the end of %s", f.fn.Name)
		}

		in := f.fn.Chunk.Code[f.pc]
		f.pc++

		switch in.Op {
		case bytecode.OpNop:
			// nothing

		case bytecode.OpConst:
			v.push(valueOf(f.fn.Chunk.Consts[in.A]))

		case bytecode.OpNil:
			v.push(Nil())
		case bytecode.OpTrue:
			v.push(Bool(true))
		case bytecode.OpFalse:
			v.push(Bool(false))

		case bytecode.OpPop:
			v.pop()

		case bytecode.OpGetLocal:
			v.push(v.stack[f.base+int(in.A)])

		case bytecode.OpSetLocal:
			v.stack[f.base+int(in.A)] = v.pop()

		case bytecode.OpGetGlobal:
			v.push(v.globals[in.A])

		case bytecode.OpSetGlobal:
			v.globals[in.A] = v.pop()

		case bytecode.OpJump:
			f.pc = int(in.A)

		case bytecode.OpJumpIfFalse:
			if !v.pop().IsTrue() {
				f.pc = int(in.A)
			}

		case bytecode.OpJumpIfTrue:
			if v.pop().IsTrue() {
				f.pc = int(in.A)
			}

		case bytecode.OpPrint:
			if err := v.doPrint(int(in.A)); err != nil {
				return err
			}

		case bytecode.OpPanic:
			msg := v.pop()
			return v.newPanic(msg.Display())

		case bytecode.OpStr:
			x := v.pop()
			v.push(Str(x.Display()))

		case bytecode.OpMakeEnum:
			variant := v.prog.Variants[in.A]
			payload := make([]Value, variant.Arity)
			copy(payload, v.stack[len(v.stack)-variant.Arity:])
			v.stack = v.stack[:len(v.stack)-variant.Arity]
			v.push(MakeEnum(variant, payload))

		case bytecode.OpIsVariant:
			e := v.pop().AsEnum()
			v.push(Bool(e != nil && e.Variant == v.prog.Variants[in.A]))

		case bytecode.OpPayload:
			e := v.pop().AsEnum()
			if e == nil || int(in.A) >= len(e.Payload) {
				return v.panicf("internal: payload %d of a non-matching value", in.A)
			}
			v.push(e.Payload[in.A])

		case bytecode.OpTryNil:
			if v.stack[len(v.stack)-1].IsNil() {
				v.pop()
				f.pc = int(in.A)
			}

		case bytecode.OpRotate:
			i := len(v.stack) - 1 - int(in.A)
			x := v.stack[i]
			copy(v.stack[i:], v.stack[i+1:])
			v.stack[len(v.stack)-1] = x

		case bytecode.OpMakeStruct:
			lit := v.prog.Literals[in.A]
			n := len(lit.Order)
			fields := make([]Value, len(lit.Struct.Fields))
			for i, at := range lit.Order {
				fields[at] = v.stack[len(v.stack)-n+i]
			}
			v.stack = v.stack[:len(v.stack)-n]
			v.push(MakeStruct(lit.Struct, fields))

		case bytecode.OpGetField:
			s := v.pop().AsStruct()
			if s == nil {
				return v.panicf("internal: field %d of a value that is not a struct", in.A)
			}
			v.push(s.Fields[in.A])

		case bytecode.OpSetField:
			x := v.pop()
			s := v.pop().AsStruct()
			if s == nil {
				return v.panicf("internal: storing field %d of a value that is not a struct", in.A)
			}
			s.Fields[in.A] = x

		case bytecode.OpCopy:
			v.push(v.pop().Copy())

		case bytecode.OpOverwrite:
			src := v.pop().AsStruct()
			dst := v.pop().AsStruct()
			if dst == nil || src == nil {
				return v.panicf("internal: overwriting a value that is not a struct")
			}
			copy(dst.Fields, src.Fields)

		case bytecode.OpMakeArray:
			n := int(in.A)
			elems := make([]Value, n)
			copy(elems, v.stack[len(v.stack)-n:])
			v.stack = v.stack[:len(v.stack)-n]
			v.push(MakeArray(elems))

		case bytecode.OpIndex:
			i := v.pop()
			x := v.pop()
			if x.Kind == KindString {
				// The i-th byte, as an int (chapter 02 §string).
				s := x.String()
				if i.N < 0 || i.N >= int64(len(s)) {
					return v.panicf("index out of range [%d] with length %d", i.N, len(s))
				}
				v.push(Int(int64(s[i.N])))
				break
			}
			a := x.AsArray()
			if err := v.checkIndex(a, i); err != nil {
				return err
			}
			v.push(a.Elems[i.N])

		case bytecode.OpSetIndex:
			x := v.pop()
			i := v.pop()
			a := v.pop().AsArray()
			if err := v.checkIndex(a, i); err != nil {
				return err
			}
			a.Elems[i.N] = x

		case bytecode.OpLen:
			x := v.pop()
			if a := x.AsArray(); a != nil {
				v.push(Int(int64(len(a.Elems))))
			} else if m := x.AsMap(); m != nil {
				v.push(Int(int64(m.Len())))
			} else if x.Kind == KindString {
				// A string is a sequence of bytes (chapter 02 §string).
				v.push(Int(int64(len(x.String()))))
			} else {
				return v.panicf("internal: len of a %s", x.Display())
			}

		case bytecode.OpAppend:
			x := v.pop()
			a := v.pop().AsArray()
			if a == nil {
				return v.panicf("internal: append to a value that is not an array")
			}
			a.Elems = append(a.Elems, x)

		case bytecode.OpRange:
			r, err := v.doRange(int(in.A))
			if err != nil {
				return err
			}
			v.push(r)

		case bytecode.OpClone:
			v.push(v.pop().Clone())

		case bytecode.OpMakeMap:
			n := int(in.A)
			m := NewMap()
			pairs := v.stack[len(v.stack)-2*n:]
			for j := 0; j < n; j++ {
				m.Set(pairs[2*j], pairs[2*j+1])
			}
			v.stack = v.stack[:len(v.stack)-2*n]
			v.push(MakeMap(m))

		case bytecode.OpMapGet:
			k := v.pop()
			m := v.pop().AsMap()
			x, ok := m.Get(k)
			if !ok {
				// "Single-value indexing m[k] on an absent key is a panic."
				return v.panicf("key %s not in map", keyText(k))
			}
			v.push(x)

		case bytecode.OpMapLookup:
			zero := v.pop()
			k := v.pop()
			m := v.pop().AsMap()
			x, ok := m.Get(k)
			if !ok {
				x = zero
			}
			v.push(x)
			v.push(Bool(ok))

		case bytecode.OpMapSet:
			x := v.pop()
			k := v.pop()
			v.pop().AsMap().Set(k, x)

		case bytecode.OpMapDelete:
			k := v.pop()
			v.pop().AsMap().Delete(k)

		case bytecode.OpMapEntries:
			keys, vals := v.pop().AsMap().Entries()
			v.push(MakeArray(keys))
			v.push(MakeArray(vals))

		case bytecode.OpBytes:
			b := v.pop().String()
			elems := make([]Value, len(b))
			for j := 0; j < len(b); j++ {
				elems[j] = Int(int64(b[j]))
			}
			v.push(MakeArray(elems))

		case bytecode.OpChars:
			rs := []rune(v.pop().String())
			elems := make([]Value, len(rs))
			for j, r := range rs {
				elems[j] = Int(int64(r))
			}
			v.push(MakeArray(elems))

		case bytecode.OpBox:
			v.push(MakeCell(v.pop()))

		case bytecode.OpUnbox:
			v.push(v.pop().Ref.(reference).load())

		case bytecode.OpSetBoxed:
			v.stack[f.base+int(in.A)].Ref.(reference).store(v.pop())

		case bytecode.OpGetUpval:
			v.push(f.closure.Upvals[in.A].V)

		case bytecode.OpSetUpval:
			f.closure.Upvals[in.A].V = v.pop()

		case bytecode.OpGetUpvalBox:
			v.push(Value{Kind: KindCell, Ref: f.closure.Upvals[in.A]})

		case bytecode.OpClosure:
			fn := v.prog.Funcs[in.A]
			cells := make([]*Cell, fn.Upvals)
			for j, c := range v.stack[len(v.stack)-fn.Upvals:] {
				cells[j] = c.AsCell()
			}
			v.stack = v.stack[:len(v.stack)-fn.Upvals]
			v.push(MakeFunc(&Closure{Fn: fn, Upvals: cells}))

		case bytecode.OpFuncRef:
			c, ok := v.funcRefs[in.A]
			if !ok {
				c = &Closure{Fn: v.prog.Funcs[in.A]}
				v.funcRefs[in.A] = c
			}
			v.push(MakeFunc(c))

		case bytecode.OpCallValue:
			argc := int(in.A)
			at := len(v.stack) - argc - 1
			c := v.stack[at].AsFunc()
			if c == nil {
				return v.panicf("internal: calling a value that is not a function")
			}
			if c.Recv != nil {
				// A bound method: the receiver is its first argument.
				v.stack[at] = *c.Recv
				v.frames = append(v.frames, frame{fn: c.Fn, base: at})
				break
			}
			// Slide the arguments down over the callee, so they are the
			// frame's first slots exactly as for a direct call.
			copy(v.stack[at:], v.stack[at+1:])
			v.stack = v.stack[:len(v.stack)-1]
			v.frames = append(v.frames, frame{fn: c.Fn, base: at, closure: c})

		case bytecode.OpRefLocal:
			v.push(Value{Kind: KindCell, Ref: slotRef{v, f.base + int(in.A)}})

		case bytecode.OpRefGlobal:
			v.push(Value{Kind: KindCell, Ref: placeRef{&v.globals[in.A]}})

		case bytecode.OpRefField:
			v.push(Value{Kind: KindCell, Ref: placeRef{&v.pop().AsStruct().Fields[in.A]}})

		case bytecode.OpRefIndex:
			i := v.pop()
			x := v.pop()
			if m := x.AsMap(); m != nil {
				x, ok := m.Get(i)
				if !ok {
					return v.panicf("key %s not in map", keyText(i))
				}
				v.push(Value{Kind: KindCell, Ref: &entryRef{m, i, x}})
				break
			}
			a := x.AsArray()
			if err := v.checkIndex(a, i); err != nil {
				return err
			}
			v.push(Value{Kind: KindCell, Ref: elemRef{a, i.N}})

		case bytecode.OpBindMethod:
			recv := v.pop()
			v.push(MakeFunc(&Closure{Fn: v.prog.Funcs[in.A], Recv: &recv}))

		case bytecode.OpNative:
			if err := v.native(v.prog.Natives[in.A], v.stack[f.base:f.base+f.fn.Arity]); err != nil {
				return err
			}

		case bytecode.OpQubit:
			x, err := v.newQubits(int(in.A))
			if err != nil {
				return err
			}
			v.push(x)

		case bytecode.OpMeasure:
			v.push(v.measure(v.pop()))

		case bytecode.OpRelease:
			v.release(v.pop())

		case bytecode.OpDistinct:
			if err := v.distinct(in.A); err != nil {
				return err
			}

		case bytecode.OpGateBegin:
			v.q.tapes = append(v.q.tapes, nil)

		case bytecode.OpGateEnd:
			var control *int64
			if in.A == 1 {
				control = &v.stack[f.base].N
			}
			if err := v.q.endTape(control); err != nil {
				return v.newPanic(err.Error())
			}

		case bytecode.OpMakeTuple:
			n := int(in.A)
			elems := make([]Value, n)
			copy(elems, v.stack[len(v.stack)-n:])
			v.stack = v.stack[:len(v.stack)-n]
			v.push(MakeTuple(elems))

		case bytecode.OpTupleGet:
			v.push(v.pop().AsTuple().Elems[in.A])

		case bytecode.OpEnumerate:
			a := v.pop().AsArray()
			pairs := make([]Value, len(a.Elems))
			for j, e := range a.Elems {
				pairs[j] = MakeTuple([]Value{Int(int64(j)), e})
			}
			v.push(MakeArray(pairs))

		case bytecode.OpDup:
			n := int(in.A)
			v.stack = append(v.stack, v.stack[len(v.stack)-n:]...)

		case bytecode.OpCall:
			callee := v.prog.Funcs[in.A]
			// Arguments are already on the stack, in order, and become the
			// callee's first slots. Later locals push themselves as they are
			// declared, so the stack always holds exactly the frame's live
			// locals — the invariant the compiler's endScope maintains.
			base := len(v.stack) - callee.Arity
			v.frames = append(v.frames, frame{fn: callee, base: base})

		case bytecode.OpReturn:
			if done, err := v.doReturn(int(in.A)); done || err != nil {
				return err
			}

		case bytecode.OpHalt:
			return nil

		case bytecode.OpSpawn:
			callee := v.prog.Funcs[in.A]
			v.spawn(frame{fn: callee}, callee.Arity)

		case bytecode.OpSpawnValue:
			argc := int(in.A)
			at := len(v.stack) - argc - 1
			c := v.stack[at].AsFunc()
			v.spawn(frame{fn: c.Fn, closure: c}, argc)
			v.pop() // the closure, beneath the arguments

		case bytecode.OpMakeChan, bytecode.OpSend, bytecode.OpRecv, bytecode.OpClose, bytecode.OpSelect:
			if err := v.channel(in); err != nil {
				return err
			}

		default:
			// Arithmetic, comparison and logic live in arith.go, which reports
			// whether it recognized the opcode.
			handled, err := v.arith(in.Op)
			if !handled && err == nil {
				handled, err = v.numeric(in)
			}
			if err != nil {
				return err
			}
			if !handled {
				return v.panicf("internal: unimplemented opcode %s", in.Op)
			}
		}
	}
}

// doReturn pops the frame, moving the returned values down over its slots.
// It reports done when the outermost frame returned.
func (v *VM) doReturn(n int) (bool, error) {
	f := v.frames[len(v.frames)-1]
	v.frames = v.frames[:len(v.frames)-1]

	results := make([]Value, n)
	copy(results, v.stack[len(v.stack)-n:])

	// Discard the whole frame, arguments and locals alike, then push results.
	v.stack = v.stack[:f.base]
	v.stack = append(v.stack, results...)

	return len(v.frames) == 0, nil
}

func (v *VM) doPrint(argc int) error {
	args := v.stack[len(v.stack)-argc:]
	parts := make([]string, argc)
	for i, a := range args {
		parts[i] = a.Display()
	}
	v.stack = v.stack[:len(v.stack)-argc]

	// print is variadic and separates with a space, which chapter 04 calls a
	// wart to be removed once generics land.
	if _, err := fmt.Fprintln(v.out, strings.Join(parts, " ")); err != nil {
		return err
	}
	return nil
}

// checkIndex panics on an index out of range. "Indexing out of range is a
// panic. There is no unchecked variant in v1." (chapter 02 §array[T])
func (v *VM) checkIndex(a *Array, i Value) error {
	if a == nil || i.Kind != KindInt {
		return v.panicf("internal: indexing a value that is not an array")
	}
	if i.N < 0 || i.N >= int64(len(a.Elems)) {
		return v.panicf("index out of range [%d] with length %d", i.N, len(a.Elems))
	}
	return nil
}

// doRange builds range(end), range(start, end) or range(start, end, step):
// start up to but excluding end, counting down when step is negative.
//
// ponytail: materializes the whole array, O(n) memory for a loop that needs
// O(1). A counting loop in the compiler is the upgrade if it ever matters.
func (v *VM) doRange(argc int) (Value, error) {
	args := v.stack[len(v.stack)-argc:]
	v.stack = v.stack[:len(v.stack)-argc]
	start, end, step := int64(0), args[0].N, int64(1)
	if argc >= 2 {
		start, end = args[0].N, args[1].N
	}
	if argc == 3 {
		step = args[2].N
	}
	if step == 0 {
		// Unspecified by chapter 05, filed as Q18. An infinite loop is the
		// silent alternative; a panic at least says what happened.
		return Nil(), v.panicf("range step must not be zero")
	}
	var elems []Value
	for i := start; (step > 0 && i < end) || (step < 0 && i > end); i += step {
		elems = append(elems, Int(i))
	}
	return MakeArray(elems), nil
}

// ---------------------------------------------------------------------------
// Stack

func (v *VM) push(x Value) { v.stack = append(v.stack, x) }

func (v *VM) pop() Value {
	x := v.stack[len(v.stack)-1]
	v.stack = v.stack[:len(v.stack)-1]
	return x
}

// ---------------------------------------------------------------------------
// Panics

func (v *VM) panicf(format string, args ...any) error {
	return v.newPanic(fmt.Sprintf(format, args...))
}

// newPanic captures the stack trace at the point of failure.
func (v *VM) newPanic(msg string) error {
	p := &Panic{Msg: msg}
	for i := len(v.frames) - 1; i >= 0; i-- {
		f := v.frames[i]
		// pc has already advanced past the failing instruction.
		p.Trace = append(p.Trace, Frame{
			Func: f.fn.Name,
			File: f.fn.File,
			Line: f.fn.Chunk.LineAt(f.pc - 1),
		})
	}
	return p
}

// valueOf converts a compile-time constant into a runtime value. This is the
// one place the two representations meet.
func valueOf(k bytecode.Const) Value {
	switch k.Kind {
	case bytecode.ConstInt:
		return Int(k.I)
	case bytecode.ConstFloat:
		return Float(k.F)
	case bytecode.ConstComplex:
		return Complex(k.F, k.G)
	case bytecode.ConstString:
		return Str(k.S)
	case bytecode.ConstBool:
		return Bool(k.B)
	}
	return Nil()
}
