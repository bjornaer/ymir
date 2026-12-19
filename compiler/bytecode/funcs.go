package bytecode

import (
	"strconv"

	"github.com/bjornaer/ymir/compiler/ast"
	"github.com/bjornaer/ymir/compiler/check"
	"github.com/bjornaer/ymir/compiler/token"
	"github.com/bjornaer/ymir/compiler/types"
)

// Function values and closures. Chapter 03 §Functions as values, and closures:
// a function literal "captures its enclosing scope by reference".
//
// The scheme is boxing, decided per binding at compile time:
//
//   - Before a function is compiled, every function literal in it is scanned
//     for the bindings it uses but does not declare. Those bindings are
//     *boxed*: their slot holds a cell (OpBox) instead of the value, and every
//     read and write in the declaring function goes through the cell.
//   - A closure value carries the cells of the bindings it captures, in a fixed
//     order (Function.Upvals), and reads and writes them with OpGetUpval and
//     OpSetUpval. A closure nested in a closure captures through its parent:
//     the parent hands down its own cell.
//
// A cell outlives the frame that declared it, which is what lets
// `counter()`'s count survive its return, and both sides share one cell, which
// is what makes an assignment after the closure was created visible through
// it. A binding no closure captures is never boxed and costs nothing.
//
// A captured struct is a place like any other binding: the cell holds the
// struct object, and a write through the closure overwrites it in place.

// captures returns the bindings a function literal uses without declaring,
// in first-use order. A binding used by a literal nested inside it counts: the
// outer literal must capture it to hand it down.
func (c *compiler) captures(lit *ast.FuncLit) []*check.Object {
	declared := map[*check.Object]bool{}
	for _, p := range lit.Params {
		if o := c.info.ObjectOf(p.Name); o != nil {
			declared[o] = true
		}
	}
	ast.Inspect(lit.Body, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok {
			if o := c.info.Defs[id]; o != nil {
				declared[o] = true
			}
		}
		return true
	})
	// Params of nested literals are declarations too, and Inspect reaches
	// them only as identifiers in Defs, which the pass above already covers.

	var out []*check.Object
	seen := map[*check.Object]bool{}
	ast.Inspect(lit.Body, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		if !ok {
			return true
		}
		o := c.info.Uses[id].Origin()
		if o == nil || o.Kind != check.Var || declared[o] || seen[o] {
			return true
		}
		if _, global := c.globals[o]; global {
			return true
		}
		seen[o] = true
		out = append(out, o)
		return true
	})
	return out
}

// markBoxed records every binding any literal in body captures.
func (c *compiler) markBoxed(body ast.Node) {
	c.boxed = map[*check.Object]bool{}
	if body == nil {
		return
	}
	ast.Inspect(body, func(n ast.Node) bool {
		if lit, ok := n.(*ast.FuncLit); ok {
			for _, o := range c.captures(lit) {
				c.boxed[o] = true
			}
		}
		return true
	})
}

// boxParams boxes the parameters a closure captures. A parameter is already
// in its slot when the function starts, so it is boxed in place.
func (c *compiler) boxParams(params []*ast.Param, pos token.Position) {
	for _, p := range params {
		o := c.info.ObjectOf(p.Name)
		if o == nil || !c.boxed[o] || c.isRef(p) {
			continue
		}
		slot := c.obj[o]
		c.emit(OpGetLocal, slot, pos)
		c.emit(OpBox, 0, pos)
		c.emit(OpSetLocal, slot, pos)
	}
}

// ---------------------------------------------------------------------------
// Variable access

// loadVar pushes what a name denotes, uncopied: a variable's value (through
// its cell if boxed or captured), an enum variant, or a function.
func (c *compiler) loadVar(x *ast.Ident) {
	o := c.info.ObjectOf(x).Origin()
	if o != nil {
		switch o.Kind {
		case check.EnumVariant:
			if e := c.enumOf(x, check.EnumVariant); e != nil {
				c.makeEnum(e, x.Name, nil, x.Pos())
				return
			}
		case check.Func:
			if idx, ok := c.funcIdx[o]; ok {
				c.emit(OpFuncRef, int32(idx), x.Pos())
				return
			}
		case check.Const:
			if v, ok := c.info.Constants[o]; ok && c.constValue(v, x) {
				return
			}
		}
		if i, ok := c.upvals[o]; ok {
			c.emit(OpGetUpval, i, x.Pos())
			return
		}
	}
	if slot, ok := c.resolveLocal(x); ok {
		c.emit(OpGetLocal, slot, x.Pos())
		if o != nil && c.boxed[o] {
			c.emit(OpUnbox, 0, x.Pos())
		}
		return
	}
	if slot, ok := c.globals[o]; ok {
		c.emit(OpGetGlobal, slot, x.Pos())
		return
	}
	// The checker resolved every name, so an unresolved one here means the
	// compiler and the checker disagree about scope.
	c.errs.Addf(x.Pos(), "internal: %s resolved by the checker but not by the compiler", x.Name)
}

