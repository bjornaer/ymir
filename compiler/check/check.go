// Package check is Ymir's type checker.
//
// It takes a parsed *ast.File and answers whether the program obeys chapters
// 02 through 06 of docs/spec, reporting through compiler/diag. Semantic types
// come from compiler/types; this package resolves the syntax to them.
//
// Nothing is written back onto the AST. Resolved types and resolved names live
// in Info, a side table keyed by node pointer, so the tree stays a faithful
// record of the source — which is what lets `ymir fmt` and the language server
// reuse it later without a second parser.
//
// Phase 2 is being built one rule at a time; PLAN.md §5 tracks which milestone
// added what.
package check

import (
	"github.com/bjornaer/ymir/compiler/ast"
	"github.com/bjornaer/ymir/compiler/diag"
	"github.com/bjornaer/ymir/compiler/token"
	"github.com/bjornaer/ymir/compiler/types"
)

// ObjKind classifies what a name denotes.
type ObjKind int

const (
	// Var is a `var` binding, a `:=` binding, a parameter, a loop variable, or
	// a pattern binding.
	Var ObjKind = iota
	// Const is a `const` declaration. Immutable, and its value is known at
	// compile time.
	Const
	// Func is a function or method declaration.
	Func
	// TypeName is a struct, enum, or predeclared type name.
	TypeName
	// Module is an import: the name bound by `import a.b` or `... as m`.
	Module
	// Builtin is a predeclared function.
	Builtin
	// EnumVariant is an enum variant named without its enum. Chapter 02
	// §Enums allows that where it is unambiguous.
	EnumVariant
)

func (k ObjKind) String() string {
	switch k {
	case Var:
		return "variable"
	case Const:
		return "constant"
	case Func:
		return "function"
	case TypeName:
		return "type"
	case Module:
		return "module"
	case Builtin:
		return "builtin"
	case EnumVariant:
		return "enum variant"
	}
	return "object"
}

// An Object is a declared name.
//
// Two Objects are the same declaration only when they are the same pointer,
// which is also how nominal type identity works (types.Named). The checker
// allocates exactly one per declaration.
type Object struct {
	Kind ObjKind
	Name string
	Type types.Type
	Pos  token.Position // where it was declared; the zero value for predeclared names

	// Mutable is false for a const, for a non-`mut` parameter, and for a
	// non-`mut` receiver. Plain locals and module-level `var`s are always
	// mutable in v1 (resolved question R6).
	Mutable bool

	// Borrowed marks a `mut` parameter or receiver. The caller still owns the
	// value, so rule L1 does not require the callee to consume it — and the
	// callee must not (rule L3: `mut` borrows for the call's duration).
	Borrowed bool

	// Exported records `export`. `var` cannot be exported: there are no
	// mutable globals across module boundaries (chapter 03 §Exports).
	Exported bool

	// narrows is the binding this one shadows inside a branch that narrowed it
	// (rule N6). Both name one variable; see Origin.
	narrows *Object

	// members is an imported module's scope, for a Module object, and path is
	// the module's full name.
	members *Scope
	path    string
}

// Origin returns the declared binding o stands for. Narrowing gives a branch a
// shadow object with the narrowed type, so anything that asks "is this the same
// variable" has to ask it of the origin.
func (o *Object) Origin() *Object {
	for o != nil && o.narrows != nil {
		o = o.narrows
	}
	return o
}

// ModulePath is the full name of the module a Module object names.
func (o *Object) ModulePath() string { return o.path }

// Info is the checker's output: everything it learned, keyed by the node it
// learned it about.
type Info struct {
	// Types is the type of every expression the checker visited. An expression
	// it could not type maps to types.Invalid rather than being absent, so a
	// missing key means "never visited", not "failed".
	Types map[ast.Expr]types.Type

	// Defs maps an identifier at its declaration to the object it declares.
	Defs map[*ast.Ident]*Object

	// Uses maps an identifier at a use site to the object it resolves to. An
	// identifier is in exactly one of Defs and Uses, never both.
	Uses map[*ast.Ident]*Object

	// Constants is the folded value of every `const`: an int64, float64,
	// complex128, bool or string. A constant needs no storage at runtime;
	// the compiler emits its value wherever it is named.
	Constants map[*Object]any

	// Links is where the declaration is of each name that Uses does not resolve:
	// types in type position, fields, methods and variants. Only `ymir lsp`
	// reads it.
	Links map[*ast.Ident]token.Position
}

func newInfo() *Info {
	return &Info{
		Types:     map[ast.Expr]types.Type{},
		Defs:      map[*ast.Ident]*Object{},
		Uses:      map[*ast.Ident]*Object{},
		Constants: map[*Object]any{},
		Links:     map[*ast.Ident]token.Position{},
	}
}

// TypeOf returns the type recorded for e, or types.Invalid when the checker
// never reached it.
func (i *Info) TypeOf(e ast.Expr) types.Type {
	if t, ok := i.Types[e]; ok {
		return t
	}
	return types.Invalid
}

// ObjectOf returns the object an identifier declares or refers to, or nil.
func (i *Info) ObjectOf(id *ast.Ident) *Object {
	if o, ok := i.Defs[id]; ok {
		return o
	}
	return i.Uses[id]
}

// A Source is one source file of a program.
type Source struct {
	Name string // as declared, `util.text`
	Path string // for diagnostics
	Src  string
	File *ast.File

	Stdlib bool // from the toolchain, not from the module root
}

