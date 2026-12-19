package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/bjornaer/ymir/compiler/ast"
	"github.com/bjornaer/ymir/compiler/check"
	"github.com/bjornaer/ymir/compiler/diag"
	"github.com/bjornaer/ymir/compiler/load"
	"github.com/bjornaer/ymir/compiler/token"
)

// cmdLSP is a Language Server Protocol server: diagnostics and go-to-definition.
// It runs the same loader and checker as `ymir check`, so an editor can never
// disagree with the compiler.
func cmdLSP(args []string) int {
	if len(args) > 0 {
		fmt.Fprint(os.Stderr, "usage: ymir lsp\n")
		return 2
	}
	s := &server{
		in:        bufio.NewReader(os.Stdin),
		out:       os.Stdout,
		open:      map[string]document{},
		published: map[string]bool{},
	}
	if err := s.serve(); err != nil {
		fmt.Fprintf(os.Stderr, "ymir lsp: %v\n", err)
		return 1
	}
	return 0
}

type server struct {
	in  *bufio.Reader
	out io.Writer

	open      map[string]document // by absolute path
	published map[string]bool     // the URIs that show diagnostics now
}

// A document is a file as the editor has it, saved or not.
type document struct{ uri, text string }

type message struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

type lspPosition struct {
	Line      int `json:"line"`
	Character int `json:"character"` // in UTF-16 units
}

type lspRange struct {
	Start lspPosition `json:"start"`
	End   lspPosition `json:"end"`
}

type lspLocation struct {
	URI   string   `json:"uri"`
	Range lspRange `json:"range"`
}

type lspDiagnostic struct {
	Range    lspRange `json:"range"`
	Severity int      `json:"severity"`
	Source   string   `json:"source"`
	Message  string   `json:"message"`
}

func (s *server) serve() error {
	shutdown := false
	for {
		n, err := s.contentLength()
		if err != nil {
			return err // including EOF: an editor says `exit` first
		}
		body := make([]byte, n)
		if _, err := io.ReadFull(s.in, body); err != nil {
			return err
		}
		var m message
		if err := json.Unmarshal(body, &m); err != nil {
			return err
		}
		if m.Method == "exit" {
			if !shutdown {
				return fmt.Errorf("exit without shutdown")
			}
			return nil
		}
		shutdown = shutdown || m.Method == "shutdown"

		result, known, err := s.handle(m)
		if err == nil && m.ID != nil {
			reply := map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": result}
			if !known {
				delete(reply, "result")
				reply["error"] = map[string]any{"code": -32601, "message": "no method " + m.Method}
			}
			err = s.send(reply)
		}
		if err != nil {
			return err
		}
	}
}

// contentLength reads a message's header.
//
// By hand, because net/textproto imports net, which links cgo on Linux, and that
// turns off the Go runtime's deadlock detection for every `ymir run` (R39).
func (s *server) contentLength() (int, error) {
	n := -1
	for {
		line, err := s.in.ReadString('\n')
		if err != nil {
			return 0, err
		}
		if line = strings.TrimSpace(line); line == "" {
			break
		}
		if name, value, _ := strings.Cut(line, ":"); strings.EqualFold(name, "Content-Length") {
			if n, err = strconv.Atoi(strings.TrimSpace(value)); err != nil {
				return 0, err
			}
		}
	}
	if n < 0 {
		return 0, fmt.Errorf("a message has no Content-Length")
	}
	return n, nil
}

func (s *server) send(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(s.out, "Content-Length: %d\r\n\r\n%s", len(b), b)
	return err
}

// handle answers one message. known is false for a method this server lacks.
func (s *server) handle(m message) (result any, known bool, err error) {
	var p struct {
		TextDocument struct {
			URI  string `json:"uri"`
			Text string `json:"text"`
		} `json:"textDocument"`
		ContentChanges []struct {
			Text string `json:"text"`
		} `json:"contentChanges"`
		Position lspPosition `json:"position"`
	}
	if strings.HasPrefix(m.Method, "textDocument/") {
		if err := json.Unmarshal(m.Params, &p); err != nil {
			return nil, true, err
		}
	}
	path, isFile := pathOf(p.TextDocument.URI)

	switch m.Method {
	case "initialize":
		return map[string]any{
			"capabilities": map[string]any{
				"textDocumentSync":   1, // the whole text on every change
				"definitionProvider": true,
			},
			"serverInfo": map[string]any{"name": "ymir", "version": version},
		}, true, nil

	case "shutdown":
		return nil, true, nil

	case "textDocument/didOpen":
		if isFile {
			s.open[path] = document{p.TextDocument.URI, p.TextDocument.Text}
		}
		return nil, true, s.publish()

	case "textDocument/didChange":
		if n := len(p.ContentChanges); isFile && n > 0 {
			s.open[path] = document{p.TextDocument.URI, p.ContentChanges[n-1].Text}
		}
		return nil, true, s.publish()

	case "textDocument/didClose":
		delete(s.open, path)
		return nil, true, s.publish()

	case "textDocument/definition":
		if at := s.definition(path, p.Position); isFile && at != nil {
			return at, true, nil
		}
		return nil, true, nil
	}
	return nil, false, nil
}

// read is what the loader reads through, so that it sees unsaved text.
func (s *server) read(path string) ([]byte, error) {
	if d, ok := s.open[path]; ok {
		return []byte(d.text), nil
	}
	return os.ReadFile(path)
}

