# 00 — Overview

## What Ymir is

Ymir is a statically typed, imperative, compiled language with algebraic data types,
Go-style concurrency, and a linearly typed quantum fragment. It targets a bytecode
virtual machine distributed as a single static binary.

The intended user is someone writing hybrid classical/quantum programs who wants the
compiler to catch quantum-mechanical errors — cloning a qubit, using a measured
qubit, dropping an entangled register — before the program runs. No mainstream
quantum framework can do this, because they are libraries, and a library cannot
enforce linearity in its host language's type system.

## Goals

1. **Correctness is checkable.** A program that typechecks does not violate
   no-cloning, does not use a consumed qubit, and does not ignore an error.
2. **One implementation, one semantics.** Exactly one execution engine is normative.
   Every divergence between engines is a bug class we are choosing not to have.
3. **Trivial to install and fast to compile.** `ymir` is one static binary with no
   runtime dependencies, no toolchain to install, no linker required. Compilation is
   measured in milliseconds.
4. **Everything normative is executable.** Every rule in this spec has a
   conformance case that asserts it.

## Non-goals

- **Peak native performance.** A bytecode VM is 10–50× slower than optimized native
  code. That is an accepted cost. An AOT backend is roadmapped, never a prerequisite.
- **Python compatibility.** Ymir is not Python with braces. Ymir values are Ymir
  values, not host-language values.
- **Being a general-purpose systems language.** No manual memory management, no
  pointers, no unsafe escape hatch in v1.
- **Object orientation.** No classes, no inheritance, no method resolution order.

## Locked decisions

These four are settled. Reopening any of them means rewriting large parts of the spec,
so they are recorded here with their reasoning.

### D1 — Errors are values, not exceptions

Functions signal recoverable failure by returning it. There is no exception type, no
`except`/`finally`, and no `throw`.

```ymr
enum DivError { ByZero, }

func divide(a: int, b: int) -> (int, DivError) {
    if b == 0 {
        return 0, DivError.ByZero
    }
    return a / b, nil
}

result, err := divide(10, 0)
if err != nil {
    match err {
        ByZero => print("division by zero"),
    }
    return
}
```

Error types compose by union, and `try` propagates:

```ymr
func loadConfig(path: string) -> (Config, IOError | ParseError) {
    data := try readFile(path)     # readFile fails with IOError
    cfg  := try parse(data)        # parse fails with ParseError
    return cfg, nil
}
```

*Why:* the VM needs no unwinding machinery; callers cannot silently skip a failure
path; and — decisively — exception unwinding through a scope holding a live qubit is
a question with no good answer. Linear types and stack unwinding are hostile to each
other. See [06-errors.md](06-errors.md).

*Cost, stated plainly:* the legacy implementation's exception subsystem and roughly
350 lines of passing tests are discarded.

The type of the error position is an **error set** — a single enum or a union of enums,
with subset assignability — and `try` propagates one. Both are specified in
[06-errors.md](06-errors.md); the reasoning is under *Resolved questions* below.

### D2 — Data is structs and enums, destructured by `match`

No classes and no inheritance. Product types are `struct`; sum types are `enum` with
payloads. `match` destructures them and **MUST** be exhaustive.

```ymr
enum Shape {
    Circle(float),
    Rect(float, float),
    Point,
}

func area(s: Shape) -> float {
    match s {
        Circle(r)    => return 3.14159 * r * r,
        Rect(w, h)   => return w * h,
        Point        => return 0.0,
    }
}
```

*Why:* exhaustiveness checking is the mechanism that makes measurement outcomes and
error cases impossible to forget. It also lowers to a jump table trivially, where a
method resolution order does not.

### D3 — The quantum fragment is normative now, implemented later

[Chapter 08](08-quantum.md) is part of v0.1 of this spec even though no
implementation will support it for months. Linear typing is not a feature that can be
bolted onto a finished type checker — it constrains how bindings, assignment, calls,
and scope exit are all defined. The checker is built to accommodate it from the first
commit, and the classical language is validated against it.

