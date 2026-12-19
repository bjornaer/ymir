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

### D3 — The quantum fragment is normative before it is implemented

[Chapter 08](08-quantum.md) was part of this spec from v0.1, before anything ran it. Linear typing is not a feature that can be
bolted onto a finished type checker — it constrains how bindings, assignment, calls,
and scope exit are all defined. The checker is built to accommodate it from the first
commit, and the classical language is validated against it.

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

### R12 — What do `print` and `str()` produce for a composite value? → **a literal-like form** (2026-09-18)

A struct renders as `Point{x: 1, y: 2}`, fields in declaration order. An array renders as
`[1, 2]`, a map as `{"a": 1}` with entries in iteration order, a tuple as `(1, "x")` (a
one-element tuple as `(1,)`), and a matrix as nested rows, `[[1.0, 2.0], [3.0, 4.0]]`.
Elements are separated by `", "`. Inside a struct, array, map, tuple or matrix a
**string** element is written quoted, with chapter 01's escapes, so `["a"]` is not
confused with `[a]`; every other element is rendered by its own `str()`, which is how an
enum payload inside an array keeps R11's unquoted form. A top-level string is never
quoted: `print("a")` writes `a`. An enum whose payload holds a composite renders it
recursively: `Wrap([1, 2])`. `str()` or `print` of a function or a channel is a
**compile error**.

*Why:* it mirrors the literal syntax the programmer wrote, so output reads as source, and
quoting nested strings is the only way `["a, b"]` and `["a", "b"]` stay distinguishable.

*Rejected:* refusing to render composites at all, which is what Phase 4 did while this
was open. It made the most common debugging statement in any language a compile error.
*Rejected:* quoting a top-level string, which would make `print("hello")` write quotes.

*Invalidates:* the compile-time refusal of `print`/`str` on structs, arrays, maps, tuples
and matrices. Chapter 02 §Rendering. Cases `types/str_of_struct`, `types/str_of_array`,
`types/str_of_map`, `types/str_of_tuple`, `types/str_of_matrix`,
`types/str_quotes_nested_strings`, `types/str_of_enum_with_composite_payload`,
`types/str_of_function_is_error`.

### R13 — In what order are a struct literal's field values evaluated? → **source order** (2026-09-18)

`Point{y: f(), x: g()}` calls `f` before `g`: the order written, not the order declared.
*Why:* chapter 04 already makes every other evaluation left to right, and this is the only
order visible in the text. *Rejected:* declaration order, which would make a literal's
effects depend on a declaration somewhere else. *Invalidates:* nothing; it was
unspecified. Chapter 04 §Evaluation order. Case `expr/struct_literal_fields_evaluate_in_source_order`.

### R14 — What does `range(a, b, 0)` do? → **it panics** (2026-09-18)

*Why:* the alternative is an infinite loop, which is a silent failure; a step of zero is
a bug, like division by zero, and gets the same treatment. *Rejected:* an empty range,
which silently skips the loop body. *Invalidates:* nothing. Chapter 05 §for and chapter 06
§panic. Case `control/range_zero_step_panics`.

### R15 — Is `range(n)` legal? → **yes, and it means `range(0, n)`** (2026-09-18)

*Why:* the checker already accepted it and it is the most common loop in practice.
*Rejected:* requiring the start, which is noise in the common case. *Invalidates:*
nothing. Chapter 05 §for. Case `control/range_one_argument`.

### R16 — `copy()` depth, and the range forms over a string and over a map with one name (2026-09-18)

- `copy(a)` is **one level deep**: the new array or map has its own storage, and each
  element is copied as a value is copied — a struct element deeply, an array or map
  element by sharing its reference. *Why:* it is what "value semantics for structs,
  reference semantics for arrays and maps" already implies for each element; a deep
  copy would be a second, different copy rule. *Rejected:* a fully deep copy.
- `for b in s` over a `string` yields its **bytes** as `int`, consistent with `s[i]`.
  `for c in chars(s)` yields Unicode scalars. *Rejected:* yielding scalars, which would
  make `for` and `s[i]` disagree about what a string's elements are.
