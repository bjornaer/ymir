# 08 — The Quantum Fragment

> **Status: normative.** Chapter 02 defines the linearity rules; this chapter supplies the
> types that use them.

## Why this is in the language and not a library

Qiskit, Cirq, and Braket are libraries. A library cannot stop you from writing
`q2 = q1` and then operating on both, because Python's type system has no notion of a
value that may be used once. Every quantum framework in wide use therefore detects
no-cloning violations, use-after-measurement, and dropped entangled registers at
runtime, or not at all.

Ymir makes them compile errors. That is the entire argument for Ymir existing.

**Prior art to read before changing this chapter.** Ymir is not first here and should
not pretend to be. **Silq** (ETH Zurich, PLDI 2020) is the closest — its automatic
uncomputation of temporary values is the strongest idea in the space, and Ymir does
**not** currently have it. **Q#** (Microsoft) has the most mature tooling and a
qubit-borrowing discipline worth studying. **Quipper** (Haskell, embedded) established
linear typing for circuits. Anyone extending this chapter should be able to say what
Ymir does that these do not.

## Types

| Type | Multiplicity | Meaning |
|---|---|---|
| `qubit` | **linear** | a single two-level quantum system |
| `qreg[N]` | **linear** | `N` qubits, `N` a compile-time constant |
| `bit` | unrestricted | a classical measurement outcome; an enum, see below |

```ymr
enum bit {
    Zero,
    One,
}
```

`bit` is an enum rather than a `bool` so that `match` exhaustiveness applies to
measurement outcomes — forgetting the `One` case is a compile error.

## Allocation and disposal

```ymr
q := qubit()             # allocates one qubit in state |0>
r := qreg[4]()           # allocates 4 qubits, each in |0>
```

Every allocated qubit **MUST** be consumed exactly once (rule L1). The consuming
operations are:

| Operation | Effect |
|---|---|
| `measure(q) -> bit` | projects onto the computational basis; consumes `q` |
| `reset(q)` | returns `q` to \|0⟩ and releases it; consumes `q` |
| `discard(q)` | releases `q` without reporting an outcome; consumes `q` |
| `return q` | transfers the obligation to the caller |
| passing `q` by value | transfers the obligation to the callee |

`discard` exists and is spelled deliberately loudly. Dropping a qubit that is entangled
with another is physically meaningful — it decoheres the partner — so it **MUST** be
explicit. A qubit going out of scope unconsumed is a compile error, never an implicit
discard. `reset` and `discard` also take a whole `qreg`.

A qubit cannot be named once it is released, so nothing can observe the state `reset` left
it in: the two differ in what they say to the reader, and to a future hardware backend.

```ymr
func leaky() {
    q := qubit()
}                        # ERROR: q is not consumed
```

## Gates

A gate borrows its qubits mutably; it does not consume them. This is what makes
circuits read naturally while keeping single-use verifiable:

```ymr
import stdlib.quantum

quantum.h(q)
quantum.cnot(a, b)
```

The built-in gates are in `stdlib.quantum`, not in universe scope (resolved question R34).
Chapter 10 lists them.

Two `mut` borrows in one call **MUST** refer to distinct qubits. `cnot(q, q)` is a
compile error where aliasing is statically visible, and a panic otherwise. A register and
one of its qubits are not distinct.

### User-defined gates

```ymr
gate bell(a: mut qubit, b: mut qubit) {
    quantum.h(a)
    quantum.cnot(a, b)
}
```

A `gate` is a function restricted to unitary operations: its body **MUST NOT** measure,
allocate, discard, branch on a measurement outcome, or perform I/O. This restriction
is what makes a gate mechanically invertible:

```ymr
adjoint(bell)(a, b)              # the inverse gate, derived by the compiler
controlled(bell)(c, a, b)        # bell(a, b) where c is |1>
```

Precisely (resolved question R51):

- A linear parameter **MUST** be `mut`, and any other parameter **MUST NOT** be. A gate has
  no result.
- A body calls only gates, `adjoint` and `controlled`, functions of `stdlib.math`,
  conversions, enum variants, and built-in functions other than `print`, `panic`, `close`,
  `make_chan` and those that consume a qubit. A value that takes an ordinary function to
  compute is computed outside and passed in.
- It **MUST NOT** contain a function literal, use a channel or a module-level `var`, range
  over a map, or read a value of type `bit`.

