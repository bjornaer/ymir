package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"

	"github.com/bjornaer/ymir/compiler/ast"
	"github.com/bjornaer/ymir/compiler/bytecode"
	"github.com/bjornaer/ymir/compiler/check"
	"github.com/bjornaer/ymir/compiler/diag"
	"github.com/bjornaer/ymir/compiler/load"
	"github.com/bjornaer/ymir/compiler/types"
)

// cmdTest runs every `func test_*` of the *_test.ymr files it is given or finds.
//
// Each test is a process of its own (the same command with -only), so one that
// deadlocks, loops in a task it left behind or changes a module-level var cannot
// touch the next.
func cmdTest(args []string) int {
	flags := flag.NewFlagSet("test", flag.ContinueOnError)
	verbose := flags.Bool("v", false, "name the tests that pass, and show what they print")
	only := flags.String("only", "", "run just the test with this `name`, from one file, in this process")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	args = flags.Args()
	if *only != "" {
		if len(args) != 1 {
			fmt.Fprint(os.Stderr, "usage: ymir test -only <name> <file.ymr>\n")
			return 2
		}
		return runTest(args[0], *only)
	}
	if len(args) == 0 {
		args = []string{"."}
	}
	paths, code := sources(args, "_test.ymr")
	if code != 0 {
		return code
	}
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "ymir: %v\n", err)
		return 1
	}
	passed, failed, broken := 0, 0, 0
	for _, path := range paths {
		_, tests, code := compileTests(path)
		if code != 0 {
			broken++
			continue
		}
		for _, test := range tests {
			out, err := exec.Command(self, "test", "-only", test, path).CombinedOutput()
			if err == nil {
				passed++
				if !*verbose {
					continue
				}
				fmt.Printf("ok    %s %s\n", load.Display(path), test)
			} else {
				failed++
				fmt.Printf("FAIL  %s %s\n", load.Display(path), test)
			}
			os.Stdout.Write(out)
		}
	}
	fmt.Printf("%d passed, %d failed", passed, failed)
	if broken > 0 {
		fmt.Printf(", %d %s could not be run", broken, plural(broken, "file"))
	}
	fmt.Println()
	if failed > 0 || broken > 0 {
		return 1
	}
	return 0
}

// runTest runs one test as its program's main.
func runTest(path, name string) int {
	prog, tests, code := compileTests(path)
	if code != 0 {
		return code
	}
	if !slices.Contains(tests, name) {
		fmt.Fprintf(os.Stderr, "ymir: %s has no test %s\n", load.Display(path), name)
		return 1
	}
	prog.Main = slices.IndexFunc(prog.Funcs, func(f *bytecode.Function) bool { return f.Name == name })
	prog.MainReturnsError = prog.Funcs[prog.Main].Results > 0
	code, exited := runProgram(prog, nil)
	if exited {
		// Even with status 0: whatever the test had left to check was skipped.
		fmt.Fprintf(os.Stderr, "os.exit(%d) ended the test\n", code)
		return 1
	}
	return code
}

// compileTests compiles a test file and names its tests, in source order.
func compileTests(path string) (prog *bytecode.Program, tests []string, code int) {
	mods, info, code := checkFile(path)
	if code != 0 {
		return nil, nil, code
	}
	entry := mods[len(mods)-1]
	errs := diag.NewList(entry.Path, entry.Src)
	for _, d := range entry.File.Decls {
		f, ok := d.(*ast.FuncDecl)
		if !ok || f.Recv != nil || !strings.HasPrefix(f.Name.Name, "test_") {
			continue
		}
		if !isTest(info, f) {
			errs.AddHint(f.Name.Pos(), f.Name.Name+" cannot be run as a test",
				"a test takes no parameters and returns nothing or an error: `func test_x()` or `func test_x() -> ?error`")
		}
		tests = append(tests, f.Name.Name)
	}
	if errs.Empty() && len(tests) == 0 {
		errs.AddHint(entry.File.Pos(), "this file has no tests", "a test is a function whose name starts with test_")
	}
	if code := finish(errs); code != 0 {
		return nil, nil, code
	}
	prog, errs = bytecode.CompileProgram(mods, info)
	return prog, tests, finish(errs)
}

// isTest reports whether f has one of the two forms main may have (R9).
func isTest(info *check.Info, f *ast.FuncDecl) bool {
	sig, ok := info.ObjectOf(f.Name).Type.(*types.Func)
	if !ok || len(sig.Params) > 0 || len(sig.Results) > 1 {
		return false
	}
	if len(sig.Results) == 0 {
		return true
	}
	n, ok := sig.Results[0].(*types.Nullable)
	return ok && types.IsErrorSet(n.Elem)
}
