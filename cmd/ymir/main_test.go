package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestMain lets the test binary stand in for ymir, which also covers `ymir
// test` starting itself again for each test.
func TestMain(m *testing.M) {
	if os.Getenv("YMIR_TEST_AS_CLI") != "" {
		os.Exit(run())
	}
	os.Exit(m.Run())
}

func ymir(t *testing.T, dir string, args ...string) (out string, code int) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, args...)
	cmd.Dir = dir
	// Under -race every process would otherwise sleep a second before exiting.
	cmd.Env = append(os.Environ(), "YMIR_TEST_AS_CLI=1", "GORACE=atexit_sleep_ms=0")
	b, _ := cmd.CombinedOutput()
	return string(b), cmd.ProcessState.ExitCode()
}

func write(t *testing.T, dir, name, src string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o666); err != nil {
		t.Fatal(err)
	}
}

func TestTestCommand(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if out, code := ymir(t, dir, "test"); code == 0 {
		t.Errorf("nothing to run exits 0:\n%s", out)
	}

	write(t, dir, "good_test.ymr", `module good_test

var n: int = 0

func test_first() {
    n = n + 1
    print("quiet")
    if n != 1 { panic("shared") }
}

func test_second() -> ?error {
    n = n + 1
    if n != 1 { return Error("shared") }
    return nil
}
`)
	if out, code := ymir(t, dir, "test"); code != 0 || out != "2 passed, 0 failed\n" {
		t.Errorf("exit %d:\n%s", code, out)
	}

	write(t, dir, "bad_test.ymr", `module bad_test

import stdlib.os

func test_panics() { panic("boom") }
func test_returns() -> ?error { return Error("returned") }
func test_exits() { os.exit(0) }
func test_deadlocks() {
    ch := make_chan[int]()
    print(<-ch)
}
`)
	out, code := ymir(t, dir, "test", "bad_test.ymr", "good_test.ymr")
	if code != 1 || !strings.HasSuffix(out, "2 passed, 4 failed\n") {
		t.Errorf("exit %d:\n%s", code, out)
	}
	for _, want := range []string{"boom", "returned", "os.exit(0)", "deadlock"} {
		if !strings.Contains(out, want) {
			t.Errorf("output does not mention %q:\n%s", want, out)
		}
	}

	for name, src := range map[string]string{
		"a parameter":    "func test_x(n: int) {}",
		"a result":       "func test_x() -> int { return 1 }",
		"no test":        "func helper() {}",
		"a type error":   "func test_x() { print(y) }",
		"a syntax error": "func test_x( {}",
	} {
		write(t, dir, "bad_test.ymr", "module bad_test\n\n"+src+"\n")
		if out, code := ymir(t, dir, "test"); code != 1 || !strings.Contains(out, "bad_test.ymr:3:") && name != "no test" {
			t.Errorf("%s: exit %d:\n%s", name, code, out)
		}
	}
}

func TestFmtCommand(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	const messy, tidy = "module a\nfunc main( ){ }\n", "module a\nfunc main() {}\n"
	write(t, dir, "a.ymr", messy)
	read := func() string {
		b, err := os.ReadFile(filepath.Join(dir, "a.ymr"))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if out, code := ymir(t, dir, "fmt", "-check", "."); code != 1 || out != "a.ymr\n" || read() != messy {
		t.Errorf("-check: exit %d:\n%s", code, out)
	}
	if out, code := ymir(t, dir, "fmt", "."); code != 0 || out != "a.ymr\n" || read() != tidy {
		t.Errorf("exit %d:\n%s", code, out)
	}
	if out, code := ymir(t, dir, "fmt", "-check", "."); code != 0 || out != "" {
		t.Errorf("-check when tidy: exit %d:\n%s", code, out)
	}
	write(t, dir, "a.ymr", "module a\nfunc main( {\n")
	if out, code := ymir(t, dir, "fmt", "a.ymr"); code != 1 || !strings.Contains(out, "a.ymr:2:") || read() != "module a\nfunc main( {\n" {
		t.Errorf("syntax error: exit %d:\n%s", code, out)
	}
}
