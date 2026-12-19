package bytecode

import (
	"github.com/bjornaer/ymir/compiler/ast"
	"github.com/bjornaer/ymir/compiler/check"
	"github.com/bjornaer/ymir/compiler/types"
)

// The quantum fragment, chapter 08. What its values are is described on OpQubit.

// quantumBuiltin compiles the operations that consume a qubit, and a gate
// combinator used as a value.
func (c *compiler) quantumBuiltin(name string, x *ast.CallExpr) (results int, ok bool) {
	switch name {
	case "measure", "measure_all":
		c.program.Bit = [2]*Variant{
			c.program.Variants[c.variant(types.BitEnum, "Zero")],
			c.program.Variants[c.variant(types.BitEnum, "One")],
		}
		c.expr(x.Args[0])
		c.emit(OpMeasure, 0, x.Fun.Pos())
		return 1, true
	case "reset", "discard":
		// Both free the qubit, and nothing can observe the state it is freed in.
		c.expr(x.Args[0])
		c.emit(OpRelease, 0, x.Fun.Pos())
		return 0, true
	case "adjoint", "controlled":
		idx, _ := c.combined(x)
		c.emit(OpFuncRef, int32(idx), x.Fun.Pos())
		return 1, true
	}
	return 0, false
}

// distinct checks at runtime that the linear arguments a call borrows do not
// overlap (chapter 08 §Gates). It costs nothing in the common case: the checker
// has compared names, and a name never holds another name's qubits.
func (c *compiler) distinct(args []ast.Expr, mut func(int) bool) {
	mask, borrowed, named := int32(0), 0, true
	for i, a := range args {
		if !mut(i) || !types.IsLinear(c.typeOf(a)) {
			continue
		}
		if len(args)-1-i > 30 {
			c.unsupported(a.Pos(), "a call that borrows a qubit more than 31 arguments from its end")
			return
		}
		mask |= 1 << (len(args) - 1 - i)
		borrowed++
		if _, ok := a.(*ast.Ident); !ok {
			named = false
		}
	}
	if borrowed > 1 && !named {
		c.emit(OpDistinct, mask, args[0].Pos())
	}
}

type gateKey struct {
	name string // adjoint or controlled
	of   int    // the gate it is applied to
}

// combined returns the function for `adjoint(g)` or `controlled(g)`, making it on
// first use, and ok=false for any other expression.
//
// It calls g between OpGateBegin and OpGateEnd. A gate's body cannot observe the
// state (the checker's checkGate), so running it while its gates are held back
// does the same thing it would have done, and yields exactly the list to invert.
func (c *compiler) combined(e ast.Expr) (int, bool) {
	for {
		p, ok := e.(*ast.ParenExpr)
		if !ok {
			break
		}
		e = p.X
	}
	x, ok := e.(*ast.CallExpr)
	if !ok {
		return 0, false
	}
	id, ok := x.Fun.(*ast.Ident)
	if !ok || id.Name != "adjoint" && id.Name != "controlled" {
		return 0, false
	}
	if o := c.info.ObjectOf(id); o == nil || o.Kind != check.Builtin {
		return 0, false
	}
	arg := x.Args[0]
	for {
		p, ok := arg.(*ast.ParenExpr)
		if !ok {
			break
		}
		arg = p.X
	}
	of, ok := c.funcIdx[c.denoted(arg)]
	if !ok {
		if of, ok = c.combined(arg); !ok {
			c.errs.Addf(arg.Pos(), "internal: a gate the compiler cannot find")
			return 0, false
		}
	}

	key := gateKey{id.Name, of}
	if idx, ok := c.gates[key]; ok {
		return idx, true
	}
	gate := c.program.Funcs[of]
	fn := &Function{Name: id.Name + "(" + gate.Name + ")", File: c.file, Arity: gate.Arity}
	muts, kind, first := c.muts[of], int32(0), 0
	if id.Name == "controlled" {
		fn.Arity++
		muts, kind, first = append([]bool{true}, muts...), 1, 1
	}
	fn.Slots = fn.Arity
	line := int32(x.Pos().Line)
	fn.Chunk.Emit(OpGateBegin, 0, line)
	for i := first; i < fn.Arity; i++ {
		fn.Chunk.Emit(OpGetLocal, int32(i), line)
	}
	fn.Chunk.Emit(OpCall, int32(of), line)
	fn.Chunk.Emit(OpGateEnd, kind, line)
	fn.Chunk.Emit(OpReturn, 0, line)

	idx := len(c.program.Funcs)
	c.program.Funcs = append(c.program.Funcs, fn)
	c.muts[idx], c.gates[key] = muts, idx
	return idx, true
}

func isIdent(e ast.Expr, name string) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == name
}
