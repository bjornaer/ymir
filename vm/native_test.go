package vm

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bjornaer/ymir/compiler/bytecode"
	"github.com/bjornaer/ymir/compiler/check"
	"github.com/bjornaer/ymir/compiler/load"
	"github.com/bjornaer/ymir/stdlib"
)

// TestNativesMatchTheStdlib compiles every standard library module and requires
// the functions it leaves to the VM to be exactly the ones the VM has. A missing
// one would otherwise fail only when a program called it.
func TestNativesMatchTheStdlib(t *testing.T) {
	entries, err := stdlib.FS.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	src := "module all\n\n"
	for _, e := range entries {
		src += "import stdlib." + strings.TrimSuffix(e.Name(), ".ymr") + "\n"
	}
	path := filepath.Join(t.TempDir(), "all.ymr")
	if err := os.WriteFile(path, []byte(src+"\nfunc main() {\n    print(1)\n}\n"), 0o666); err != nil {
		t.Fatal(err)
	}
	mods, errs, err := load.Load(path)
	if err != nil || !errs.Empty() {
		t.Fatalf("load: %v\n%s", err, errs.Render())
	}
	info, errs := check.Program(mods)
	if !errs.Empty() {
		t.Fatalf("check:\n%s", errs.Render())
	}
	prog, errs := bytecode.CompileProgram(mods, info)
	if !errs.Empty() {
		t.Fatalf("compile:\n%s", errs.Render())
	}
	used := map[string]bool{}
	for _, name := range prog.Natives {
		used[name] = true
		if natives[name] == nil {
			t.Errorf("%s is declared native, and the VM has no such function", name)
		}
	}
	for name := range natives {
		if !used[name] {
			t.Errorf("the VM has %s, which no module declares", name)
		}
	}
}