- `for k in m` with one name over a map yields its **keys**. *Rejected:* making it an
  error, which Go does not, for no gain.

*Invalidates:* nothing. Chapter 02 §array, chapter 05 §for. Cases
`types/copy_is_one_level_deep`, `control/for_over_string_yields_bytes`,
`control/for_over_map_one_name_yields_keys`.

### R17 — What does changing a map during `for k, v in m` do? → **nothing the loop sees** (2026-09-18)

The loop iterates a snapshot of the entries taken when it starts. An entry added during
the loop is not visited; an entry deleted during the loop is still visited, with the value
it had when the loop started. *Why:* it is deterministic and safe, and it matches how the
arrays a map yields its entries into behave. *Rejected:* Go's rule (a deleted entry is not
visited, an added one may or may not be), whose "may or may not" is unspecified behaviour.
*Invalidates:* nothing. Chapter 05 §for. Case `control/map_loop_iterates_a_snapshot`.

### R18 — `v, ok := m[k]` when `V` has no zero value → **a compile error** (2026-09-18)

There is nothing to put in `v` when the key is absent. *Rejected:* making `v` a `?V`,
which changes the type of `v` depending on the form of the index. Use `m[k]` after
checking membership another way. *Invalidates:* nothing; the compiler already refused it,
and the checker now does, so `ymir check` reports it. Chapter 04 §Indexing and selection.
Case `types/map_two_value_needs_zero_value`.

### R19 — Is a loop variable a fresh binding per iteration? → **yes, in every loop form** (2026-09-18)

Each iteration of `for x in xs` and of `for i := 0; ...; i++` has its own binding, so a
closure created in one iteration keeps that iteration's value. In the C-style form the
value is copied into the next iteration's binding before the post statement runs, which is
Go 1.22's rule. *Why:* capturing a shared loop variable was one of the most common closure
bugs in Go, and Go changed its own rule to this. *Rejected:* one binding per loop.
*Invalidates:* the Phase 4 behaviour of the C-style form. Chapter 05 §for. Case
`control/for_c_style_fresh_binding_per_iteration`.

### R20 — When are a multiple assignment's target operands evaluated? → **first, as in Go** (2026-09-18)

`a[i], i = x, y` evaluates the targets' own operands (bases and indices) left to right,
then every right-hand value, then stores left to right. So with `i == 0` it stores into
`a[0]`. *Rejected:* evaluating each target's operands at its store, which makes an
earlier store change which location a later target names. *Invalidates:* nothing.
Chapter 05 §Assignment. Case `control/tuple_assignment_target_operands_first`.

### R21 — `int()` or `float()` of a `complex` → **a compile error** (2026-09-18)

A complex number comes apart with `real()` and `imag()`; a conversion that silently drops
the imaginary part is the implicit loss of information chapter 02 exists to prevent.
*Invalidates:* the checker's acceptance of any numeric source. Chapter 02 §Numeric
conversion. Cases `types/complex_to_int_is_error`, `types/complex_to_float_is_error`.

### R22 — What does `==` on a matrix mean? → **same shape and equal elements** (2026-09-18)

Two matrices are equal when they have the same number of rows and columns and every
element is equal (IEEE for float and complex, so a `nan` element makes them unequal).
Matrices of **different shapes compare unequal**; that is never a compile error or a
panic, even when both shapes are known statically. *Why:* chapter 02's static-shape rule
is for operations that are undefined on mismatched shapes (`@`, `+`, `-`, `*`); `==` is
defined on any two values of a type, as arrays of different lengths compare unequal.
*Invalidates:* the Phase 4 compile-time refusal. Chapter 04 §Operand typing. Case
`types/matrix_equality`.

### R23 — How does a float render? → **shortest round-trip, with `.0` on whole numbers** (2026-09-18)

