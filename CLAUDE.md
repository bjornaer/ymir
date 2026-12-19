# Ymir — working notes for Claude

## Read these first

1. **[`PLAN.md`](PLAN.md)** — current phase, what's blocking, session log. Start here.
2. **[`docs/spec/`](docs/spec/)** — the normative language definition. Chapter 00 has
   the locked decisions and the open questions.
3. **[`conformance/README.md`](conformance/README.md)** — how the spec is tested.

For deep compiler work, use the `ymir-compiler` agent (`.claude/agents/`).

## What this project is

A statically typed language, implemented in Go, with ADTs,
**error sets** (errors as values, `-> (T, ?(IOError | ParseError))`, propagated with
`try`), **nullable types** (`?T`, general), Go-style concurrency, and a **linearly typed quantum fragment** where
no-cloning and use-after-measurement are compile errors. Execution is a bytecode VM
shipped as one static binary.

It replaced a Python implementation, deleted before v0.1.0. "Legacy" in the spec and in
comments means that one; `git show 39bb651:ymir-legacy-py/README.md` lists its defects.

## Standing rules

1. **The spec is normative.** If an implementation disagrees with `docs/spec/`, the
   implementation is the bug. Changing the spec is a deliberate, separate commit that
   states what it invalidates.
2. **No feature without a conformance case.** Adding behavior means adding a case in
   `conformance/cases/`. A rule with no case is not a rule.
3. **Never weaken a conformance case to make code pass.** Fix the code, or change the
   spec and say so.
4. **One execution engine.** Never add a second backend or a "fast path" fallback. The
   legacy implementation's worst bug — `func main()` running under one engine and
   silently doing nothing under the other — came from exactly this.
5. **No silent failure.** Every error path exits non-zero. No bare `except`/`recover`
   that swallows an error. Legacy's CLI always exited 0, which made its CI incapable
   of failing.

## Things that look wrong but are intentional

- `_ = qubit()`, `q = qubit()` and a `_` arm over a linear value are compile errors
  (R49): each would lose a qubit. Same for moving one qubit out of a register (R50).
- A `gate` body may not call an ordinary function, even a pure one (R51). Editing that
  function must not be able to break a gate in another module.
- `reset` and `discard` run the same instruction. Nothing can observe the difference.

## Commands

```bash
# build the toolchain
go build -o bin/ymir ./cmd/ymir

# test, vet, format — all three must be clean before committing
go test ./... -count=1
go vet ./...
gofmt -l ./cmd ./compiler ./vm ./stdlib     # must print nothing

# parse a file: prints the syntax tree, or diagnostics and exit 1
./bin/ymir parse examples/tour.ymr
./bin/ymir parse -tokens f.ymr     # token stream instead
./bin/ymir parse -q f.ymr          # errors only, nothing on success

# every conformance case must parse (the Phase 1 gate, also a Go test)
go test ./compiler/parser -run TestConformanceCasesParse

# conformance case format check (no implementation needed)
python3 conformance/run.py --ymir "true" --timeout 5

# full conformance run
python3 conformance/run.py --ymir "./bin/ymir run"

# the CI gate: only the ids in conformance/expected_failures.txt may fail, and
# a listed case that passes must be deleted from the file
python3 conformance/run.py --ymir "./bin/ymir run" --expect-failures conformance/expected_failures.txt

# the Ymir sources: layout, tests, and the two example programs
./bin/ymir fmt -check examples stdlib
./bin/ymir test examples
```

## Conventions

- Go code: standard `gofmt`, no exceptions. Package layout per `PLAN.md` §3.
- Compiler errors carry file, line, column, and a source excerpt. This is a hard
  requirement from Phase 1, not a polish item.
- Commit messages state what changed in the *language*, not just in the code. A commit
  that changes observable behavior names the conformance cases it affects.
- Update `PLAN.md`'s *Session log* and *Current phase* when you do meaningful work.
