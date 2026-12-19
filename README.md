# Ymir
<p align="center">
  <img src="assets/ymir_logo.png" alt="Ymir Logo"/>
</p>

Ymir is a statically typed language with algebraic data types, errors as values, and
Go-style tasks and channels that cannot share mutable state. It is one binary with
no dependencies.

Its **linearly typed quantum fragment** makes copying a qubit, losing one, or using it after
measurement a compile error, and runs on a built-in simulator.

## Install

On macOS or Linux:

```bash
curl -fsSL https://raw.githubusercontent.com/bjornaer/ymir/main/install.sh | sh
```

It checks the download and puts `ymir` in `~/.local/bin`. Or with Homebrew, which asks you
to trust a tap that is not its own:

```bash
brew tap bjornaer/ymir
brew trust --formula bjornaer/ymir/ymir
brew install ymir
```

On Windows, unpack
`ymir_windows_amd64.tar.gz` from the [latest release](https://github.com/bjornaer/ymir/releases/latest).
With Go: `go install github.com/bjornaer/ymir/cmd/ymir@latest`.

For VS Code, download `ymir-vscode.vsix` from the same release and run
`code --install-extension ymir-vscode.vsix`. For Vim and Neovim, see
[`editor-support/vim`](editor-support/vim/). Any other editor can use the language server,
`ymir lsp`.

## A look at it

```ymr
module hello

import stdlib.strings

enum Shape {
    Circle(float),
    Rect(float, float),
}

# Leaving a variant out is a compile error.
func area(s: Shape) -> float {
    match s {
        Circle(r)  => return 3.14159 * r * r,
        Rect(w, h) => return w * h,
    }
}

# A failure is a value in the signature. `try` passes it on; ignoring it is a
# compile error.
func parse_size(text: string) -> (float, float, ?strings.ParseError) {
    sides := strings.split(text, "x")
    w := try strings.parse_float(sides[0])
    h := try strings.parse_float(sides[1])
    return w, h, nil
}

func main() -> ?strings.ParseError {
    w, h := try parse_size("3x4")
    areas := make_chan[float]()
    for s in [Circle(1.0), Rect(w, h)] {
        spawn measure_area(s, areas)
    }
    print(<-areas + <-areas)
    return nil
}

func measure_area(s: Shape, out: chan[float]) {
    out <- area(s)
}
```

```console
$ ymir run hello.ymr
15.14159
```

And the quantum part:

```ymr
module bell

import stdlib.quantum

func main() {
    a := qubit()
    b := qubit()
    quantum.h(a)
    quantum.cnot(a, b)                    # now entangled: both will read the same
    print(measure(a) == measure(b))       # true
}
```

Use `a` again after that, or leave out `measure(b)`, and it does not compile.

- [`examples/tour.ymr`](examples/tour.ymr) shows most of the language in one file.
- [`examples/tally/`](examples/tally/) is a small command-line program in several files,
  with tests.
- [Teleportation](conformance/cases/quantum/teleportation_statistics.ymr), with its statistics
  checked over 4000 shots.

## Commands

| | |
|---|---|
| `ymir run file.ymr [arguments]` | run a program |
| `ymir check file.ymr` | type-check a file and what it imports |
| `ymir test [path]` | run the `test_*` functions of `*_test.ymr` files |
| `ymir fmt path` | rewrite files in the standard layout; `-check` only lists them |
| `ymir build -S file.ymr` | print the bytecode |
| `ymir lsp` | serve an editor: errors as you type, and go-to-definition |

The [standard library](docs/spec/10-stdlib.md) covers math, strings, files and stdin,
arguments and environment, time, testing, and quantum gates. There are no user-defined generics, HTTP, or package
manager in this version.

## More

- [`docs/spec/`](docs/spec/) defines the language. Where the implementation disagrees, the
  implementation is wrong.
- [`conformance/`](conformance/) is that definition as executable cases.
- [`PLAN.md`](PLAN.md) has the status and what comes next.
- [`CONTRIBUTING.md`](CONTRIBUTING.md)

Ymir began as a Python implementation, which this one replaced. It remains in the git
history before `v0.1.0`.

## License

[MIT](LICENSE)
