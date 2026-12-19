# 10 — Standard Library

## Scope

The standard library is part of the toolchain: `import stdlib.name` needs nothing installed
and never reads the module root (chapter 03 §Imports). It holds what a command-line program
needs and cannot write for itself. HTTP, dates and generic collections are not in v1; the
last needs generics (R33).

It follows the language's own rules. A failure the caller should handle is an error value; a
call that is wrong however the world behaves, like a slice out of range, is a panic.

Every function below is exported. Their declarations are in `/stdlib/*.ymr`, which is the
reference for signatures; this chapter is the reference for behaviour.

## `stdlib.math`

Constants `PI` and `E`. All on `float`, following IEEE 754, so a domain error yields NaN
rather than a panic:

`sqrt` `exp` `log` `log2` `log10` `sin` `cos` `tan` `asin` `acos` `atan` `atan2(y, x)`
`floor` `ceil` `round` `abs` `min(a, b)` `max(a, b)`

`log` is the natural logarithm. Angles are in radians. `round` takes a half away from zero.
`min` and `max` are NaN if either argument is.

On `int`: `iabs` `imin(a, b)` `imax(a, b)`. `iabs` of the smallest `int` overflows, which is
a panic as everywhere else (R5).

## `stdlib.strings`

Positions and lengths are in bytes, as `len(s)` and `s[i]` are.

| Function | Result |
|---|---|
| `split(s, sep)` | the pieces between each `sep`; an empty `sep` splits between characters |
| `fields(s)` | the words, separated by any run of whitespace |
| `join(parts, sep)` | one string |
| `sorted(xs)` | a new array in ascending byte order |
| `trim(s)` `upper(s)` `lower(s)` | a new string |
| `replace(s, old, with)` | every `old` replaced |
| `repeat(s, count)` | panics if `count` is negative |
| `index(s, part) -> ?int` | where `part` first occurs, or `nil` |
| `contains` `starts_with` `ends_with` | `bool` |
| `slice(s, start, end)` | the bytes from `start` up to but not including `end` |
| `from_chars(cs)` | the reverse of the builtin `chars`; panics on a value that is not a Unicode scalar |
| `format_float(x, decimals)` | exactly that many digits after the point |
| `parse_int(s) -> (int, ?ParseError)` | decimal with an optional sign |
| `parse_float(s) -> (float, ?ParseError)` | whatever `str` writes for a float, or an int |

`slice` panics when the range is out of bounds, and when either end falls inside a
character, since a string **MUST** be valid UTF-8 (chapter 02 §string).

```ymr
enum ParseError { Invalid(string), OutOfRange(string) }
```

The payload is the text. Surrounding whitespace is not accepted; `trim` it first.

## `stdlib.io`

```ymr
enum IOError { NotFound(string), Denied(string), NotText(string), Other(string) }
```

The payload is the path, or `"stdin"`; for `Other` it is the system's message. `NotText` is
input that is not valid UTF-8.

| Function | Behaviour |
|---|---|
| `read_file(path) -> (string, ?IOError)` | the whole file |
| `write_file(path, text) -> ?IOError` | creates the file or replaces what it holds |
| `append_file(path, text) -> ?IOError` | creates the file if it does not exist |
| `read_line() -> (?string, ?IOError)` | the next line of stdin without its line ending; `nil` at the end |
| `read_all() -> (string, ?IOError)` | the rest of stdin |
| `write(text)` `write_error(text)` | to stdout and stderr, adding no newline |

A last line with no newline after it is still a line.

## `stdlib.os`

| Function | Behaviour |
|---|---|
| `args() -> array[string]` | what followed the file in `ymir run file.ymr ...` |
| `env(name) -> ?string` | an environment variable, or `nil` when it is not set |
| `exit(status)` | ends the program at once, whichever task calls it |

`exit` panics unless the status is 0 to 255. Systems keep only the low byte, so `exit(256)`
would otherwise report success.

## `stdlib.quantum`

The built-in gates (chapter 08). Each is a `gate`, so `adjoint` and `controlled` apply.

| Gate | Effect |
|---|---|
| `h(q)` | Hadamard |
| `x(q)` `y(q)` `z(q)` | the Pauli gates |
| `s(q)` `t(q)` | a phase of `i`, and of `e^(iπ/4)`, on \|1⟩ |
| `rx(q, theta)` `ry(q, theta)` `rz(q, theta)` | `e^(-iθP/2)` for the axis's Pauli gate `P`; `theta` in radians |
| `cnot(c, t)` `cz(c, t)` | `x` and `z` on `t` where `c` is \|1⟩ |
| `toffoli(a, b, t)` | `x` on `t` where `a` and `b` are both \|1⟩ |
| `swap(a, b)` | exchanges the two states |

Rotating by NaN or an infinity is a panic.

`seed(n)`, a function, makes the calling task's later measurements repeatable. The same seed
gives the same outcomes on one version of Ymir, and not necessarily on the next.

## `stdlib.testing`

`check(ok, what)` panics, naming `what`, unless `ok` is true.

`ymir test` runs the tests of every file whose name ends in `_test.ymr`. A test is a function
whose name starts with `test_`, with one of the two forms `main` may have (R9). Each **MUST**
run as a program of its own, starting from freshly initialized module-level variables. A test
fails if it panics, returns an error, deadlocks, or calls `os.exit`, whatever the status.
`ymir test` exits non-zero if a test fails, or if there is nothing to run.

```ymr
module stack_test

import stdlib.testing
import stack

func test_pop_empty() {
    testing.check(stack.empty().pop() == nil, "nothing to pop")
}
```

A test file is a module like any other, so it sees only what another module exports.

## `stdlib.time`

Every time is a `float` in seconds.

| Function | Behaviour |
|---|---|
| `now()` | since 1970-01-01 UTC |
| `clock()` | since the program started; never goes back, so use it to measure |
| `sleep(seconds)` | blocks this task; returns at once for zero or less |
| `after(seconds) -> chan[bool]` | receives `true` once, then: a timeout for `select` |
