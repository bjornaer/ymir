// Package load finds every module a program is made of.
//
// Chapter 03: a file's module name is its path relative to the module root, so
// an import names a file and nothing has to be configured. `stdlib.*` is the
// exception, and comes from the toolchain itself.
package load

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/bjornaer/ymir/compiler/check"
	"github.com/bjornaer/ymir/compiler/diag"
	"github.com/bjornaer/ymir/compiler/parser"
	"github.com/bjornaer/ymir/stdlib"
)

// Load parses the file at path and everything it imports, directly or not.
//
// Modules come back in dependency order, each after everything it imports and
// the entry file last, which is the order to check and to initialize them in.
// Loading stops at the first file with a problem, and the diagnostics are that
// file's. err is for an entry file that cannot be read.
func Load(path string) (mods []*check.Source, errs *diag.List, err error) {
	return LoadWith(path, os.ReadFile)
}

// LoadWith is Load with something other than the disk to read from: `ymir lsp`
// checks files that have not been saved. read is given absolute paths.
func LoadWith(path string, read func(path string) ([]byte, error)) (mods []*check.Source, errs *diag.List, err error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, nil, err
	}
	src, err := read(abs)
	if err != nil {
		return nil, nil, err
	}
	m, errs := parse(Display(abs), string(src))
	if !errs.Empty() {
		return nil, errs, nil
	}
	l := &loader{readFile: read, done: map[string]bool{}}
	if l.root, errs = moduleRoot(m, abs); !errs.Empty() {
		return nil, errs, nil
	}
	if errs := l.visit(m); !errs.Empty() {
		return nil, errs, nil
	}
	return l.mods, diag.NewList(m.Path, m.Src), nil
}

type loader struct {
	root     string // the directory module names are relative to
	readFile func(path string) ([]byte, error)
	mods     []*check.Source
	done     map[string]bool
	stack    []string // the chain of imports being followed, for a cycle's message
}

func parse(name, src string) (*check.Source, *diag.List) {
	file, errs := parser.ParseFile(name, src)
	m := &check.Source{Path: name, Src: src, File: file}
	if file != nil && file.Module != nil {
		m.Name = file.Module.Name.String()
	}
	return m, errs
}

// visit loads m's imports and then appends m.
func (l *loader) visit(m *check.Source) *diag.List {
	l.stack = append(l.stack, m.Name)
	errs := diag.NewList(m.Path, m.Src)
	for _, imp := range m.File.Imports {
		name := imp.Path.String()
		if l.done[name] {
			continue
		}
		if i := index(l.stack, name); i >= 0 {
			errs.AddHint(imp.Path.Pos(),
				"import cycle: "+strings.Join(append(l.stack[i:len(l.stack):len(l.stack)], name), " imports "),
				"move what they share into a module both can import")
			return errs
		}
		found, problem := l.read(name)
		if problem != "" {
			errs.Add(imp.Path.Pos(), problem)
			return errs
		}
		dep, depErrs := parse(found.Path, found.Src)
		dep.Stdlib = found.Stdlib
		if !depErrs.Empty() {
			return depErrs
		}
		if dep.Name != name {
			depErrs.Add(dep.File.Module.Name.Pos(),
				"module "+dep.Name+" does not match its path: a file imported as "+name+" must declare module "+name)
			return depErrs
		}
		if depErrs := l.visit(dep); !depErrs.Empty() {
			return depErrs
		}
	}
	l.stack = l.stack[:len(l.stack)-1]
	l.done[m.Name] = true
	l.mods = append(l.mods, m)
	return errs
}

// read finds an imported module's source, or says why it cannot.
func (l *loader) read(name string) (m *check.Source, problem string) {
	if rest, ok := strings.CutPrefix(name, "stdlib."); ok {
		src, err := fs.ReadFile(stdlib.FS, strings.ReplaceAll(rest, ".", "/")+".ymr")
		if err != nil {
			return nil, "the standard library has no module " + name
		}
		return &check.Source{Path: strings.ReplaceAll(name, ".", "/") + ".ymr", Src: string(src), Stdlib: true}, ""
	}
	path := filepath.Join(l.root, filepath.FromSlash(strings.ReplaceAll(name, ".", "/"))+".ymr")
	src, err := l.readFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, "no module " + name + ": there is no file " + Display(path)
	case err != nil:
		return nil, "cannot read module " + name + ": " + err.Error()
	}
	return &check.Source{Path: Display(path), Src: string(src)}, ""
}

// moduleRoot works out the directory an entry file's module name is relative to
// (resolved questions R24 and R40): `util/text.ymr` declaring `module util.text`
// has its root beside `util`.
func moduleRoot(m *check.Source, abs string) (string, *diag.List) {
	errs := diag.NewList(m.Path, m.Src)
	stem := strings.TrimSuffix(abs, ".ymr")
	rel := strings.ReplaceAll(m.Name, ".", string(filepath.Separator))
	if root, ok := strings.CutSuffix(stem, string(filepath.Separator)+rel); ok {
		return root + string(filepath.Separator), errs
	}
	want := filepath.Base(stem)
	errs.AddHint(m.File.Module.Name.Pos(),
		"module "+m.Name+" does not match the file name: "+filepath.Base(abs)+" must declare module "+want,
		"a module's name is its path from the module root; rename the file or the module")
	return "", errs
}

// Display shortens a path for diagnostics: relative to the working directory
// when that is shorter.
func Display(path string) string {
	if cwd, err := os.Getwd(); err == nil {
		if rel, err := filepath.Rel(cwd, path); err == nil && len(rel) < len(path) {
			return rel
		}
	}
	return path
}

func index(xs []string, x string) int {
	for i, y := range xs {
		if x == y {
			return i
		}
	}
	return -1
}
