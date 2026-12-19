package bytecode

import (
	"github.com/bjornaer/ymir/compiler/ast"
	"github.com/bjornaer/ymir/compiler/check"
	"github.com/bjornaer/ymir/compiler/diag"
	"github.com/bjornaer/ymir/compiler/token"
	"github.com/bjornaer/ymir/compiler/types"
)

// Compiling a checked syntax tree.
//
// The input MUST have passed compiler/check. This pass does not re-derive
// types, it reads them out of check.Info — that is the whole reason Phase 2 kept
// them in a side table keyed by node instead of throwing them away. A construct
// the checker rejected can never reach here, so anything this pass cannot
// compile is a gap in the compiler rather than a program error, and it says so.

// Compile turns a checked file into a program.
//
// Diagnostics are returned rather than panicked, so a construct that is not yet
// implemented reports its position and exits non-zero. Silence would be the
// legacy failure mode all over again.
func Compile(file *ast.File, info *check.Info, name, src string) (*Program, *diag.List) {
	return CompileProgram([]*check.Source{{Path: name, Src: src, File: file}}, info)
}

// CompileProgram is Compile for every module of a program, in the order
// check.Program took them. Its diagnostics are those of the first module with any.
func CompileProgram(mods []*check.Source, info *check.Info) (*Program, *diag.List) {
	entry := mods[len(mods)-1]
	c := &compiler{
		info:      info,
		program:   &Program{File: entry.Path, Main: -1},
		funcIdx:   map[*check.Object]int{},
		globals:   map[*check.Object]int32{},
		variants:  map[variantKey]int32{},
		structs:   map[*types.Named]*Struct{},
		literals:  map[string]int32{},
		methodIdx: map[methodKey]int{},
		muts:      map[int][]bool{},
		fnOf:      map[*ast.FuncDecl]int{},
		gates:     map[gateKey]int{},
	}
	// Every function of every module needs an index before any body is compiled.
	for _, m := range mods {
		c.enter(m)
		c.declare(m.File, m != entry)
		if !c.errs.Empty() {
			return c.program, c.errs
		}
	}
	for _, m := range mods {
		c.enter(m)
		c.bodies(m.File)
		c.errs.Sort()
		if !c.errs.Empty() {
			break
		}
	}
	return c.program, c.errs
}

func (c *compiler) enter(m *check.Source) {
	c.file, c.native, c.errs = m.Path, m.Stdlib, diag.NewList(m.Path, m.Src)
}

// isNative recognizes a standard library function the VM provides, whose body
// is written `panic("native")`. Anywhere else that is an ordinary panic.
func isNative(d *ast.FuncDecl) bool {
	if len(d.Body.Stmts) != 1 {
		return false
	}
	s, _ := d.Body.Stmts[0].(*ast.ExprStmt)
	if s == nil {
		return false
	}
	call, _ := s.X.(*ast.CallExpr)
	if call == nil || len(call.Args) != 1 {
		return false
	}
	fun, _ := call.Fun.(*ast.Ident)
	lit, _ := call.Args[0].(*ast.BasicLit)
	return fun != nil && fun.Name == "panic" && lit != nil && lit.Value == "native"
}

type compiler struct {
	info    *check.Info
	file    string // the module being compiled
	native  bool   // it may hold functions the VM provides
	errs    *diag.List
	program *Program

	funcIdx map[*check.Object]int   // function -> index into Program.Funcs
	globals map[*check.Object]int32 // module-level var -> global slot

	variants  map[variantKey]int32     // interned into Program.Variants
	structs   map[*types.Named]*Struct // runtime descriptions of struct types
	literals  map[string]int32         // interned into Program.Literals
	methodIdx map[methodKey]int        // method -> index into Program.Funcs
	muts      map[int][]bool           // function index -> which params are `mut`, receiver first
	fnOf      map[*ast.FuncDecl]int    // every declared function or method -> its index
	gates     map[gateKey]int          // adjoint and controlled gates (quantum.go)

	fn     *Function // the function being compiled
	locals []local   // its locals, innermost last
	scopes []int     // the number of locals at each open block's start
	slots  int       // the high-water mark of locals, for Function.Slots
	obj    map[*check.Object]int32
	loops  []*loop // open loops, for `break` and `continue`

	// results is the current function's result types, which `try` needs to
	// return the zero value of every non-error result.
	results []types.Type

	// Closures (funcs.go). boxed is every binding of the current top-level
	// declaration that some closure captures; upvals maps the bindings the
	// closure being compiled captures to its cell indices; lits numbers
	// literals.
	boxed  map[*check.Object]bool
	upvals map[*check.Object]int32
	lits   int
}

// A local is one slot in the current frame.
type local struct {
	name string
	obj  *check.Object
	slot int32
}

