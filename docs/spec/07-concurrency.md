# 07 — Concurrency

Ymir's model is Go's: lightweight tasks communicating over typed channels. There is no
`async`/`await`, no futures, and no user-visible event loop.

The normative implementation hosts tasks on goroutines and channels on Go channels
(decision D4), so this chapter describes a model the host provides directly rather
than one emulated on top of something else.

*Legacy note:* the previous implementation ran tasks on a single-threaded asyncio
loop, so "concurrency" was cooperative interleaving under the GIL, never parallelism.
The model below is genuinely parallel.

## Tasks

```ymr
spawn worker(1, ch)
```

`spawn` evaluates the call's arguments **in the calling task, immediately**, then runs
the call in a new task. It is a statement and produces no value — there is no task
handle in v1.

A spawned call **MUST NOT** be passed a linear value (rule L5, chapter 02), and
**MUST NOT** be passed or capture a value that is not sendable (§Sendability).

The program exits when `main` returns, **without** waiting for spawned tasks.
Coordinate with channels if you need to wait (resolved question R32).

A panic in any task ends the whole program, as a panic in `main` does. If every task is
blocked and none can proceed, the program **MUST** report a deadlock on stderr and exit
with a non-zero status (resolved question R39).

## Channels

```ymr
ch := make_chan[int]()        # unbuffered (synchronous)
ch := make_chan[int](10)      # buffered, capacity 10
```

A negative capacity panics.

`chan[T]` is a typed conduit. Channels are reference values with **no zero value**
(chapter 02 §Zero values): `nil` belongs only to nullable types, so a `chan[T]` is never
`nil`. A channel that may be absent is `?chan[T]`, which must be narrowed before it is
sent on, received from, or closed (resolved question R26). *(This section previously
said the zero value was `nil` and that operations on it block forever, contradicting
chapter 02.)*

### Send and receive

```ymr
ch <- 42            # send; statement
v := <-ch           # receive; expression of type T
v, ok := <-ch       # two-value receive; ok is false if the channel is closed and drained
```

An unbuffered send blocks until a receiver takes the value. A buffered send blocks
only when the buffer is full. A receive blocks until a value is available.

`<-` is always a single token (chapter 01), so `a<-b` is a send.

### Closing

```ymr
close(ch)
```

After close: further sends **panic**; receives drain the buffer, then yield the zero
value with `ok == false` forever. Closing an already-closed channel panics.
Only the sending side should close a channel.

An element type with no zero value (chapter 02 §Zero values) has nothing to yield: there a
single-value receive panics once the channel is closed and drained, and the two-value form
is a compile error. Use `for v in ch` (resolved question R38).

A closed channel is what makes `for v in ch` terminate:

```ymr
for v in ch {        # ranges until ch is closed and drained
    print(v)
}
```

## `select`

Waits on multiple channel operations; proceeds with whichever is ready.

```ymr
select {
    case v := <-in:      print("got " + str(v))
    case out <- x:       print("sent")
    case default:        print("nothing ready")
}
```

A case is one send or one receive. A receive may declare (`v := <-ch`, `v, ok := <-ch`),
assign (`v = <-ch`), or discard (`<-ch`). Every case's channel, and every value to be sent,
is evaluated once, in source order, before any case is chosen. There is at most one
`default`. `break` and `continue` in a case apply to the enclosing loop.

If several cases are ready, one is chosen **pseudo-randomly** — this is normative, to
prevent starvation and to stop programs depending on case order. With no `default` and
nothing ready, `select` blocks. With `default`, it never blocks.

## Sendability

A type is **sendable** when a value of it can cross a task boundary. Sendable types are:

- the primitives — `int`, `float`, `complex`, `bool`, `string`;
- `matrix[T]` where `T` is `float` or `complex`;
- `chan[T]` where `T` is sendable;
- a `struct`, `enum` or `tuple` **all** of whose components are sendable;
- `?T` where `T` is sendable.

`array[T]` and `map[K, V]` are **not** sendable, whatever their elements, and neither is
any struct, enum or tuple that transitively contains one. Those two have reference
semantics (chapter 02), so passing one to another task would give two tasks the same
storage. A `func` is not sendable either: it carries whatever it captured.

A value of a non-sendable type crosses a task boundary in exactly three ways, and each is
a **compile error** naming the type and the capture or send that carries it:

```ymr
xs := [1, 2, 3]
spawn worker(xs)                   # ERROR: array[int] is not sendable
spawn func() { print(len(xs)) }()  # ERROR: the closure captures xs, an array[int]
ch := make_chan[array[int]]()      # ERROR: a channel's element type must be sendable
```

Send the elements, or a struct of primitives, or a channel of either. That is the cost of
the guarantee, and it is deliberate (resolved question R28).

### What a spawned call may reach

Three more ways to share storage do not pass through a value's type, and each is a
**compile error** (resolved question R31):

```ymr
var total: int = 0

func bump() { total = total + 1 }

func main() {
    spawn bump()                     # ERROR: bump reaches the module-level var total
    n := 0
    spawn func() { print(n) }()      # ERROR: captures n, which is assigned below
    n = 1
    p := Point{x: 1.0, y: 2.0}
    spawn p.scale(2.0)               # ERROR: scale borrows its receiver as mut
}
```

- Code reachable from a `spawn` **MUST NOT** name a module-level `var`. A function
  reaches every function and method its body mentions, called or not, transitively and
  across modules.
- A spawned function literal **MUST NOT** capture a local that is assigned anywhere after
  its declaration, in or out of the literal. Assigning includes `++`, compound
  assignment, storing to a field, and lending it to a `mut` parameter or receiver. Pass
  the value as an argument instead.
- A spawned call **MUST NOT** have a `mut` parameter or receiver.

The callee of a `spawn` is a declared function, a method, or a function literal; a
variable holding a function is not sendable and so cannot be spawned. A builtin or a `try`
cannot be either; wrap it in a function literal.

*This rule may be relaxed later* — an explicit transfer, a copy on send, or an ownership
transfer that proves the sender gave the value up — and any such relaxation only makes
rejected programs legal. Nothing written against this rule breaks.

## Memory model

A value sent on a channel **happens-before** the corresponding receive completes. This
is the only ordering guarantee Ymir provides, and channels are the only sanctioned
means of communication between tasks.

Ymir has no mutexes, atomics, or shared-memory primitives in v1, and needs none: the
only types with reference semantics are not sendable, and spawned code reaches no
module-level `var`, reassigned local or `mut` borrow (§Sendability), so two tasks never
hold the same mutable storage. There is no data race to describe, which is what closes
the last hole in "no undefined behaviour in safe code" (resolved questions R28 and R31). *(This
section previously called a concurrent mutation of a shared array "unspecified".)*

## Worked example

```ymr
module worker_pool

func worker(id: int, jobs: chan[int], results: chan[int]) {
    for j in jobs {
        results <- j * 2
    }
}

func main() {
    jobs := make_chan[int](100)
    results := make_chan[int](100)

    for w in range(1, 4) {
        spawn worker(w, jobs, results)
    }

    for j in range(1, 10) {
        jobs <- j
    }
    close(jobs)

    for a in range(1, 10) {
        print(str(<-results))
    }
}
```
