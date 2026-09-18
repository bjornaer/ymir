package parser_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bjornaer/ymir/compiler/parser"
)

// TestConformanceCasesParse is the Phase 1 exit criterion: every conformance
// case must parse, or report a syntax error with an accurate position.
//
// Cases assert semantic rules the checker and VM will enforce later, so nearly
// all of them must be syntactically valid. A failure here means either the
// parser is wrong or a case uses syntax the spec does not define.
//
// The exception is a `compile-error` case whose rule *is* lexical or syntactic
// (a float literal `1.`, a file with no module declaration, a positional struct
// literal). Such a case may fail to parse, but only for the reason it asserts:
// every `compile-error` text must appear in the parser's diagnostics, so a case
// that is unparseable by accident still fails here.
func TestConformanceCasesParse(t *testing.T) {
	root := filepath.Join("..", "..", "conformance", "cases")
	if _, err := os.Stat(root); err != nil {
		t.Skipf("conformance cases not found: %v", err)
	}

	var files []string
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() && strings.HasSuffix(path, ".ymr") {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walking %s: %v", root, err)
	}
	if len(files) == 0 {
		t.Fatalf("no conformance cases found under %s", root)
	}

	for _, path := range files {
		name, _ := filepath.Rel(root, path)
		t.Run(name, func(t *testing.T) {
			src, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("reading: %v", err)
			}
			_, errs := parser.ParseFile(name, string(src))
			if errs.Empty() {
				return
			}
			wants, isCompileError := compileErrorTexts(string(src))
			if !isCompileError || len(wants) == 0 {
				t.Fatalf("case does not parse:\n%s", errs.Render())
			}
			all := errs.Render()
			for _, w := range wants {
				if !strings.Contains(all, w) {
					t.Errorf("case does not parse, and not for the reason it asserts (%q):\n%s", w, all)
				}
			}
		})
	}
}

// compileErrorTexts returns the `#@ compile-error` block of a case header, and
// whether the directive is present at all.
func compileErrorTexts(src string) ([]string, bool) {
	var texts []string
	found, inBlock := false, false
	for _, raw := range strings.Split(src, "\n") {
		line := strings.TrimSpace(raw)
		if !strings.HasPrefix(line, "#@") {
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			break
		}
		rest := strings.TrimSpace(strings.TrimPrefix(line, "#@"))
		if strings.HasPrefix(rest, "|") {
			if inBlock {
				texts = append(texts, strings.TrimPrefix(rest[1:], " "))
			}
			continue
		}
		inBlock = rest == "compile-error"
		found = found || inBlock
	}
	return texts, found
}
