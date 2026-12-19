package bytecode

import (
	"github.com/bjornaer/ymir/compiler/ast"
	"github.com/bjornaer/ymir/compiler/token"
	"github.com/bjornaer/ymir/compiler/types"
)

// Statements.
//
// M3 compiles only what the end-to-end slice needs: a block, an expression
// statement, and a return. Everything else reports itself as unimplemented with
// a position, rather than compiling to nothing — which is how legacy's `main`
// became a silent no-op.

func (c *compiler) block(b *ast.BlockStmt) {
	c.beginScope()
	for _, s := range b.Stmts {
		c.stmt(s)
	}
	c.endScope(b.Rbrace)
}

func (c *compiler) stmt(s ast.Stmt) {
	switch x := s.(type) {
	case nil:
		return

	case *ast.BlockStmt:
		c.block(x)

	case *ast.ExprStmt:
		c.exprStatement(x.X)

	case *ast.ReturnStmt:
		c.returnStmt(x)

	case *ast.VarDecl:
		c.varDecl(x)

	case *ast.AssignStmt:
		c.assign(x)

	case *ast.IfStmt:
		c.ifStmt(x)

	case *ast.WhileStmt:
		c.whileStmt(x)

	case *ast.ForStmt:
		c.forStmt(x)

	case *ast.BranchStmt:
		c.branchStmt(x)

	case *ast.IncDecStmt:
		c.incDec(x)

	case *ast.MatchStmt:
		c.matchStmt(x)

	case *ast.RangeStmt:
		c.rangeStmt(x)

	case *ast.SpawnStmt:
		c.spawnStmt(x)

	case *ast.SendStmt:
		c.expr(x.Chan)
		c.expr(x.Value)
		c.emit(OpSend, 0, x.ArrowPos)

	case *ast.SelectStmt:
		c.selectStmt(x)

	default:
		c.unsupported(s.Pos(), describeStmt(s))
	}
}

// exprStatement compiles a call whose results nobody wants, popping whatever it
// leaves. The checker has already rejected a bare non-call expression here
// (chapter 05 §Statement-level expressions) and an unhandled error result
// (chapter 06), so anything reaching this point is a deliberate discard.
func (c *compiler) exprStatement(e ast.Expr) {
	switch e.(type) {
	case *ast.CallExpr, *ast.TryExpr:
	default:
		c.unsupported(e.Pos(), "this statement")
		return
	}

	results := c.values(e)
	for i := 0; i < results; i++ {
		c.emit(OpPop, 0, e.End())
	}
}

// values compiles an expression that may be multi-valued — a call or a `try`,
// the only two that can be (chapter 04 §Calls) — and reports how many values
// it left on the stack.
func (c *compiler) values(e ast.Expr) int {
	switch x := e.(type) {
	case *ast.CallExpr:
		return c.call(x)
	case *ast.TryExpr:
		return c.tryExpr(x)
	}
	c.expr(e)
	return 1
}

// varDecl compiles `var x: T = e`, `var x := e`, and `var x: T`.
//
// A local needs no store instruction: its initializer is already on top of the
// stack, and that slot *is* the local. The invariant this rests on is that after
// every statement the stack holds exactly the frame's live locals, which
// endScope maintains by popping.
func (c *compiler) varDecl(x *ast.VarDecl) {
	c.initialValue(x)
	c.declareLocal(x.Name)
}

// initialValue pushes a `var`'s initializer, or the zero value of its type
// (chapter 02 §Zero values; the checker has refused a type with none).
func (c *compiler) initialValue(x *ast.VarDecl) {
	if x.Value != nil {
		c.expr(x.Value)
		return
	}
	o := c.info.ObjectOf(x.Name)
	if o == nil {
		c.errs.Addf(x.Name.Pos(), "internal: %s declared without a type", x.Name.Name)
		return
	}
	c.zero(o.Type, x.Name.Pos())
}

// assign compiles `=`, `op=`, and `:=`.
func (c *compiler) assign(x *ast.AssignStmt) {
	if x.Tok == token.DEFINE {
		// Same as a var: the values are on the stack and become the slots.
		c.rhs(x)
		c.declareAll(x.Lhs)
		return
	}

	if x.Tok != token.ASSIGN {
		c.compound(x.Lhs[0], compoundOp[x.Tok], x.Rhs[0], x.TokPos)
		return
	}
	c.store(x.Lhs, x.TokPos, func() int { return c.rhs(x) })
}