Chapter 08 is marked *unimplemented*. That is a schedule statement, not a
tentativeness statement.

### D4 — Bytecode VM in Go, single binary

The normative implementation compiles source to Ymir bytecode and executes it on a VM
written in Go.

*Why Go over LLVM:* LLVM requires users to have a toolchain and linker, optimization
passes dominate compile time, and native codegen is per-architecture work. All three
directly contradict Goal 3. *Why Go over Rust:* goroutines and channels host Ymir's
concurrency model 1:1 instead of emulating it, and Go's garbage collector is Ymir's
garbage collector — writing a GC is the single hardest part of a VM, and this deletes
that work item entirely.

*Deliberately deferred:* a native AOT backend, added only after the VM has frozen the
semantics, and gated on passing the identical conformance suite. Two backends where
neither is authoritative is precisely what produced the legacy implementation's
entry-point divergence.

## Resolved questions

### R1 — How do user types occupy the `error` position? → **error sets** (2026-08-20)

D1 gave `error` a normative role, D2 removed interfaces, and so nothing let a
user-defined type *be* an error. The first draft made `error` a concrete
`{message, kind}` struct with richer failures modeled as module-local enums. That
design does not work: a function calling two fallible things from different modules has
no type to name for its own error position, and the draft's own example was incoherent
— its `ParseError` enum had no success variant, so a successful `parseInt` had nothing
to return.

**Resolution: error sets.** The error position holds a single enum or a union of enums
(`IOError | ParseError`), with assignability by subset. A function's error set is the
union of its callees', and returning a callee's error propagates without wrapping.