// publish checks every open file and sends what each file now has wrong.
//
// ponytail: all of them on every keystroke, since a change to one can break or
// mend any that imports it. Track who imports whom if a project gets slow.
func (s *server) publish() error {
	found := map[string][]lspDiagnostic{}
	for _, d := range s.open {
		found[d.uri] = []lspDiagnostic{}
	}
	for uri := range s.published {
		found[uri] = []lspDiagnostic{} // clears it
	}
	seen := map[string]bool{}
	for path := range s.open {
		mods, errs, err := load.LoadWith(path, s.read)
		if err != nil {
			return err
		}
		if errs.Empty() {
			_, errs = check.Program(mods)
		}
		for _, e := range errs.All() {
			if key := e.Error(); !seen[key] { // two open files can import a broken third
				seen[key] = true
				at := s.location(e.Pos)
				found[at.URI] = append(found[at.URI], lspDiagnostic{at.Range, 1, "ymir", text(e)})
			}
		}
	}
	s.published = map[string]bool{}
	for uri, ds := range found {
		if len(ds) > 0 {
			s.published[uri] = true
		}
		if err := s.send(map[string]any{
			"jsonrpc": "2.0",
			"method":  "textDocument/publishDiagnostics",
			"params":  map[string]any{"uri": uri, "diagnostics": ds},
		}); err != nil {
			return err
		}
	}
	return nil
}

func text(e *diag.Error) string {
	if e.Hint == "" {
		return e.Msg
	}
	return e.Msg + "\nhint: " + e.Hint
}

// definition finds where the name at a position is declared, or returns nil. A
// declaration in the standard library has no file to open.
func (s *server) definition(path string, at lspPosition) *lspLocation {
	mods, errs, err := load.LoadWith(path, s.read)
	if err != nil || !errs.Empty() {
		return nil
	}
	info, _ := check.Program(mods) // as far as it got is still useful
	entry := mods[len(mods)-1]

	offset := offsetOf(entry.Src, at)
	var decl token.Position
	ast.Inspect(entry.File, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.ImportDecl:
			if x.Path.Pos().Offset <= offset && offset <= x.Path.End().Offset {
				decl = moduleAt(mods, x.Path.String())
			}
		case *ast.Ident:
			if offset < x.Pos().Offset || offset > x.End().Offset {
				break
			}
			o := info.ObjectOf(x).Origin()
			switch link, ok := info.Links[x]; {
			case ok:
				decl = link
			case o != nil && o.Kind == check.Module:
				decl = moduleAt(mods, o.ModulePath())
			case o != nil:
				decl = o.Pos
			}
		}
		return true
	})
	if !decl.IsValid() {
		return nil
	}
	for _, m := range mods {
		if m.Stdlib && m.Path == decl.File {
			return nil
		}
	}
	loc := s.location(decl)
	return &loc
}

func moduleAt(mods []*check.Source, name string) token.Position {
	for _, m := range mods {
		if m.Name == name {
			return m.File.Module.Name.Pos()
		}
	}
	return token.Position{}
}

// location converts a compiler position to the protocol's, covering the word
// that starts there, or one character.
func (s *server) location(p token.Position) lspLocation {
	path, err := filepath.Abs(p.File)
	if err != nil {
		path = p.File
	}
	loc := lspLocation{URI: uriOf(path)}
	if d, ok := s.open[path]; ok {
		loc.URI = d.uri // spelled as the editor spells it
	}
	src, err := s.read(path)
	lines := strings.Split(string(src), "\n")
	if err != nil || !p.IsValid() || p.Line > len(lines) {
		return loc
	}
	line := lines[p.Line-1]
	start := min(p.Column-1, len(line))
	end := start
	for end < len(line) && isWord(line[end]) {
		end++
	}
	if end == start {
		_, size := utf8.DecodeRuneInString(line[start:])
		end += size
	}
	loc.Range = lspRange{
		lspPosition{p.Line - 1, utf16Len(line[:start])},
		lspPosition{p.Line - 1, utf16Len(line[:end])},
	}
	return loc
}

func isWord(b byte) bool {
	return b == '_' || '0' <= b && b <= '9' || 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z'
}

func utf16Len(s string) int { return len(utf16.Encode([]rune(s))) }

// offsetOf converts the protocol's position to a byte offset.
func offsetOf(src string, at lspPosition) int {
	offset := 0
	for range at.Line {
		i := strings.IndexByte(src[offset:], '\n')
		if i < 0 {
			return len(src)
		}
		offset += i + 1
	}
	units := 0
	for i, r := range src[offset:] {
		if units >= at.Character || r == '\n' {
			return offset + i
		}
		units += utf16.RuneLen(r)
	}
	return len(src)
}

// pathOf and uriOf convert between file URIs and paths. On Windows a URI's path
// is /c:/dir, which is the path with a slash before it.
func pathOf(uri string) (path string, ok bool) {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "file" {
		return "", false
	}
	p := u.Path
	if len(p) > 2 && p[2] == ':' {
		p = p[1:]
	}
	return filepath.Clean(filepath.FromSlash(p)), true
}

func uriOf(path string) string {
	p := filepath.ToSlash(path)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return (&url.URL{Scheme: "file", Path: p}).String()
}