// storeVar pops the value on top of the stack into a variable.
func (c *compiler) storeVar(x *ast.Ident, pos token.Position) {
	o := c.info.ObjectOf(x).Origin()
	if o != nil {
		if i, ok := c.upvals[o]; ok {
			c.emit(OpSetUpval, i, pos)
			return
		}
	}
	if slot, ok := c.resolveLocal(x); ok {
		if o != nil && c.boxed[o] {
			c.emit(OpSetBoxed, slot, pos)
		} else {
			c.emit(OpSetLocal, slot, pos)
		}
		return
	}
	if slot, ok := c.globals[o]; ok {
		c.emit(OpSetGlobal, slot, pos)
		return
	}
	c.errs.Addf(x.Pos(), "internal: %s resolved by the checker but not by the compiler", x.Name)
}

// ---------------------------------------------------------------------------
// Function literals

// fnState is everything about the function being compiled, saved while a
// nested literal is compiled into a function of its own.
type fnState struct {
	fn      *Function
	locals  []local
	scopes  []int
	slots   int
	obj     map[*check.Object]int32
	loops   []*loop
	results []types.Type
	upvals  map[*check.Object]int32
}

func (c *compiler) saveFn() fnState {
	return fnState{c.fn, c.locals, c.scopes, c.slots, c.obj, c.loops, c.results, c.upvals}
}

func (c *compiler) restoreFn(s fnState) {
	c.fn, c.locals, c.scopes, c.slots, c.obj, c.loops, c.results, c.upvals =
		s.fn, s.locals, s.scopes, s.slots, s.obj, s.loops, s.results, s.upvals
}

// funcLit compiles a function literal into a function of its own, then emits
// the instruction that builds the closure value from the enclosing function's
// cells.
func (c *compiler) funcLit(x *ast.FuncLit) {
	sig, _ := c.typeOf(x).(*types.Func)
	if sig == nil {
		c.errs.Addf(x.Pos(), "internal: a function literal the checker did not type")
		return
	}
	caps := c.captures(x)
	for _, o := range caps {
		if o.Borrowed {
			// The closure could outlive the call, and with it a reference to
			// the caller's binding that `mut` lends only for the call's
			// duration (rule L3). Copying instead would silently drop writes.
			c.errs.AddHint(x.Pos(),
				"a closure capturing the `mut` parameter "+o.Name+" is not supported",
				"copy it into a local first, or pass it to the closure as an argument")
			return
		}
	}

	outer := c.fn
	c.lits++
	fn := &Function{
		Name:    outer.Name + ".func" + strconv.Itoa(c.lits),
		File:    c.file,
		Arity:   len(x.Params),
		Results: len(sig.Results),
		Upvals:  len(caps),
	}
	idx := len(c.program.Funcs)
	c.program.Funcs = append(c.program.Funcs, fn)
	muts := make([]bool, len(x.Params))
	for i, p := range x.Params {
		muts[i] = p.Mut
	}
	c.muts[idx] = muts

	// Push the cells, in the order the literal will index them, while the
	// enclosing function's state is still current.
	saved := c.saveFn()
	for _, o := range caps {
		if i, ok := saved.upvals[o]; ok {
			c.emit(OpGetUpvalBox, i, x.Pos())
		} else if slot, ok := saved.obj[o]; ok {
			c.emit(OpGetLocal, slot, x.Pos()) // the slot holds the cell
		} else {
			c.errs.Addf(x.Pos(), "internal: captured %s has no slot", o.Name)
		}
	}

	c.fn = fn
	c.locals, c.scopes, c.loops = nil, nil, nil
	c.slots = 0
	c.obj = map[*check.Object]int32{}
	c.results = sig.Results
	c.upvals = map[*check.Object]int32{}
	for i, o := range caps {
		c.upvals[o] = int32(i)
	}
	for _, p := range x.Params {
		c.addLocal(p.Name.Name, c.info.ObjectOf(p.Name))
	}
	c.markRefs(x.Params)
	c.boxParams(x.Params, x.Pos())
	c.block(x.Body)
	c.emit(OpReturn, 0, x.Body.Rbrace)
	fn.Slots = c.slots
	c.restoreFn(saved)

	c.emit(OpClosure, int32(idx), x.Pos())
}

// ---------------------------------------------------------------------------
// Calls through a value

// callValue compiles a call whose callee is a value of func type: a
// parameter, a local holding a literal, `get()()`.
func (c *compiler) callValue(x *ast.CallExpr) int {
	sig, ok := types.Underlying(c.typeOf(x.Fun)).(*types.Func)
	if !ok {
		c.unsupported(x.Fun.Pos(), "this call")
		return 0
	}
	c.expr(x.Fun)
	for i, a := range x.Args {
		if sig.MutAt(i) {
			c.borrow(a)
		} else {
			c.expr(a)
		}
	}
	c.distinct(x.Args, sig.MutAt)
	c.emit(OpCallValue, int32(len(x.Args)), x.Fun.Pos())
	return len(sig.Results)
}