// rhs pushes an assignment's right-hand values and reports how many: one per
// expression, or one multi-valued call, `try`, or two-value form destructured
// across the targets. The checker has matched the counts.
func (c *compiler) rhs(x *ast.AssignStmt) int {
	if len(x.Lhs) == 2 && len(x.Rhs) == 1 && (c.mapLookup(x.Rhs[0]) || c.recvOk(x.Rhs[0])) {
		return 2
	}
	n := 0
	for _, r := range x.Rhs {
		n += c.values(r)
	}
	return n
}

// store compiles `=` with one target or several: `x = e`, `a, b = b, a`,
// `_, _ = f()`, `xs[i], m[k] = f()`.
//
// Chapter 05 §Assignment: "RHS fully evaluated before any store". The order is
// Go's, which the spec does not otherwise pin (Q24): the targets' own operands
// — a field's base, an index — left to right, then every right-hand value,
// then the stores left to right. Each piece goes into a hidden local, so the
// statement's scope pops all of it. push leaves the right-hand values on the
// stack and reports how many.
func (c *compiler) store(lhs []ast.Expr, pos token.Position, push func() int) {
	type target struct {
		lhs      ast.Expr
		operands []int32 // hidden slots holding the target's base and index
		store    func(val int32)
	}

	c.beginScope()
	hide := func() int32 { return c.addLocal("", nil) }

	var targets []target
	for _, l := range lhs {
		t := target{lhs: l}
		switch lhs := l.(type) {
		case *ast.Ident:
			if lhs.Name == "_" {
				t.store = func(int32) {} // a deliberate discard (chapter 06)
				break
			}
			if o := c.info.ObjectOf(lhs); o != nil && o.Borrowed && isStorage(o.Type) {
				// The caller's storage is shared, so element writes, append
				// and delete reach it; rebinding the caller's variable needs
				// a reference to the binding itself, which does not exist yet.
				c.unsupported(pos, "reassigning a `mut` "+o.Type.String()+" parameter")
				c.endScope(pos)
				return
			}
			if structOf(c.typeOf(lhs)) != nil {
				// Overwrite the binding's object in place, so a `mut`
				// parameter updates the caller's binding (see OpMakeStruct).
				c.loadVar(lhs)
				t.operands = []int32{hide()}
				t.store = c.overwriteFrom(&t.operands, pos)
				break
			}
			t.store = func(val int32) {
				c.emit(OpGetLocal, val, pos)
				c.storeVar(lhs, pos)
			}

		case *ast.SelectorExpr:
			n, i := c.field(lhs)
			if n == nil {
				c.unsupported(lhs.Pos(), "assigning to this target")
				c.endScope(pos)
				return
			}
			if structOf(n.Fields[i].Type) != nil {
				c.place(lhs)
				t.operands = []int32{hide()}
				t.store = c.overwriteFrom(&t.operands, pos)
				break
			}
			c.place(lhs.X)
			t.operands = []int32{hide()}
			ops := &t.operands
			t.store = func(val int32) {
				c.emit(OpGetLocal, (*ops)[0], pos)
				c.emit(OpGetLocal, val, pos)
				c.emit(OpSetField, int32(i), pos)
			}

		case *ast.IndexExpr:
			var setOp Op
			switch c.container(lhs).(type) {
			case *types.Map:
				setOp = OpMapSet
			case *types.Array:
				setOp = OpSetIndex
				if structOf(c.typeOf(lhs)) != nil {
					c.place(lhs)
					t.operands = []int32{hide()}
					t.store = c.overwriteFrom(&t.operands, pos)
					break
				}
			default:
				c.unsupported(lhs.Pos(), "assigning to an element of a "+c.typeOf(lhs.X).String())
				c.endScope(pos)
				return
			}
			if t.store != nil {
				break
			}
			c.place(lhs.X)
			base := hide()
			c.expr(lhs.Index)
			idx := hide()
			t.store = func(val int32) {
				c.emit(OpGetLocal, base, pos)
				c.emit(OpGetLocal, idx, pos)
				c.emit(OpGetLocal, val, pos)
				c.emit(setOp, 0, pos)
			}

		default:
			c.unsupported(l.Pos(), "assigning to this target")
			c.endScope(pos)
			return
		}
		targets = append(targets, t)
	}

	var vals []int32
	for n := push(); n > 0; n-- {
		vals = append(vals, hide())
	}
	if len(vals) != len(targets) {
		c.errs.Addf(pos, "internal: %d values for %d targets", len(vals), len(targets))
		c.endScope(pos)
		return
	}
	for i, t := range targets {
		t.store(vals[i])
	}
	c.endScope(pos)
}

