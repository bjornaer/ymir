package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/textproto"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestLSP holds a session with the server as an editor would.
func TestLSP(t *testing.T) {
	t.Parallel()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const lib = "module lib\n\nexport struct Point { x: int, }\n\nexport func (p: Point) twice() -> int {\n    return p.x * 2\n}\n"
	write(t, dir, "lib.ymr", lib)
	const mainSrc = `module main

import lib
import stdlib.math

enum Shape { Dot, Line(int), }

func size(s: Shape) -> int {
    match s {
        Dot => return 0,
        Line(n) => return n,
    }
}

func main() {
    p := lib.Point{x: 1}
    /**/print("é𝄞", p.x, p.twice(), size(Shape.Dot), math.PI)
}
`
	src := strings.Replace(mainSrc, "/**/", "", 1)
	write(t, dir, "main.ymr", "module main\n") // the editor's text must win

	cmd := exec.Command(bin, "lsp")
	stdin, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	in := textproto.NewReader(bufio.NewReader(stdout))

	send := func(id int, method string, params any) {
		m := map[string]any{"jsonrpc": "2.0", "method": method, "params": params}
		if id > 0 {
			m["id"] = id
		}
		b, _ := json.Marshal(m)
		fmt.Fprintf(stdin, "Content-Length: %d\r\n\r\n%s", len(b), b)
	}
	receive := func() map[string]any {
		t.Helper()
		h, err := in.ReadMIMEHeader()
		if err != nil {
			t.Fatal(err)
		}
		n, _ := strconv.Atoi(h.Get("Content-Length"))
		b := make([]byte, n)
		if _, err := io.ReadFull(in.R, b); err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	// published reads one publishDiagnostics for each of n files and renders
	// them as "file line:start-end message".
	published := func(n int) string {
		t.Helper()
		var all []string
		for range n {
			p := receive()["params"].(map[string]any)
			for _, d := range p["diagnostics"].([]any) {
				d := d.(map[string]any)
				all = append(all, at(p["uri"].(string), d["range"])+" "+d["message"].(string))
			}
		}
		return strings.Join(all, "; ")
	}

	send(1, "initialize", map[string]any{})
	if caps := receive()["result"].(map[string]any)["capabilities"].(map[string]any); caps["definitionProvider"] != true {
		t.Errorf("capabilities: %v", caps)
	}
	send(0, "initialized", map[string]any{})

	mainURI, libURI := uriOf(filepath.Join(dir, "main.ymr")), uriOf(filepath.Join(dir, "lib.ymr"))
	doc := func(uri, text string) map[string]any {
		return map[string]any{
			"textDocument":   map[string]any{"uri": uri, "text": text},
			"contentChanges": []any{map[string]any{"text": text}},
		}
	}
	send(0, "textDocument/didOpen", doc(mainURI, src))
	if got := published(1); got != "" {
		t.Errorf("a correct file has diagnostics: %s", got)
	}

	// Definitions. Each want names the place by what is written there.
	for _, c := range []struct{ name, want string }{
		{"size(Shape.Dot)", "main.ymr 7:5-9"},
		{"Shape.Dot", "main.ymr 5:5-10"},
		{"Shape)", "main.ymr 5:5-10"},
		{"Dot)", "main.ymr 5:13-16"},
		{"Line(n)", "main.ymr 5:18-22"},
		{"n,\n", "main.ymr 10:13-14"},
		{"p.x", "main.ymr 15:4-5"},
		{"x, p.", "lib.ymr 2:22-23"},
		{"x: 1", "lib.ymr 2:22-23"},
		{"Point{", "lib.ymr 2:14-19"},
		{"twice", "lib.ymr 4:23-28"},
		{"lib\n", "lib.ymr 0:7-10"},
		{"lib.Point", "lib.ymr 0:7-10"},
		{"PI", ""}, // in the binary, not in a file
		{"print", ""},
		{"1}", ""},
	} {
		before := src[:strings.Index(src, c.name)]
		line := strings.Count(before, "\n")
		col := utf16Len(before[strings.LastIndex(before, "\n")+1:])
		send(2, "textDocument/definition", map[string]any{
			"textDocument": map[string]any{"uri": mainURI},
			"position":     lspPosition{line, col},
		})
		got := ""
		if r, ok := receive()["result"].(map[string]any); ok {
			got = at(r["uri"].(string), r["range"])
		}
		if got != c.want {
			t.Errorf("definition of %q: got %q, want %q", c.name, got, c.want)
		}
	}

	// Columns are in UTF-16 units: é is one and 𝄞 is two.
	send(0, "textDocument/didChange", doc(mainURI, strings.Replace(src, "p.x,", "q.x,", 1)))
	if got := published(1); got != "main.ymr 16:17-18 undefined: q" {
		t.Errorf("got %q", got)
	}
	send(0, "textDocument/didChange", doc(mainURI, src))
	if got := published(1); got != "" {
		t.Errorf("mended, and still %q", got)
	}

	// Breaking an import shows in the import, and closing it unsaved mends it.
	send(0, "textDocument/didOpen", doc(libURI, strings.Replace(lib, "p.x", "p.y", 1)))
	if got := published(2); got != "lib.ymr 5:13-14 Point has no field or method y" {
		t.Errorf("got %q", got)
	}
	send(0, "textDocument/didClose", doc(libURI, ""))
	if got := published(2); got != "" {
		t.Errorf("closed, and still %q", got)
	}

	send(3, "textDocument/hover", map[string]any{})
	if receive()["error"] == nil {
		t.Error("an unknown request was not refused")
	}
	send(4, "shutdown", nil)
	if m := receive(); m["error"] != nil {
		t.Errorf("shutdown: %v", m)
	}
	send(0, "exit", nil)
	if err := cmd.Wait(); err != nil {
		t.Errorf("exit: %v", err)
	}
}

// at renders a location as "file line:start-end".
func at(uri string, r any) string {
	pos := func(end string) (line, col float64) {
		p := r.(map[string]any)[end].(map[string]any)
		return p["line"].(float64), p["character"].(float64)
	}
	line, start := pos("start")
	_, end := pos("end")
	return fmt.Sprintf("%s %v:%v-%v", uri[strings.LastIndex(uri, "/")+1:], line, start, end)
}