A float renders as the shortest decimal that reads back as the same value. When its
decimal exponent is less than -4 or at least 6 — that is, below `0.0001` or at or above
`1000000.0` in magnitude — it is written in exponent form; otherwise positionally, and a
positional whole number gets `.0` (`4.0`, not `4`). The exponent form is the shortest
mantissa, `e`, a sign, and at least two exponent digits: `1e+06`, `1.234567e+06`, `1e+19`,
`1.5e-07`. Infinities are `+Inf` and `-Inf`, NaN is `NaN`, and negative zero is `-0.0`. A
complex renders its real part, then `+` or `-` by the sign of the imaginary part, then the
imaginary part's magnitude and `i`: `1.0+2.0i`, `0.0-1.0i`.

*Why:* shortest round-trip never lies about a value and never pads it, and `.0` keeps a
float distinguishable from an int in output, which case `types/float_literal_arithmetic`
already relied on. This is exactly what Phase 4 shipped, recorded rather than changed.

*Rejected:* a fixed number of decimals, which lies about precision. *Rejected:* a higher
exponent threshold (JavaScript's `1e21`), which would print a million positionally; it is
defensible, but it was not what was chosen, and the output is now pinned.

*Invalidates:* nothing; it was unspecified. Chapter 02 §Rendering. Case
`types/float_rendering`.

### R24 — What is the module root of a single-file program? → **the file's own directory** (2026-09-18)

`ymir run f.ymr` and `ymir check f.ymr` treat the directory containing `f.ymr` as the
module root, so chapter 03's rule makes the module name `f`: a file whose `module`
declaration names anything else is a compile error. *Why:* chapter 03 already requires the
name to match the path; this only says what the path is relative to when no project
exists. *Rejected:* accepting any name for a single file, which makes a file mean
something different on its own than inside a project. *Invalidates:* nothing in the suite;
every case already complies. Chapter 03 §Module declaration. Case
`decl/module_name_matches_file`.

### R25 — Can a non-`mut` parameter be assigned? → **no, nor its fields or elements** (2026-09-18)

A parameter not marked `mut` is immutable: `p = ...`, `p.x = ...`, `xs[0] = ...`,
`m[k] = ...`, `p.xs[0] = ...`, `op=`, `++`, `append` and `delete` through it are compile
errors. This applies even to arrays and maps, whose storage the caller shares: without
`mut` the callee may read it and keep a reference to it, but not write through that
parameter. *Why:* chapter 04 already says assignment to an index or field is legal only
where the base is mutable, and `append`/`delete` already required `mut`; allowing element
writes but not growth was inconsistent. *Rejected:* allowing element writes through a
reference-typed parameter, which was the Phase 2 checker's behaviour. *Invalidates:* that
behaviour; no case relied on it. Chapter 03 §Parameter passing. Cases
`decl/param_not_assignable`, `expr/param_field_not_assignable`,
`expr/param_element_not_assignable`.

### R26 — Does `chan[T]` have a zero value? → **no; chapter 02 wins** (2026-09-18)

Chapter 07 said a channel's zero value is `nil` and that operations on a `nil` channel
block forever, and chapter 06 listed "close of a `nil` channel" as a panic. Both
contradicted chapter 02 and rule N3: `nil` belongs only to nullable types, so a
`chan[T]` is never `nil`. A channel that may be absent is `?chan[T]`, and it must be
narrowed before it is used. *Invalidates:* chapter 07 §Channels' zero-value sentence and
the `nil` clause of chapter 06 §panic. Case `types/chan_has_no_zero_value` (existing).

### R27 — What do `break` and `continue` do inside a `match` arm? → **apply to the enclosing loop** (2026-09-18)

A `match` is not a loop and is not a target for `break`; "no `break` out of a `match`"
means only that. `break` or `continue` in an arm acts on the innermost enclosing loop, and
is a compile error when there is none. *Invalidates:* nothing. Chapter 05 §break and
continue. Case `control/break_inside_match_arm`.

### R28 — Data races on shared `array`/`map` → **they are not sendable** (2026-09-21)

An `array`, a `map`, and any struct, enum or tuple that transitively contains one are
**not sendable**: capturing one in a `spawn`ed closure, passing one to a `spawn`ed call,
or naming one as a channel's element type is a **compile error** naming the type and the
capture or send that carries it. Sendable is everything else: the primitives (`int`,
`float`, `complex`, `bool`, `string`), a `matrix` whose elements are primitives, an
enum, struct or tuple all of whose components are sendable, and `chan[T]` itself where
`T` is sendable.

*Why prevention over detection:* a race detector in the VM finds a race only on the runs
where it happens, so the hole in goal 1 — no undefined behaviour in safe code — would
stay open for every run it missed, and "unspecified" would remain in this chapter. The
check costs nothing at runtime, the checker already does this shape of analysis (rule L5
for linear captures, and the refusal to capture a `mut` parameter), and a compile error
is testable where a race is not.

*Why not a race detector:* it is the only option that keeps the current language, and it
is the option that cannot be tested. It also costs on every access, in the one place a
bytecode VM is already slowest.

*Cost, stated plainly:* a producer/consumer pipeline cannot hand an `array` to a worker.
It sends elements, or a struct of primitives, or a `chan` of either. That is the price of
the guarantee.

*Reversible:* every program that compiles under this rule still compiles if sendability
is later widened by an explicit transfer, a copy-on-send, or an ownership transfer that
proves the sender gave the value up. Widening only turns rejected programs into legal
ones, so the strict rule is the safe one to ship first.

*Invalidates:* chapter 07 §Memory model's "unspecified" data race, which was the last
hole in goal 1. Chapter 07 §Sendability, chapter 02 §array and §map cross-references.
Cases `concurrency/array_not_sendable_to_spawn`, `concurrency/chan_of_array_rejected`,
`concurrency/struct_with_array_not_sendable`, `concurrency/struct_of_primitives_is_sendable`.

### R29 — Order of module-level `var` initializers → **no forward references** (2026-09-21)

Initializers run in **declaration order**, and a module-level `var`'s initializer may name
only `var`s declared **above** it. A forward reference between initializers is a compile
error naming both declarations. A `var` with no initializer still binds its type's zero
value, and a `func`, `struct`, `enum` or `const` is unaffected — those stay visible
regardless of order (chapter 03 §Scope).

*Why:* the implementation ran initializers in declaration order, so a forward reference
silently read a zero value. Silence is the objection: the program looked correct and was
not. Rejecting it makes the one case that could surprise anyone impossible to write.

*Rejected:* ordering initializers by dependency, as Go does, with a cycle as the error.
It is friendlier, and it is more machinery — a dependency graph over initializers — for a
case that is rare in practice. It is also the compatible direction: adding dependency
ordering later turns programs that are rejected today into legal ones and changes the
meaning of none, so this is the reversible choice.

*Invalidates:* case `scope/module_var_forward_initializer`, which asserted the
zero-value read; it is rewritten as a compile-error case in the same change. Chapter 03
§Variables. Case `scope/module_var_forward_initializer`.

### R30 — A value that contains itself → **`...` at the repeat** (2026-09-21)

A value can contain itself, because a struct field of array type shares storage:
`append(n.kids, n)` on `struct Node { kids: array[Node] }` builds one.

- **Rendering** a value already being rendered writes `...` in its place: the `Node`
  above renders as `Node{kids: [...]}`. "Already being rendered" is along the
  current path only — a value that appears twice side by side is rendered twice. An array
  or map is the same one by identity. A struct is a value and has no identity, so it is the
  same when all its fields are *(clarified 2026-12-19: the first wording said "struct
  object", under which the copy `append` makes would render one level deeper than this
  example and its case)*.
- **`==`** treats a pair of objects already being compared as equal, so comparison
  terminates: two cyclic values are equal when no *finite* difference distinguishes them.
  This is `reflect.DeepEqual`'s discipline.

*Why:* both operations are total on every other value, and a program that builds a cycle
is not wrong — it built exactly what the type allowed. Failing on it makes a legal value
unprintable.

*Rejected:* forbidding the shape in the type system, which would forbid the ordinary
tree-with-parent-pointers alongside the cycle. *Rejected:* panicking, which is where the
implementation is today: it is loud and it is not undefined behaviour, but it makes a
legal value unusable.

Chapter 02 §Rendering, chapter 04 §Operand typing. Cases
`types/str_of_cyclic_value`, `types/cyclic_values_compare_equal`.

### R31 — The races R28 left → **spawned code shares nothing mutable** (2026-12-19)

R28 made `array` and `map` unsendable, but three ways to share storage between tasks
never go through a sendable type at all. Each is a compile error:

- **A module-level `var`.** Code reachable from a `spawn` may not read or write one.
  Reachable is by *mention*: a spawned function reaches every function and method its
  body names, called or not, transitively. Function values are not sendable, so every
  function a task can run is one that the code it reaches names.
- **A captured local.** Closures capture by reference, so a spawned function literal may
  capture a local only if nothing assigns it after its declaration, in either task.
  Assigning includes `++`, a compound assignment, storing to a field, and lending it to
  a `mut` parameter or receiver. The fix is to pass the value as an argument.
- **A `mut` borrow.** A spawned call may not have a `mut` parameter or receiver: the
  borrow would outlive the statement that made it.

It also settles that `func` is **not sendable**, since a function value carries its
captures. A `spawn` therefore names a declared function, a method, or a function literal,
never a variable holding a function.

*Why:* without these, `n = n + 1` in two tasks is a data race in a program that
typechecks, which is the hole in goal 1 that R28 claimed to close.

*Cost:* conservative. A module-level `var` that is never assigned is still refused (use a
`const`), and so is a local assigned only before the `spawn`. *Rejected:* locking every
module-level `var`, which makes single accesses safe and leaves `n = n + 1` wrong; and
giving each task its own copy, which silently changes what a `var` means.

*Reversible:* relaxing any of the three only legalizes rejected programs. Chapter 07
§Sendability. Cases `concurrency/spawn_reaches_module_var`,
`concurrency/spawn_reaches_module_var_by_mention`,
`concurrency/spawn_captures_assigned_local`,
`concurrency/spawn_captures_unassigned_local`, `concurrency/spawn_mut_parameter`,
`concurrency/spawn_func_value`, `concurrency/chan_of_func_rejected`.

### R32 — Structured concurrency instead of a detached `spawn`? → **no; `spawn` is detached** (2026-12-19)

`main` returning ends the program without waiting for spawned tasks, as chapter 07 says.
A scope that joins its tasks can be added later as a new form without changing this one.
(Was Q7.)

### R33 — User-facing generics → **not in v1** (2026-12-19)

`array`, `map`, `chan`, `matrix` and `tuple` remain the only parameterized types. The
cost is that stdlib helpers are written against concrete types. Adding generics later is
additive. (Was Q3.)

### R34 — Where do the built-in gates live? → **`stdlib.quantum`** (2026-12-19)

Gates are reached as `quantum.h(q)` after `import stdlib.quantum`. In universe scope, `x`,
`y`, `z`, `s` and `t` would turn a typo into a Pauli gate instead of an undefined name.
The cost is a qualifier on every application; `import stdlib.quantum as q` shortens it.
(Was Q14.)

### R35 — Are `as` and `default` reserved? → **no, they are contextual** (2026-12-19)

`as` is special only after an import path and `default` only after `case` in a `select`.
Both are ordinary identifiers elsewhere. Chapter 01 §Keywords. Case
`lexical/contextual_identifiers`. (Was Q12.)

### R36 — Is `Result[T, E]` in the stdlib? → **no** (2026-12-19)

Error sets (R1) cover what it was wanted for, and it would need generics (R33). (Was Q2.)

### R37 — Are a struct field's methods promoted to the outer struct? → **no** (2026-12-19)

Write the forwarding method. Promotion would make a struct's method set depend on its
fields' types and needs an ambiguity rule, the start of the method resolution order D2
removed. It is additive if it is ever wanted. (Was Q29.)

### R38 — Receiving from a closed channel whose element type has no zero value → **panic, or a compile error** (2026-12-19)

Chapter 07 says a closed, drained channel yields the zero value, and an enum, a bare
union or a `chan` has none (chapter 02). A single-value receive **panics** there; the
two-value form `v, ok := <-ch` is a **compile error**, as it is for a map (R18). `for v in
ch` and `case <-ch:` never need the value, so both work for every element type.

Cases `concurrency/receive_closed_without_zero_value_panics`,
`concurrency/two_value_receive_needs_zero_value`, `concurrency/range_over_channel`.

### R39 — Failure in a concurrent program → **any panic ends it, and a deadlock is reported** (2026-12-19)

- A panic in **any** task ends the whole program, with that task's stack trace and a
  non-zero status, whatever `main` is doing.
- When every task is blocked and none can proceed, the program **MUST** report a deadlock
  on stderr and exit non-zero. It must not hang.
- `make_chan` with a negative capacity panics.
- `spawn` takes a declared function, a method or a function literal. A builtin, a
  conversion or a `try` is a compile error; wrap it in a function literal.

*Why:* a task that fails quietly, or a program that hangs, is the silent failure goal 1
rules out. Chapter 07 §Tasks. Cases `concurrency/task_panic_ends_program`,
`concurrency/deadlock_is_reported`, `concurrency/make_chan_negative_capacity_panics`,
`concurrency/spawn_builtin_rejected`, `concurrency/spawn_try_rejected`.

### R40 — What is the module root when the entry file is in a subdirectory? → **what its declared name implies** (2026-12-19)

The declared name is stripped from the end of the file's path, and what is left is the root.
R24 is the one-component case. *Why:* without it a library module `util/text.ymr`, which must
declare `module util.text` to be imported, could not be checked by itself. *Rejected:* a
project file or a `-root` flag; nothing else needs configuring. Chapter 03 §Module
declaration. Case `decl/module_root_above_entry`.

### R41 — In what order are modules initialized? → **dependencies first, each once** (2026-12-19)

Imports are followed in the order written. R29 orders the `var`s inside a module; this orders
the modules. Cycles are rejected, so the order always exists. Chapter 03 §Initialization.
Case `module/initialized_once_after_its_imports`.

### R42 — Is a method of an exported type exported with it? → **no, it needs its own `export`** (2026-12-19)

`export` applies to `func`, and a method is one. Otherwise an exported type could have no
private helpers. Fields have no such marker, so an exported struct's fields are all visible;
a per-field marker is additive if it is wanted. Chapter 03 §Exports. Case
`module/unexported_method`.

### R43 — How does a pattern tell apart two enums of one name? → **it names the module** (2026-12-19)

A union may combine `a.ReadError` and `b.ReadError`. The pattern grammar had room for
`Enum.Variant` only, so such a union could not be matched without `_`. Patterns accept
`module.Enum.Variant`. Chapters 06 §Qualified patterns and 09. Cases
`module/union_pattern_names_module`, `module/union_pattern_ambiguous`.

### R44 — What may be passed to a `mut` parameter? → **a writable place of exactly its type** (2026-12-19)

A `mut` parameter of any type refers to the caller's variable, field or element. Chapter 03
said "a mutable reference to the caller's binding" without saying what else could be passed.
*Why each rule:* a temporary has nothing to update; lending a non-`mut` parameter would
write through it, which R25 forbids directly; and `clear(n: mut ?int)` given an `int` would
leave `nil` in it.

*Invalidates:* programs passing a literal, or their own non-`mut` parameter, to a `mut` one.
No conformance case did. Chapter 03 §Parameter passing. Cases `decl/mut_scalar_parameter`,
`decl/mut_array_parameter_rebinds`, `decl/mut_parameter_of_captured_variable`,
`decl/mut_argument_must_be_a_place`, `decl/mut_argument_must_be_mutable`,
`decl/mut_argument_type_is_exact`.

### R45 — What is `p.method` without a call? → **a function holding a copy of `p`** (2026-12-19)

Structs have value semantics, so the copy is what assignment would do. A `mut` receiver is
refused: the function could outlive the variable it would write to. Chapter 03 §Functions as
values, and closures. Cases `decl/method_value`, `decl/method_value_mut_receiver_rejected`.

### R46 — What is in the v1 standard library? → **`math`, `strings`, `io`, `os`, `time`** (2026-12-19)

What a command-line program needs and cannot write for itself. *Rejected for v1:* HTTP, dates
and collections, until a program needs them; sorting beyond `strings.sorted`, which needs
generics (R33). Chapter 10. Cases `stdlib/*`.

### R47 — How does a program choose its exit status? → **`os.exit`, 0 to 255, ending every task** (2026-12-19)

It joins R39's list of what ends a program. Out of range is a panic, because the system
would truncate 256 to 0 and report success. Chapter 10 §stdlib.os. Cases `stdlib/os_exit`,
`stdlib/os_exit_from_a_task`, `stdlib/os_exit_out_of_range_panics`.

### R48 — How is a program tested? → **`test_*` functions in `*_test.ymr` files, run by `ymir test`** (2026-12-19)

No syntax is added. A test is an ordinary function that panics or returns an error, each run
as its own program so that one cannot affect the next. *Rejected:* a `test` keyword, and
letting a test file see what its subject does not export. Chapter 10 §stdlib.testing. Cases
`stdlib/testing_check`, `stdlib/testing_check_panics`; `cmd/ymir` tests the command itself.

*Invalidates:* R46's list of modules, which gains `testing`.

### R49 — Which paths and places do the linearity rules cover? → **all of them** (2026-12-19)

Rules L1 to L6 were written for straight-line code. Implementing the simulator showed programs
that kept to their letter and still lost or duplicated a qubit: `return` with one live,
`_ = qubit()`, `q = qubit()` over a live `q`, `discard` of a borrowed parameter or of `r[0]`, and
`false && measure(q) == bit.One`. L4 also rejected `if c { discard(q) return }`, which is
sound. Chapter 02 §Linearity rules lists what follows.

*Invalidates:* programs doing any of these. No conformance case did. Cases
`quantum/borrowed_not_consumed`, `quantum/live_at_return`, `quantum/live_at_break`,
`quantum/consumed_before_return`, `quantum/blank_not_linear`, `quantum/linear_not_assigned`,
`quantum/linear_module_var`, `quantum/consumed_in_short_circuit`,
`quantum/wildcard_arm_not_linear`, `quantum/linear_method_value`,
`quantum/borrowed_and_consumed_in_one_call`, `quantum/reading_borrows`.

### R50 — Can a struct or register be taken apart? → **a struct with one linear field can** (2026-12-19)

Moving the only linear field out leaves nothing to account for, so it consumes the struct.
With two, the checker would have to track each field of each binding. *Rejected for v1:*
partial moves, which can be added without breaking a program. Chapter 02 §Linearity rules.
Cases `quantum/struct_field_moves`, `quantum/struct_two_linear_fields`,
`quantum/register_element_not_consumed`.

### R51 — What may a gate's body do? → **a list of what is allowed** (2026-12-19)

Chapter 08 banned effects without saying how a call is known to have none. An ordinary
function is refused whatever it does, so that editing its body cannot break a gate in another
module. `adjoint` and `controlled` need the name of a gate, because a function type does not
say whether its function is one. Chapter 08 §User-defined gates. Cases `quantum/gate_*`,
`quantum/adjoint_*`, `quantum/controlled_*`.

### R52 — Are measurements repeatable? → **only after `quantum.seed`** (2026-12-19)

Random by default, so that a program cannot come to depend on one run. The generator belongs
to the task: a shared one would make outcomes depend on scheduling even with a seed. Chapters
08 §Execution and 10 §stdlib.quantum. Cases `quantum/seed_repeats`,
`quantum/teleportation_statistics`.

*Invalidates:* R46's list of modules, which gains `quantum`.

## Open questions

None. File the next one here as Q53.

## Relationship to the legacy implementation

Ymir was first implemented in Python. Where these chapters say "legacy", they mean that
implementation, whose defects several rules and conformance cases exist to rule out. It was
deleted before v0.1.0 and is in the git history.