// overwriteFrom returns a store that overwrites the struct object held in the
// target's first hidden operand.
func (c *compiler) overwriteFrom(ops *[]int32, pos token.Position) func(int32) {
	return func(val int32) {
		c.emit(OpGetLocal, (*ops)[0], pos)
		c.emit(OpGetLocal, val, pos)
		c.emit(OpOverwrite, 0, pos)
	}
}

// compoundOp maps `op=` to its operator.
var compoundOp = map[token.Kind]token.Kind{
	token.ADD_ASSIGN: token.ADD,
	token.SUB_ASSIGN: token.SUB,
	token.MUL_ASSIGN: token.MUL,
	token.QUO_ASSIGN: token.QUO,
	token.REM_ASSIGN: token.REM,
	token.POW_ASSIGN: token.POW,
}

// compound compiles `x op= e`, "defined as x = x op e, with x evaluated once"
// (chapter 05 §Assignment). A field's base and an element's base and index are
// evaluated once and duplicated for the read and the write. rhs nil means the
// constant 1, for `++` and `--`.
func (c *compiler) compound(target ast.Expr, op token.Kind, rhs ast.Expr, pos token.Position) {
	t := c.typeOf(target)
	arith, ok := c.opFor(op, t)
	if !ok {
		c.unsupported(pos, "`"+op.String()+"=` on "+t.String())
		return
	}
	operand := func() {
		if rhs == nil {
			c.constant(Const{Kind: ConstInt, I: 1}, pos)
		} else {
			c.expr(rhs)
		}
		c.emit(arith, 0, pos)
	}

	switch x := target.(type) {
	case *ast.Ident:
		c.loadVar(x)
		operand()
		c.storeVar(x, pos)

	case *ast.SelectorExpr:
		_, i := c.field(x)
		if i < 0 {
			c.unsupported(x.Pos(), "`"+op.String()+"=` on this target")
			return
		}
		c.place(x.X)
		c.emit(OpDup, 1, pos)
		c.emit(OpGetField, int32(i), pos)
		operand()
		c.emit(OpSetField, int32(i), pos)

	case *ast.IndexExpr:
		get, set := OpIndex, OpSetIndex
		switch c.container(x).(type) {
		case *types.Map:
			// m[k] op= e reads m[k] with the single-value form, which panics
			// on an absent key — the definition says it is m[k] = m[k] op e.
			get, set = OpMapGet, OpMapSet
		case *types.Array:
		default:
			c.unsupported(x.Pos(), "`"+op.String()+"=` on this target")
			return
		}
		c.place(x.X)
		c.expr(x.Index)
		c.emit(OpDup, 2, pos)
		c.emit(get, 0, pos)
		operand()
		c.emit(set, 0, pos)

	default:
		c.unsupported(target.Pos(), "`"+op.String()+"=` on this target")
	}
}

func (c *compiler) returnStmt(x *ast.ReturnStmt) {
	// `return f()` may forward a multi-valued call, so the count is what was
	// pushed, not how many expressions were written.
	n := 0
	for _, r := range x.Results {
		n += c.values(r)
	}
	c.emit(OpReturn, int32(n), x.Keyword)
}

// ifStmt compiles a conditional.
//
//	<cond>
//	JumpIfFalse -> else
//	<then>
//	Jump -> end
//	else: <else>
//	end:
func (c *compiler) ifStmt(x *ast.IfStmt) {
	c.expr(x.Cond)
	toElse := c.emit(OpJumpIfFalse, -1, x.Keyword)

	c.block(x.Then)

	if x.Else == nil {
		c.fn.Chunk.Patch(toElse, int32(c.fn.Chunk.Len()))
		return
	}

	toEnd := c.emit(OpJump, -1, x.Keyword)
	c.fn.Chunk.Patch(toElse, int32(c.fn.Chunk.Len()))
	c.stmt(x.Else)
	c.fn.Chunk.Patch(toEnd, int32(c.fn.Chunk.Len()))
}

// loop holds the patch targets a `break` and a `continue` need.
type loop struct {
	locals    int   // live locals when the loop began; deeper ones die on exit
	start     int   // where `continue` jumps to
	breaks    []int // jumps to patch to the loop's end
	continues []int // jumps to patch to the post clause, for a C-style for
}

func (c *compiler) whileStmt(x *ast.WhileStmt) {
	start := c.fn.Chunk.Len()
	c.expr(x.Cond)
	toEnd := c.emit(OpJumpIfFalse, -1, x.Keyword)

	c.loops = append(c.loops, &loop{start: start, locals: len(c.locals)})
	c.block(x.Body)
	l := c.loops[len(c.loops)-1]
	c.loops = c.loops[:len(c.loops)-1]

	// `continue` on a while goes back to the condition.
	for _, pc := range l.continues {
		c.fn.Chunk.Patch(pc, int32(start))
	}
	c.emit(OpJump, int32(start), x.Keyword)

	end := int32(c.fn.Chunk.Len())
	c.fn.Chunk.Patch(toEnd, end)
	for _, pc := range l.breaks {
		c.fn.Chunk.Patch(pc, end)
	}
}