// declare gives every function and module-level var of a module its index. A
// call may name a function declared later (chapter 03 §Scope), so this precedes
// compiling any body. Functions of an imported module are qualified in traces.
func (c *compiler) declare(file *ast.File, imported bool) {
	prefix := ""
	if imported {
		prefix = file.Module.Name.String() + "."
	}
	for _, d := range file.Decls {
		switch x := d.(type) {
		case *ast.FuncDecl:
			idx := len(c.program.Funcs)
			name := x.Name.Name
			params := x.Params
			if x.Recv != nil {
				// A method is a function whose first parameter is the
				// receiver, reached through its receiver's type rather than
				// through module scope.
				recv := c.recvType(x)
				if recv == nil {
					c.errs.Addf(x.Recv.Pos(), "internal: a receiver the checker did not resolve")
					continue
				}
				c.methodIdx[methodKey{recv, name}] = idx
				name = recv.Name + "." + name
				params = append([]*ast.Param{x.Recv}, params...)
			} else {
				c.funcIdx[c.info.ObjectOf(x.Name)] = idx
			}
			muts := make([]bool, len(params))
			for i, p := range params {
				muts[i] = p.Mut
			}
			c.muts[idx] = muts
			c.fnOf[x] = idx
			c.program.Funcs = append(c.program.Funcs, &Function{
				Name:    prefix + name,
				File:    c.file,
				Arity:   len(params),
				Results: len(x.Results),
			})
		case *ast.VarDecl:
			c.globals[c.info.ObjectOf(x.Name)] = int32(len(c.program.Globals))
			c.program.Globals = append(c.program.Globals, x.Name.Name)
		}
	}

}

func (c *compiler) bodies(file *ast.File) {
	c.initFunction(file)

	for _, d := range file.Decls {
		x, isFunc := d.(*ast.FuncDecl)
		if !isFunc {
			continue
		}
		idx, ok := c.fnOf[x]
		if !ok {
			continue
		}
		c.function(x, idx)
		if x.Recv == nil && x.Name.Name == "main" { // the checker allows only one
			c.program.Main = idx
			c.program.MainReturnsError = c.program.Funcs[idx].Results > 0
		}
	}
}

// initFunction compiles the module-level `var` initializers into a synthetic
// function the VM runs before main.
//
// Without this a global silently holds the zero Value, which is a Nil whose
// numeric payload happens to be 0 — so `total = total + 10` produces 10 and the
// program looks correct while the initializer was never run. Case
// scope/module_var_mutation passed that way until this was added, which is
// exactly the kind of accident the conformance suite exists to catch.
//
// Initializers run in declaration order. Whether a global may depend on one
// declared later is open question Q15; today it reads the zero value.
func (c *compiler) initFunction(file *ast.File) {
	// Every global, including one with no initializer: it holds its type's
	// zero value, which for an int is 0 and for a struct is an object a field
	// write can land in — not the VM's empty Value.
	var inits []*ast.VarDecl
	for _, d := range file.Decls {
		if x, ok := d.(*ast.VarDecl); ok {
			inits = append(inits, x)
		}
	}
	if len(inits) == 0 {
		return
	}

	fn := &Function{Name: "<init>", File: c.file}
	c.program.Inits = append(c.program.Inits, len(c.program.Funcs))
	c.program.Funcs = append(c.program.Funcs, fn)

	saved := c.fn
	c.fn = fn
	c.locals = c.locals[:0]
	c.scopes = c.scopes[:0]
	c.obj = map[*check.Object]int32{}
	c.markBoxed(file)

	// Every global starts at its type's zero value, before any initializer
	// runs. Without this a global naming one declared below it read the VM's
	// empty Value, so `var a: int = later` printed `nil` — not a legal int.
	// Whatever Q15 decides about ordering, that Nil is wrong.
	for _, x := range inits {
		o := c.info.ObjectOf(x.Name)
		if o == nil {
			c.errs.Addf(x.Name.Pos(), "internal: %s declared without a type", x.Name.Name)
			continue
		}
		c.zero(o.Type, x.Name.Pos())
		c.emit(OpSetGlobal, c.globals[c.info.ObjectOf(x.Name)], x.Name.Pos())
	}

	for _, x := range inits {
		if x.Value == nil {
			continue // already at its zero value
		}
		c.initialValue(x)
		c.emit(OpSetGlobal, c.globals[c.info.ObjectOf(x.Name)], x.Name.Pos())
	}
	c.emit(OpReturn, 0, file.Pos())
	c.fn = saved
}

