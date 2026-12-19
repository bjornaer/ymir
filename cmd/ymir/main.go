// Command ymir is the Ymir toolchain.
//
// There is exactly one execution engine by design, so there is no
// interpreter/compiler mode flag and there never will be. `run` parses, type-
// checks, compiles and executes in one path: nothing the checker rejects can
// reach the VM, which is what forecloses legacy's `func main()` running under
// one engine and silently doing nothing under the other.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"

	"github.com/bjornaer/ymir/compiler/ast"
	"github.com/bjornaer/ymir/compiler/bytecode"
	"github.com/bjornaer/ymir/compiler/check"
	"github.com/bjornaer/ymir/compiler/diag"
	"github.com/bjornaer/ymir/compiler/lexer"
	"github.com/bjornaer/ymir/compiler/load"
	"github.com/bjornaer/ymir/compiler/parser"
	"github.com/bjornaer/ymir/vm"
)

// version is the release this source is, or is working towards.
const version = "1.0.0"

const usage = `ymir - the Ymir toolchain

usage:
  ymir run <file.ymr> [arguments]        run a program
  ymir check [-q] <file.ymr>             type-check a file and what it imports
  ymir test [-v] [file or directory]...  run the tests of *_test.ymr files
  ymir fmt [-check] <file or directory>...
                                         rewrite files in the standard layout
  ymir build -S <file.ymr>               print the bytecode listing
  ymir parse [-tokens] [-q] <file.ymr>   print the syntax tree
  ymir lsp                               serve an editor over stdin and stdout
  ymir version

The language is defined in docs/spec/.
`

func main() { os.Exit(run()) }

func run() int {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		return 2
	}

	switch os.Args[1] {
	case "parse":
		return cmdParse(os.Args[2:])
	case "check":
		return cmdCheck(os.Args[2:])
	case "build":
		return cmdBuild(os.Args[2:])
	case "run":
		return cmdRun(os.Args[2:])
	case "test":
		return cmdTest(os.Args[2:])
	case "fmt":
		return cmdFmt(os.Args[2:])
	case "lsp":
		return cmdLSP(os.Args[2:])
	case "version":
		fmt.Println("ymir " + version)
		return 0
	case "-h", "--help", "help":
		fmt.Print(usage)
		return 0
	}

	fmt.Fprintf(os.Stderr, "ymir: unknown command %q\n\n%s", os.Args[1], usage)
	return 2
}

func cmdParse(args []string) int {
	fs := flag.NewFlagSet("parse", flag.ContinueOnError)
	showTokens := fs.Bool("tokens", false, "print the token stream instead of the tree")
	quiet := fs.Bool("q", false, "report errors only; print nothing on success")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprint(os.Stderr, "usage: ymir parse [-tokens] [-q] <file.ymr>\n")
		return 2
	}

	name, src, code := readSource(fs.Arg(0))
	if code != 0 {
		return code
	}

	if *showTokens {
		errs := diag.NewList(name, src)
		for _, t := range lexer.Tokens(name, src, errs) {
			fmt.Printf("%-16s %s\n", t.Pos, t)
		}
		return finish(errs)
	}

	file, errs := parser.ParseFile(name, src)
	if errs.Empty() && !*quiet {
		if err := ast.Fprint(os.Stdout, file); err != nil {
			fmt.Fprintf(os.Stderr, "ymir: %v\n", err)
			return 1
		}
	}
	return finish(errs)
}

// cmdCheck parses and type-checks a file. It prints nothing on success.
func cmdCheck(args []string) int {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	quiet := fs.Bool("q", false, "report errors only; print nothing on success")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fmt.Fprint(os.Stderr, "usage: ymir check [-q] <file.ymr>\n")
		return 2
	}

	mods, _, code := checkFile(fs.Arg(0))
	if code == 0 && !*quiet {
		fmt.Printf("%s: ok\n", mods[len(mods)-1].Path)
	}
	return code
}

// checkFile loads a file and all it imports, and type-checks them. A non-zero
// code means a stage failed and has been reported.
//
// The stages run in order and stop at the first that fails, because checking a
// broken tree or compiling an unchecked one produces confident nonsense.
func checkFile(path string) ([]*check.Source, *check.Info, int) {
	mods, errs, err := load.Load(path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ymir: %v\n", err)
		return nil, nil, 1
	}
	if !errs.Empty() {
		return nil, nil, finish(errs)
	}
	info, errs := check.Program(mods)
	return mods, info, finish(errs)
}

// compileFile is checkFile and then the bytecode compiler.
func compileFile(path string) (*bytecode.Program, int) {
	mods, info, code := checkFile(path)
	if code != 0 {
		return nil, code
	}
	prog, errs := bytecode.CompileProgram(mods, info)
	return prog, finish(errs)
}

// cmdBuild compiles a file and prints its bytecode listing.
func cmdBuild(args []string) int {
	fs := flag.NewFlagSet("build", flag.ContinueOnError)
	listing := fs.Bool("S", false, "print the bytecode listing (required: Ymir programs run from source)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 || !*listing {
		fmt.Fprint(os.Stderr, "usage: ymir build -S <file.ymr>\n")
		return 2
	}

	prog, code := compileFile(fs.Arg(0))
	if code != 0 {
		return code
	}
	if err := prog.Disassemble(os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "ymir: %v\n", err)
		return 1
	}
	return 0
}

// cmdRun type-checks, compiles and executes a file.
func cmdRun(args []string) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() < 1 {
		fmt.Fprint(os.Stderr, "usage: ymir run <file.ymr> [arguments]\n")
		return 2
	}

	prog, code := compileFile(fs.Arg(0))
	if code != 0 {
		return code
	}

	code, _ = runProgram(prog, fs.Args()[1:])
	return code
}

// runProgram executes a program, reports how it failed if it did, and returns
// the status to exit with. exited is true when os.exit chose it.
func runProgram(prog *bytecode.Program, args []string) (code int, exited bool) {
	machine := vm.New(prog, os.Stdout)
	machine.Args = args
	result, err := machine.Run()
	if err != nil {
		var exit *vm.Exit
		if errors.As(err, &exit) {
			return exit.Code, true
		}
		var p *vm.Panic
		if errors.As(err, &p) {
			p.Report(os.Stderr)
			return 2, false
		}
		fmt.Fprintf(os.Stderr, "ymir: %v\n", err)
		return 1, false
	}

	// Resolved question R9: `func main() -> ?error` returning non-nil writes
	// str(err) to stderr and exits 1.
	if !result.IsNil() {
		fmt.Fprintf(os.Stderr, "%s\n", result.Display())
		return 1, false
	}
	return 0, false
}

// readSource reads a file and shortens its path for diagnostics. The returned
// code is non-zero when reading failed and the caller should return it.
func readSource(path string) (name, src string, code int) {
	b, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ymir: %v\n", err)
		return "", "", 1
	}
	return load.Display(path), string(b), 0
}

// finish renders diagnostics and picks the exit code.
//
// A non-zero exit on failure is normative (spec 06 §panic). The legacy CLI
// caught every exception and exited 0, which made its CI incapable of failing.
func finish(errs *diag.List) int {
	if errs.Empty() {
		return 0
	}
	errs.Sort()
	fmt.Fprint(os.Stderr, errs.Render())
	fmt.Fprintf(os.Stderr, "\n%d %s\n", errs.Len(), plural(errs.Len(), "error"))
	return 1
}

func plural(n int, noun string) string {
	if n == 1 {
		return noun
	}
	return noun + "s"
}
