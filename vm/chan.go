package vm

import (
	"io"
	"math"
	"reflect"
	"sync"

	"github.com/bjornaer/ymir/compiler/bytecode"
)

// Concurrency. Chapter 07, hosted directly on Go's (decision D4): a task is a
// goroutine running its own VM, and a channel is a Go channel of Values.
//
// ponytail: a program whose every task is blocked is caught by the Go runtime,
// which reports "all goroutines are asleep - deadlock!" and exits 2 with a Go
// trace rather than an Ymir one. Tracking blocked tasks here is the upgrade, and
// is needed if the process ever keeps a goroutine of its own alive.

// A Chan is the object a KindChan value points at.
type Chan struct {
	c chan Value

	// zero is what a receive yields once the channel is closed and drained.
	// An enum or a channel type has none (chapter 02 §Zero values).
	zero    Value
	hasZero bool
}

// AsChan returns the channel a KindChan value holds, or nil.
func (v Value) AsChan() *Chan {
	c, _ := v.Ref.(*Chan)
	return c
}

// output serializes what tasks print, and drops it once the program has ended.
type output struct {
	mu     sync.Mutex
	w      io.Writer
	closed bool
}

func (o *output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed {
		return len(p), nil
	}
	return o.w.Write(p)
}

func (o *output) close() {
	o.mu.Lock()
	o.closed = true
	o.mu.Unlock()
}

// spawn pops argc arguments and runs f over them in a new task. Its results are
// discarded; its panic ends the program.
func (v *VM) spawn(f frame, argc int) {
	task := &VM{
		Args:     v.Args,
		prog:     v.prog,
		stack:    append([]Value(nil), v.stack[len(v.stack)-argc:]...),
		frames:   []frame{f},
		globals:  v.globals,
		out:      v.out,
		failed:   v.failed,
		funcRefs: map[int32]*Closure{},
	}
	v.stack = v.stack[:len(v.stack)-argc]
	go func() {
		if err := task.run(); err != nil {
			select {
			case v.failed <- err:
			default: // another task failed first, and the program is ending
			}
		}
	}()
}

// channel executes one channel instruction.
func (v *VM) channel(in bytecode.Instr) error {
	switch in.Op {
	case bytecode.OpMakeChan:
		n := v.pop().N
		// The bound keeps Go's own make from panicking on a size overflow.
		if n < 0 || n > math.MaxInt32 {
			return v.panicf("channel capacity out of range: %d", n)
		}
		ch := &Chan{c: make(chan Value, n)}
		if in.A == 1 {
			ch.zero, ch.hasZero = v.pop(), true
		}
		v.push(Value{Kind: KindChan, Ref: ch})

	case bytecode.OpSend:
		x := v.pop()
		c := v.pop().AsChan().c
		if closed := panics(func() { c <- x }); closed {
			return v.panicf("send on a closed channel")
		}

	case bytecode.OpRecv:
		ch := v.pop().AsChan()
		x, ok := <-ch.c
		return v.received(ch, x, ok, in.A == 1)

	case bytecode.OpClose:
		c := v.pop().AsChan().c
		if closed := panics(func() { close(c) }); closed {
			return v.panicf("close of a closed channel")
		}

	case bytecode.OpSelect:
		return v.doSelect(v.prog.Selects[in.A])
	}
	return nil
}

// received pushes the result of a receive: the value, and whether one was sent
// if the program asked.
func (v *VM) received(ch *Chan, x Value, ok, wantOk bool) error {
	if !ok {
		if !ch.hasZero && !wantOk {
			return v.panicf("receive from a closed channel whose element type has no zero value")
		}
		// A copy, so that no two receives own the same struct.
		x = ch.zero.Copy()
	}
	v.push(x)
	if wantOk {
		v.push(Bool(ok))
	}
	return nil
}

// doSelect waits for one of the cases. reflect.Select chooses among several
// ready ones pseudo-randomly, which chapter 07 makes normative.
func (v *VM) doSelect(cases []bytecode.SelectCase) error {
	arms := make([]reflect.SelectCase, len(cases))
	chans := make([]*Chan, len(cases))
	for i := len(cases) - 1; i >= 0; i-- { // the last case's operands are on top
		switch cases[i].Kind {
		case bytecode.SelectDefault:
			arms[i].Dir = reflect.SelectDefault
		case bytecode.SelectSend:
			x := v.pop()
			chans[i] = v.pop().AsChan()
			arms[i] = reflect.SelectCase{Dir: reflect.SelectSend,
				Chan: reflect.ValueOf(chans[i].c), Send: reflect.ValueOf(x)}
		case bytecode.SelectRecv:
			chans[i] = v.pop().AsChan()
			arms[i] = reflect.SelectCase{Dir: reflect.SelectRecv, Chan: reflect.ValueOf(chans[i].c)}
		}
	}

	var chosen int
	var got reflect.Value
	var ok bool
	if closed := panics(func() { chosen, got, ok = reflect.Select(arms) }); closed {
		return v.panicf("send on a closed channel")
	}

	if cases[chosen].Kind == bytecode.SelectRecv {
		x, _ := got.Interface().(Value)
		if !ok && cases[chosen].NeedsValue && !chans[chosen].hasZero {
			return v.received(chans[chosen], x, false, false) // reports it
		}
		if err := v.received(chans[chosen], x, ok, true); err != nil {
			return err
		}
	} else {
		v.push(Nil())
		v.push(Bool(false))
	}
	v.push(Int(int64(chosen)))
	return nil
}

// panics runs one channel operation and reports whether Go panicked. Each caller
// passes an operation that can panic for exactly one reason, a closed channel,
// and turns it into an Ymir panic: nothing is swallowed.
func panics(op func()) (closed bool) {
	defer func() { closed = recover() != nil }()
	op()
	return false
}