*Why over interfaces (Go's answer):* recovering the concrete type from an interface
needs a downcast, which needs runtime type information — and Ymir has none. Without the
downcast you only ever get a string back, which is where the rejected struct design
already was. Error sets stay fully static, reusing the tagged-union representation
enums already require: no vtables, no dynamic dispatch, no RTTI.

*Why over keeping it closed:* stringly-typed module boundaries, permanently.

*Prior art:* Zig's error sets, in a language with near-identical constraints — small
compiler, no interfaces, no runtime type information. Ymir's variant unions
payload-carrying enums rather than payload-free error values, which is more expressive
and costs qualified patterns in `match`.

*Cost, stated plainly:* union assignability and exhaustiveness-over-unions are the two
hardest things in the type checker — harder than linearity. This moves Phase 2.

### R2 — Error propagation → **`try`** (2026-08-20)

`data := try readFile(path)` returns early with the error if non-nil. Adopted with R1,
because the checker work overlaps and because R1 without it is most of the cost for
less of the benefit. Go's verbosity reputation is overwhelmingly about lacking this
operator, not about its error interface.

### R3 — Nullability → **`?T`, a general type former** (2026-08-20)

R1's first draft made nullability **positional**: a union or enum in the final component
of a result type was nullable, the same type elsewhere was not. That is one type name
meaning two things depending on where it sits — invisible at a use site — and it barred
parameters, fields, and collection elements from ever being absent, for no reason.

**Resolution: `?T` is a general type former**, written wherever a type may appear.
`?int`, `array[?string]`, `func describe(e: ?IOError)`. `nil` belongs only to nullable
types, so `match` on an ordinary enum still needs no `nil` arm. Narrowing (`if x != nil`)
is a general rule rather than an error-specific one. `?` requires an unrestricted type:
`?qubit` is rejected, since a value that may be absent cannot be consumed exactly once.

The error position is then just `?E` with no special rule: `-> (Config, ?(IOError | ParseError))`.
Three characters per fallible signature, in exchange for a rule with no exceptions.

*Consequence to watch, flagged for Phase 3:* `?int` cannot be a bare 64-bit integer at
runtime. Nullable primitives need either a tagged representation or boxing, which is a
VM representation decision, not a checker one. Chapter 02 §Nullable types is normative;
how the VM represents it is not yet decided.

### R4 — Error set inference → **explicit, for now** (2026-08-20)

Error sets are written out. Zig infers them (`!T`), which removes real annotation
burden — the set is mechanically derivable, and writing it by hand means updating it up
the whole call chain whenever a leaf gains a failure mode.

Rejected for v1 because inference makes a function's failure modes invisible at its
signature, and because adding a variant to a private helper's enum then silently changes
the **public** type of everything that transitively `try`s it: callers' `match`
statements break with no edit to any signature.

Decisive: inference is purely **additive** later — a compiler can always begin computing
what people currently write, and existing code keeps working. The reverse is not true.
Explicit-first is the reversible choice.

*Implementation consequence:* with inference, error sets cannot be resolved
declaration-by-declaration; it becomes a fixed-point computation over the call graph
with an iterate-to-convergence pass for recursion. Staying explicit keeps Phase 2's
checker a single pass.

### R5 — Integer overflow → **traps** (2026-09-01)

Overflow of a signed 64-bit `int` is a **runtime panic**. Overflow while evaluating a
constant expression is a **compile error**, matching the existing rule that constant
division by zero is a compile error rather than a runtime panic.

*Why over wrapping (Go's and C's answer for signed types respectively):* wrapping is a
silent wrong answer, which is the exact defect class this rewrite exists to remove. Goal
1 is that no safe program has undefined or silently incorrect behavior, and an
`int` that quietly becomes negative past 2^63 violates the spirit of that even though it
is technically defined.

*Why over saturating:* clamping to `int64` bounds costs the same branch as trapping and
additionally destroys associativity, so `(a + b) - b` stops being `a`. It also produces
a wrong answer silently, with the same objection as wrapping.

*Cost, stated plainly:* a branch per arithmetic opcode in the VM. That is the price of
the guarantee, and a bytecode interpreter's dispatch overhead already dwarfs it. If
profiling later shows it matters, the reversible move is an explicit wrapping-arithmetic
builtin, not a change to `+`.

*Phase 2 consequence:* only constant folding is affected. The runtime trap is Phase 3.

### R6 — `let` / `mut` on locals → **not in v1** (2026-09-01)

Bindings stay mutable by default. `const` remains the immutable form for compile-time
values, and `mut` remains a marker on parameters and method receivers only.

Immutability-by-default is the better default, and this is not a claim otherwise. It is
deferred because it is **additive**: adding `let` later leaves every existing program
meaning what it meant, whereas making bindings immutable now rewrites every example in
this spec, `examples/tour.ymr`, and all conformance cases before a single line of the
type checker exists. Same reasoning as R4 — take the reversible option first.

*Implementation consequence:* the checker still carries a per-binding mutability flag,
because `const`, non-`mut` parameters, and non-`mut` receivers are already immutable.
The flag exists; in v1 plain locals simply always set it to mutable.

### R7 — Writing a `complex` value → **the parser folds `a ± bi`** (2026-09-01)

`2.0i` lexes as an imaginary literal of type `complex`, so `0.0 + 0.0i` — this spec's own
rendering of `complex`'s zero value, and the form used in chapter 02's `matrix[complex]`
example — was `float + complex`, which §Operand typing makes a type error. As written,
the only expressible complex value was a bare imaginary literal, and `complex` had no
writable zero value at all.

**Resolution:** a **complex literal** is a numeric literal followed by `+` or `-` and an
imaginary literal. `1.0 + 2.0i`, `1 - 3i`, `0.0 + 0.0i` are each a single constant of type
`complex`. Both parts **MUST** be literals; `x + 2.0i` where `x` is a `float` binding stays
a type error, because no implicit conversion exists.

*Why the parser and not the lexer:* lexing `1.0+2.0i` as one token requires the lexer to
decide where the literal ends, and the only available signal is whitespace — `1.0+2.0i`
one token, `1.0 + 2.0i` two. That is the maximal-munch ambiguity that made legacy lex
`x==-3` as `x` `==-` `3`, in a worse form, and it would make a language's meaning depend
on spacing. Folding in the parser gives the identical surface language with no lexer
change and no whitespace sensitivity.

*Rejected:* admitting `float` on one side of a `complex` operator. It works, and it would
be the language's first implicit conversion — chapter 02 says flatly that there is none,
and that rule is worth more than the convenience.

### R8 — A container of a linear type is **ill-formed** (2026-09-01)

`array[qubit]`, `map[K, qubit]`, `chan[qubit]`, `tuple[qubit, int]` and `matrix` of a
linear type are rejected at the point the type is written. Chapter 02 previously defined
linearity for `qubit`, `qreg[N]`, structs and enums, and said nothing about containers.

*Why reject rather than make the container linear:* rule L1 requires proving that every
linear value is consumed exactly once. An array's length is a runtime value, so the
checker cannot prove it for any array — treating `array[qubit]` as linear would promise a
guarantee it cannot verify per element. Rejecting it is the only reading the checker can
actually stand behind.

*Why this costs nothing:* `qreg[N]` is already the collection-of-qubits type, with `N` a
compile-time constant, which is exactly the case a checker can verify. A struct is still
free to contain a linear field, because a struct's shape is static.

### R9 — Does `main` return anything? → **`main()` or `main() -> ?error`** (2026-09-02)

Both forms are legal and nothing else is. `func main()` exits 0 on normal return.
`func main() -> ?error` exits 0 when it returns `nil`, and otherwise writes `str(err)` to
stderr and exits **1**. Either form panics to a non-zero exit.

*Why the error form exists:* R2 adopted `try` because Go's verbosity reputation is about
lacking that operator, and `main` is where the verbosity bites hardest — it is the one
function that calls everything else. Without an error position in `main`, every fallible
call there needs the explicit `if err != nil` form, which is exactly what `try` was
adopted to remove.

*Why not `-> int`:* it competes with panic for the meaning of the exit code, invites
arbitrary status numbers that nothing in the language can check, and does nothing for
`try`. An explicit exit is better served by a future `exit(code)` builtin, which is
additive.

*Why not `main()` alone:* it is the smaller language, but it makes the entry point the
one place `try` cannot be used, and the legacy CLI's habit of always exiting 0 is the
defect this needs to foreclose — the error form makes a failing `main` exit non-zero
without anyone remembering to write it.

### R10 — How the VM represents a value → **one uniform tagged `Value`** (2026-09-02)

Every runtime value is a single tagged struct carrying a kind and the payload for that
kind. `int` is not an unboxed machine word.

This **dissolves** the representation question R3 flagged rather than answering it: `?int`
cannot be a bare 64-bit integer, but if no `int` is a bare 64-bit integer either, then
`?int` needs no special case — absent is the nil kind, present is the int kind, and every
opcode that touches one already handles both.

*Cost, stated plainly:* memory and speed against unboxed primitives. Non-goal 1 already
accepts that a bytecode VM is 10–50× slower than optimized native code, and this is part
of the same bill.

*Why not box only nullables:* it is faster, and it gives one source-level type two runtime
representations that every opcode must distinguish. A split where two representations of
the same thing must be kept in agreement is precisely the shape of legacy's dual-backend
bug. Unboxing is available later as an optimization behind frozen semantics, which is the
same argument D4 makes for deferring a native backend.

### R11 — What does `str()` of an enum produce? → **the variant name** (2026-09-18)

`str(v)` of an enum value is the bare variant name, never qualified: `Point`, not
`Shape.Point`. A variant with a payload renders its payload in parentheses, each element
by its own `str()`, separated by `", "`: `Rect(3, 4)`, `NotFound(/etc/x)`. A string payload
is not quoted.

The predeclared `error` is the one exception: `str(error.Msg(s))` is `s`. Chapter 03 writes
`str(err)` to stderr when `main` returns an error, and `Msg(could not start)` there would
be noise wrapping the only thing the user needs.

*Why unqualified:* an error set such as `?(IOError | ParseError)` is matched by variant
name, and the variant name is what the programmer wrote at the construction site. Two
enums that share a variant name are already ambiguous at construction (chapter 02) and must
be qualified there; `str()` output is for humans, not for round-tripping.

*Invalidates:* nothing. Chapter 06 said every enum has an auto-derived `str()` and never
said what it produced. Case `types/enum_str` pins it.

## Open questions

Unresolved. Do not treat any of these as decided.

### Q2 — Is `Result[T, E]` in the stdlib alongside `(T, error)`?

Largely mooted by R1 — error sets cover what `Result` was wanted for. Kept open only
in case a chaining/combinator API turns out to be wanted. Current lean: no. Requires
generics (Q3).

### Q3 — Generics: in v1, or after?

`array[T]` and `map[K, V]` are built-in generic types. Whether *users* can write
`func map(xs, f)` generically is unanswered. Monomorphizing in a bytecode compiler is
straightforward; the type checker cost is real, and R1 already added to it. Deferring
means the stdlib is written against concrete types and later needs revision.

### Q6 — Data races on shared `array` / `map` between tasks

Currently *unspecified* — the one hole in "no undefined behavior in safe code". Options:
a race detector in the VM (cheap for a bytecode interpreter, unlike native code), or
making those types non-sendable so sharing is impossible. **Blocks Phase 5.**

### Q7 — Structured concurrency instead of Go's detached `spawn`?

`main` returning does not wait for spawned tasks. Go's choice here is widely regarded as
its worst concurrency decision.

### Q15 — In what order do module-level `var` initializers run?

Chapter 03 makes module-scope declarations visible regardless of textual order, so
`var a: int = b` may name a `var b` declared below it. It does not say what `a` gets.
The implementation runs initializers in declaration order, so `a` reads `b`'s zero
value — which is defensible and silent, and silence is the objection.

Options: keep declaration order and make a forward reference between initializers a
compile error; or order them by dependency, as Go does, and make a cycle the error.
The second is friendlier and needs a dependency graph over module-level initializers.
Found while implementing the initializer sequence in Phase 3. **Blocks nothing**, but
the longer it stays open the more code depends on whichever answer is accidental.

### Q14 — Where do the built-in quantum gates live?

[Chapter 08](08-quantum.md) lists `h`, `x`, `y`, `z`, `s`, `t`, `rx`, `ry`, `rz`, `cnot`,
`cz`, `swap` and `toffoli` as bare `func` signatures without saying what scope they are
in. Universe scope is the obvious reading and the wrong one: `x`, `y`, `z`, `s` and `t`
are among the most common variable names in any program, and putting them there means a
typo'd `x` resolves to the Pauli-X gate instead of being reported as undefined. A local
binding would shadow them, per chapter 01, but only where one exists.

A `stdlib.quantum` module reached as `quantum.h(q)` avoids that entirely and matches
chapter 03's rule that every non-local name is traceable to an import. It costs a
qualifier on every gate application, in a fragment where gate application is most of the
code. Found while implementing linearity in Phase 2. **Blocks the `quantum/` conformance
cases and Phase 7**, not Phase 2.

### Q12 — Are `as` and `default` reserved words or contextual identifiers?

`as` (import alias) and `default` (a `select` case) are parsed as contextual identifiers,
which chapter 01's keyword list does not mention. Either reserve them or document them as
contextual. Found while implementing Phase 1. **Blocks nothing before Phase 6.**

## Relationship to the legacy implementation

`/ymir-legacy-py/` holds the frozen Python implementation. It is a *reference for what
the language used to do*, not an authority on what it should do. Its known defects are
catalogued in `/ymir-legacy-py/README.md`; several conformance cases exist specifically
to assert the opposite of what it does.