`adjoint(g)` and `controlled(g)` are compile-time combinators. `g` **MUST** be the name of a
`gate` or another combinator applied to one, never an ordinary function or a variable
holding a gate. `adjoint(g)` has the parameters of `g`; `controlled(g)` has a `mut qubit`
before them. The result is a function value: call it, or bind it to a name. This is Q#'s
functor design and it is the reason `gate` is a distinct declaration form rather than an
annotation.

A gate's phase matters once it is controlled. `rz(q, PI)` and `z(q)` cannot be told apart,
but `controlled(rz)` and `controlled(z)` can.

## Measurement

```ymr
q := qubit()
quantum.h(q)
outcome := measure(q)     # q is consumed here

match outcome {
    Zero => print("0"),
    One  => print("1"),
}

quantum.h(q)              # ERROR: use of moved value q
```

Use-after-measurement is caught by rule L1, at compile time. This is the second error
class a library cannot catch.

## No-cloning

```ymr
q1 := qubit()
q2 := q1                  # moves; q1 is now invalid
quantum.h(q1)             # ERROR: use of moved value q1
```

Rule L2 (chapter 02) is the no-cloning theorem expressed as a typing rule. There is no
`copy(q)` and no way to write one — `copy` is defined only on unrestricted types.

## Registers

```ymr
r := qreg[3]()
quantum.h(r[0])
quantum.cnot(r[0], r[1])
quantum.cnot(r[1], r[2])

results := measure_all(r)      # -> array[bit]; consumes r
```

Indexing a `qreg` yields a mutable borrow of one qubit, not a move — the register
retains the obligation. `measure_all` consumes the whole register. Indexing with a
non-constant expression is legal, and the aliasing check for two `mut` borrows then
becomes a runtime check.

## Control flow on measurement

Branching on a measurement outcome is ordinary classical control flow, subject to rule
L4 — every branch must leave the same linear bindings live:

```ymr
m := measure(a)
match m {
    Zero => { },
    One  => quantum.x(b),  # b is borrowed, not consumed, in both arms: legal
}
discard(b)
```

```ymr
match m {
    Zero => discard(b),
    One  => { },           # ERROR: 'b' consumed in one arm but not the other
}
```

## Worked example: teleportation

```ymr
module teleport

import stdlib.quantum

gate bell(a: mut qubit, b: mut qubit) {
    quantum.h(a)
    quantum.cnot(a, b)
}

func teleport(payload: qubit) -> qubit {
    alice := qubit()
    bob   := qubit()
    bell(alice, bob)

    quantum.cnot(payload, alice)
    quantum.h(payload)

    m1 := measure(payload)
    m2 := measure(alice)

    match m2 {
        One  => quantum.x(bob),
        Zero => { },
    }
    match m1 {
        One  => quantum.z(bob),
        Zero => { },
    }

    return bob
}
```

`payload` and `alice` are consumed by `measure`; `bob` is returned, transferring its
obligation to the caller. The function typechecks precisely because every linear
binding has exactly one fate on every path.

## Execution

The reference backend is a **state-vector simulator** in the VM: 2^n complex amplitudes for
`n` qubits, with gates applied as index-pair updates.

A task can hold a limited number of qubits at once, and allocating one more is a panic. The
limit is at least 20; the reference implementation's is 28, where the state takes 4 GiB.
Each task has a state of its own, since no qubit can cross between tasks (rule L5).

Measurement outcomes are random, and differ from run to run. `quantum.seed(n)` makes those
of the calling task repeatable from that point on, for tests (resolved question R52).

Real hardware backends are out of scope for v1. The intended shape is that a program
targeting hardware is the same program, with the simulator swapped for a transpiler
emitting the vendor's IR — which is why `gate` bodies are restricted to unitary
operations.

## Not yet designed

- **Automatic uncomputation.** Silq's central contribution. Ymir has no story for
  temporaries, so ancilla management is manual and error-prone. This is the largest
  known gap and the strongest candidate for what Ymir could do better than Q#.
- **Ancilla borrowing.** Q#'s `borrowing` block, for qubits whose state need only be
  restored, not zeroed.
- **`qreg[N]` with runtime `N`.** Currently compile-time constant only.
- **Density matrices / noise models.** Pure states only.
- **Classical/quantum optimization loops** (VQE, QAOA), which are the actual workload
  most users have. Needs the classical side to be pleasant first.