// function compiles one function body into its already-allocated Function.
func (c *compiler) function(d *ast.FuncDecl, idx int) {
	c.fn = c.program.Funcs[idx]
	c.locals, c.scopes, c.loops = nil, nil, nil
	c.slots = 0
	c.obj = map[*check.Object]int32{}
	c.upvals = nil
	c.markBoxed(d.Body)
	c.results = nil
	if o := c.info.ObjectOf(d.Name); o != nil {
		if sig, ok := o.Type.(*types.Func); ok {
			c.results = sig.Results
		}
	}

	// Parameters occupy the first slots, in order, after the receiver.
	params := d.Params
	if d.Recv != nil {
		params = append([]*ast.Param{d.Recv}, params...)
	}
	c.markRefs(params)
	for _, p := range params {
		c.addLocal(p.Name.Name, c.info.ObjectOf(p.Name))
	}
	c.boxParams(params, d.Name.Pos())

	if c.native && isNative(d) {
		c.emit(OpNative, int32(len(c.program.Natives)), d.Name.Pos())
		c.program.Natives = append(c.program.Natives, c.fn.Name)
		c.emit(OpReturn, int32(len(d.Results)), d.Name.Pos())
		c.fn.Slots = c.slots
		return
	}
	c.block(d.Body)

	// Every function ends in a return. The checker has already proved that a
	// function with results returns on every path (chapter 05), so this is
	// reached only by one with none — where falling off the end is the return.
	c.emit(OpReturn, 0, d.Body.Rbrace)
	c.fn.Slots = c.slots
}

// ---------------------------------------------------------------------------
// Scopes and locals

func (c *compiler) beginScope() { c.scopes = append(c.scopes, len(c.locals)) }

// endScope drops the block's locals and pops their slots off the stack.
func (c *compiler) endScope(at token.Position) {
	n := c.scopes[len(c.scopes)-1]
	c.scopes = c.scopes[:len(c.scopes)-1]
	for len(c.locals) > n {
		c.emit(OpPop, 0, at)
		c.locals = c.locals[:len(c.locals)-1]
	}
}

// declareLocal gives a name the next slot. Shadowing is legal in a nested scope
// (chapter 03 §Variables), and works because lookup scans from the innermost.
//
// The value is on top of the stack. A binding some closure captures is boxed
// first, so its slot holds a cell (funcs.go).
func (c *compiler) declareLocal(id *ast.Ident) int32 {
	o := c.info.ObjectOf(id)
	if o != nil && c.boxed[o] {
		c.emit(OpBox, 0, id.Pos())
	}
	return c.addLocal(id.Name, o)
}

// addLocal gives the next slot to a name, or to a hidden temporary when name
// is "" — a match scrutinee, which no source name can reach.
func (c *compiler) addLocal(name string, o *check.Object) int32 {
	slot := int32(len(c.locals))
	l := local{name: name, slot: slot}
	if o != nil {
		l.obj = o
		c.obj[o] = slot
	}
	c.locals = append(c.locals, l)
	if len(c.locals) > c.slots {
		c.slots = len(c.locals)
	}
	return slot
}

// resolveLocal finds the slot a name refers to, innermost first.
func (c *compiler) resolveLocal(id *ast.Ident) (int32, bool) {
	// The object identity is authoritative: two locals may share a name across
	// scopes, and the checker already worked out which one this use means.
	if o := c.info.ObjectOf(id).Origin(); o != nil {
		if slot, ok := c.obj[o]; ok {
			return slot, true
		}
	}
	for i := len(c.locals) - 1; i >= 0; i-- {
		if c.locals[i].name == id.Name {
			return c.locals[i].slot, true
		}
	}
	return 0, false
}

// ---------------------------------------------------------------------------
// Emitting

func (c *compiler) emit(op Op, a int32, pos token.Position) int {
	return c.fn.Chunk.Emit(op, a, int32(pos.Line))
}

func (c *compiler) constant(k Const, pos token.Position) {
	c.emit(OpConst, c.fn.Chunk.AddConst(k), pos)
}

// unsupported reports a construct the compiler does not handle yet.
//
// It is a diagnostic, not a panic and not silence: a program using it exits
// non-zero saying exactly what is missing and where.
func (c *compiler) unsupported(pos token.Position, what string) {
	c.errs.AddHint(pos,
		what+" is not implemented yet",
		"the type checker accepts it; the bytecode compiler has not caught up. See PLAN.md")
}

// recvType returns the struct or enum a method is declared on.
func (c *compiler) recvType(d *ast.FuncDecl) *types.Named {
	o := c.info.ObjectOf(d.Recv.Name)
	if o == nil {
		return nil
	}
	n, _ := o.Type.(*types.Named)
	return n
}

// typeOf reads an expression's type out of the checker's side table.
func (c *compiler) typeOf(e ast.Expr) types.Type { return c.info.TypeOf(e) }