// program is what the modules of one program share. Objects and declarations
// are unique pointers, so one table serves them all.
type program struct {
	info *Info

	// modules holds the scope of every module checked so far, by name.
	modules map[string]*Scope

	// funcs finds a declared function's body from its object (spawn.go).
	funcs map[*Object]*ast.FuncDecl

	// varOrder numbers the module-level `var`s in initialization order.
	varOrder map[*Object]int

	// sigs holds each function's resolved signature, computed once in the
	// declaration pass. The body pass reads it rather than resolving the
	// annotations again, which would report every bad one twice.
	sigs map[*ast.FuncDecl]*types.Func

	// constVals holds the folded value of every `const` whose initializer is a
	// constant expression, so a later constant expression naming it can fold
	// too (chapter 04 §Constant expressions).
	constVals map[*Object]constVal

	// methods holds each named type's method set. Methods are not virtual, so
	// a flat table per type is the whole mechanism (chapter 02 §Structs).
	methods map[*types.Named]map[string]*method

	// declAt is where each *types.Field and *types.Variant is declared.
	declAt map[any]token.Position
}

// checker holds the state of checking one module.
type checker struct {
	*program
	errs *diag.List

	// module is the declaring module's name, stamped onto every types.Named so
	// two enums sharing a short name still sort and print distinguishably.
	module string

	// loopDepth is how many loop bodies enclose the statement being checked.
	// `break` and `continue` are legal only inside one, and there are no
	// labels in v1 (chapter 05 §break and continue).
	loopDepth int

	// curResults is the declared result list of the function whose body is
	// being checked, saved and restored around a function literal.
	curResults []types.Type

	// imported is true for every module but the program's entry file.
	imported bool

	// curVarOrder is the varOrder of the `var` whose initializer is being
	// checked, or -1 outside one. Together they enforce R29: an initializer may
	// name only `var`s declared above it.
	curVarOrder int

	// recvs holds each method's receiver type, like sigs.
	recvs map[*ast.FuncDecl]types.Type

	// folds memoizes constant folding per expression node. Folding reports
	// overflow and division by zero, so running it twice on the same node
	// would report them twice.
	folds map[ast.Expr]foldResult

	// consumed tracks linear bindings that have been used, and where. Branches
	// snapshot and restore it; scope exit reads it (rules L1-L6, chapter 02).
	consumed linearState

	// borrowing makes the next expression typed a borrow, not a move (linear.go).
	borrowing bool

	// declaredInCurrentLoop marks bindings introduced inside the loop body
	// being checked, which L6 permits that body to consume.
	declaredInCurrentLoop map[*Object]bool

	// loopScope encloses the body of the innermost loop, and loopEntry is the
	// linear state it is entered with. A break or a continue is checked against
	// both.
	loopScope *Scope
	loopEntry linearState

	// read records which bindings had their value read, and errBindings the
	// ones holding an error position. Together they implement chapter 06's
	// rule that binding an error and never reading it is a compile error.
	read        map[*Object]bool
	errBindings []*Object

	// narrowedFrom maps a shadow binding introduced by narrowing (rule N6) back
	// to the real one, so an assignment can end the narrowing and be checked
	// against the declared ?T.
	narrowedFrom map[*Object]*Object

	// spawns and chanElems are checked once every body and type is resolved:
	// what a spawned call reaches is a property of the whole module, and a
	// channel's element type may name a struct declared below it (spawn.go).
	spawns    []*ast.SpawnStmt
	chanElems []chanElem

	// variants indexes this module's enum variants by their bare name, so
	// `Circle(1.0)` resolves without writing `Shape.Circle(1.0)`. A name
	// carried by two enums is ambiguous and must be qualified.
	variants map[string][]*Object
}

// Check type-checks a file that imports nothing.
//
// name and src must be the ones passed to parser.ParseFile, because diagnostics
// quote the source to build their excerpt.
//
// The file MUST be free of syntax errors. The parser recovers by inserting
// synthetic nodes — a `_`-named VarDecl, a `_`-named NamedType, ast.BadExpr and
// ast.BadStmt — and checking those produces confident nonsense. Callers run the
// parser first and stop if it reported anything.
func Check(file *ast.File, name, src string) (*Info, *diag.List) {
	return Program([]*Source{{Path: name, Src: src, File: file}})
}

// Program type-checks a whole program: its modules in dependency order, the
// entry file last, as compiler/load returns them.
//
// It stops after the first module with errors and returns that module's, since
// everything importing it would only report their consequences.
func Program(mods []*Source) (*Info, *diag.List) {
	p := &program{
		info:      newInfo(),
		modules:   map[string]*Scope{},
		funcs:     map[*Object]*ast.FuncDecl{},
		varOrder:  map[*Object]int{},
		sigs:      map[*ast.FuncDecl]*types.Func{},
		constVals: map[*Object]constVal{},
		methods:   map[*types.Named]map[string]*method{},
		declAt:    map[any]token.Position{},
	}
	var errs *diag.List
	for i, m := range mods {
		c := &checker{
			program:      p,
			errs:         diag.NewList(m.Path, m.Src),
			imported:     i < len(mods)-1,
			recvs:        map[*ast.FuncDecl]types.Type{},
			variants:     map[string][]*Object{},
			narrowedFrom: map[*Object]*Object{},
			read:         map[*Object]bool{},
			consumed:     linearState{},

			declaredInCurrentLoop: map[*Object]bool{},
			folds:                 map[ast.Expr]foldResult{},
		}
		c.checkFile(m.File)
		c.reportUnreadErrors()
		c.errs.Sort()
		if errs = c.errs; !errs.Empty() {
			break
		}
	}
	return p.info, errs
}

// errorf reports a diagnostic at pos.
func (c *checker) errorf(pos token.Position, format string, args ...any) {
	c.errs.Addf(pos, format, args...)
}

// hint reports a diagnostic with a suggested fix. The hint is the fix, never a
// restatement of the message.
func (c *checker) hint(pos token.Position, msg, hint string) {
	c.errs.AddHint(pos, msg, hint)
}