// forStmt compiles the C-style form. The range form is rangeStmt.
func (c *compiler) forStmt(x *ast.ForStmt) {
	// "The init clause's bindings are scoped to the loop" (chapter 05 §for), so
	// the whole statement is one scope.
	c.beginScope()
	before := len(c.locals)
	if x.Init != nil {
		c.stmt(x.Init)
	}
	// The init clause's bindings are what each iteration gets its own copy of
	// (R19). Only a captured one is boxed, and only a boxed one can be
	// observed to differ per iteration, so only those are re-boxed.
	var perIteration []int32
	for _, l := range c.locals[before:] {
		if l.obj != nil && c.boxed[l.obj] {
			perIteration = append(perIteration, l.slot)
		}
	}

	start := c.fn.Chunk.Len()
	toEnd := -1
	if x.Cond != nil {
		c.expr(x.Cond)
		toEnd = c.emit(OpJumpIfFalse, -1, x.Keyword)
	}

	c.loops = append(c.loops, &loop{start: start, locals: len(c.locals)})
	c.block(x.Body)
	l := c.loops[len(c.loops)-1]
	c.loops = c.loops[:len(c.loops)-1]

	// `continue` skips the rest of the body but still runs the post clause.
	post := int32(c.fn.Chunk.Len())
	for _, pc := range l.continues {
		c.fn.Chunk.Patch(pc, post)
	}
	// Each iteration ends by copying its bindings into fresh cells, so the
	// closures it made keep this iteration's values and the post statement
	// advances the next iteration's binding (R19, Go 1.22's rule).
	for _, slot := range perIteration {
		c.emit(OpGetLocal, slot, x.Keyword)
		c.emit(OpUnbox, 0, x.Keyword)
		c.emit(OpBox, 0, x.Keyword)
		c.emit(OpSetLocal, slot, x.Keyword)
	}
	if x.Post != nil {
		c.stmt(x.Post)
	}
	c.emit(OpJump, int32(start), x.Keyword)

	end := int32(c.fn.Chunk.Len())
	if toEnd >= 0 {
		c.fn.Chunk.Patch(toEnd, end)
	}
	for _, pc := range l.breaks {
		c.fn.Chunk.Patch(pc, end)
	}
	c.endScope(x.Body.Rbrace)
}

func (c *compiler) branchStmt(x *ast.BranchStmt) {
	if len(c.loops) == 0 {
		// The checker already rejected this (chapter 05 §break and continue),
		// so reaching here means the two disagree.
		c.errs.Addf(x.Keyword, "internal: %s outside a loop reached the compiler", x.Tok)
		return
	}
	l := c.loops[len(c.loops)-1]
	// Leaving the body mid-block skips the pops at its closing brace, so pop
	// the body's locals here. Without this the stack keeps a dead slot and
	// every later local reads the wrong one.
	for i := len(c.locals); i > l.locals; i-- {
		c.emit(OpPop, 0, x.Keyword)
	}
	pc := c.emit(OpJump, -1, x.Keyword)
	if x.Tok == token.BREAK {
		l.breaks = append(l.breaks, pc)
	} else {
		l.continues = append(l.continues, pc)
	}
}

// incDec compiles `x++` and `x--`, which chapter 05 defines as `x += 1`.
func (c *compiler) incDec(x *ast.IncDecStmt) {
	op := token.ADD
	if x.Tok == token.DEC {
		op = token.SUB
	}
	c.compound(x.X, op, nil, x.TokPos)
}

// describeStmt names a statement for the unimplemented diagnostic, so the
// message says what is missing rather than printing a Go type.
func describeStmt(s ast.Stmt) string {
	switch x := s.(type) {
	case *ast.VarDecl:
		return "a `var` declaration"
	case *ast.AssignStmt:
		if x.Tok == token.DEFINE {
			return "a `:=` declaration"
		}
		return "an assignment"
	case *ast.IncDecStmt:
		return "`++` and `--`"
	case *ast.IfStmt:
		return "`if`"
	case *ast.WhileStmt:
		return "`while`"
	case *ast.ForStmt, *ast.RangeStmt:
		return "`for`"
	case *ast.MatchStmt:
		return "`match`"
	case *ast.BranchStmt:
		return "`break` and `continue`"
	}
	return "this statement"
}
