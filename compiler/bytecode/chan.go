package bytecode

import (
	"github.com/bjornaer/ymir/compiler/ast"
	"github.com/bjornaer/ymir/compiler/token"
	"github.com/bjornaer/ymir/compiler/types"
)

// Concurrency. Chapter 07: spawn, channels, and select.
//
// None of this copies defensively. The checker has proved that whatever crosses
// a task boundary is sendable, and a struct in value position is already a copy
// (OpCopy), so the receiving task owns what it receives.

// spawnStmt compiles the call it wraps and turns its call instruction into the
// spawning form. The receiver and arguments are then evaluated in this task, in
// the ordinary order, and the results never exist.
func (c *compiler) spawnStmt(x *ast.SpawnStmt) {
	call, ok := x.Call.(*ast.CallExpr)
	if !ok {
		c.unsupported(x.Call.Pos(), "spawning this")
		return
	}
	c.call(call)
	code := c.fn.Chunk.Code
	if len(code) == 0 {
		return // the call reported an error
	}
	switch last := &code[len(code)-1]; last.Op {
	case OpCall:
		last.Op = OpSpawn
	case OpCallValue:
		last.Op = OpSpawnValue
	default:
		c.unsupported(x.Call.Pos(), "spawning this")
	}
}

// makeChan compiles `make_chan[T]()` and `make_chan[T](capacity)`.
func (c *compiler) makeChan(x *ast.CallExpr) {
	ch, ok := c.typeOf(x).(*types.Chan)
	if !ok {
		c.errs.Addf(x.Pos(), "internal: a make_chan the checker did not type")
		return
	}
	hasZero := int32(0)
	if types.HasZeroValue(ch.Elem) {
		c.zero(ch.Elem, x.Pos())
		hasZero = 1
	}
	if len(x.Args) == 1 {
		c.expr(x.Args[0])
	} else {
		c.constant(Const{Kind: ConstInt}, x.Pos())
	}
	c.emit(OpMakeChan, hasZero, x.Pos())
}

// receive returns the receive an expression is, or nil.
func receive(e ast.Expr) *ast.UnaryExpr {
	for {
		p, ok := e.(*ast.ParenExpr)
		if !ok {
			break
		}
		e = p.X
	}
	if u, ok := e.(*ast.UnaryExpr); ok && u.Op == token.CHAN_OP {
		return u
	}
	return nil
}

// recvOk compiles the two-value form `v, ok := <-ch`, reporting false when the
// expression is not a receive.
func (c *compiler) recvOk(e ast.Expr) bool {
	u := receive(e)
	if u == nil {
		return false
	}
	c.expr(u.X)
	c.emit(OpRecv, 1, u.OpPos)
	return true
}

// rangeChan compiles `for v in ch`, which runs until ch is closed and drained:
//
//	<ch>                   hidden local
//	top:  Recv ok, not ok -> done
//	      <body>           v is the received value's slot
//	      Jump top
//	done: Pop              the value a closed channel yielded
//	end:
func (c *compiler) rangeChan(x *ast.RangeStmt) {
	c.beginScope()
	c.expr(x.X)
	ch := c.addLocal("", nil)

	top := c.fn.Chunk.Len()
	c.emit(OpGetLocal, ch, x.Keyword)
	c.emit(OpRecv, 1, x.Keyword)
	toDone := c.emit(OpJumpIfFalse, -1, x.Keyword)

	c.loops = append(c.loops, &loop{start: top, locals: len(c.locals)})
	c.beginScope()
	c.declareLocal(x.Names[0])
	c.block(x.Body)
	c.endScope(x.Body.Rbrace)
	l := c.loops[len(c.loops)-1]
	c.loops = c.loops[:len(c.loops)-1]
	for _, pc := range l.continues {
		c.fn.Chunk.Patch(pc, int32(top))
	}
	c.emit(OpJump, int32(top), x.Keyword)

	c.fn.Chunk.Patch(toDone, int32(c.fn.Chunk.Len()))
	c.emit(OpPop, 0, x.Keyword)
	for _, pc := range l.breaks {
		c.fn.Chunk.Patch(pc, int32(c.fn.Chunk.Len()))
	}
	c.endScope(x.Body.Rbrace)
}

// selectStmt compiles a select: every case's channel and value, in source
// order, then OpSelect, then a jump on the index of the case that proceeded.
func (c *compiler) selectStmt(x *ast.SelectStmt) {
	c.beginScope()
	var cases []SelectCase
	for _, cc := range x.Cases {
		switch s := cc.Comm.(type) {
		case nil:
			cases = append(cases, SelectCase{Kind: SelectDefault})
		case *ast.SendStmt:
			c.expr(s.Chan)
			c.expr(s.Value)
			cases = append(cases, SelectCase{Kind: SelectSend})
		case *ast.ExprStmt:
			c.expr(receive(s.X).X)
			cases = append(cases, SelectCase{Kind: SelectRecv})
		case *ast.AssignStmt:
			c.expr(receive(s.Rhs[0]).X)
			cases = append(cases, SelectCase{Kind: SelectRecv, NeedsValue: len(s.Lhs) == 1})
		}
	}
	c.program.Selects = append(c.program.Selects, cases)
	c.emit(OpSelect, int32(len(c.program.Selects)-1), x.Keyword)
	val := c.addLocal("", nil)
	ok := c.addLocal("", nil)
	chosen := c.addLocal("", nil)

	var ends []int
	for i, cc := range x.Cases {
		at := cc.Keyword
		c.emit(OpGetLocal, chosen, at)
		c.constant(Const{Kind: ConstInt, I: int64(i)}, at)
		c.emit(OpEq, 0, at)
		next := c.emit(OpJumpIfFalse, -1, at)

		c.beginScope()
		if s, isAssign := cc.Comm.(*ast.AssignStmt); isAssign {
			push := func() int {
				c.emit(OpGetLocal, val, at)
				if len(s.Lhs) == 2 {
					c.emit(OpGetLocal, ok, at)
				}
				return len(s.Lhs)
			}
			if s.Tok == token.DEFINE {
				push()
				c.declareAll(s.Lhs)
			} else {
				c.store(s.Lhs, s.TokPos, push)
			}
		}
		for _, st := range cc.Body {
			c.stmt(st)
		}
		c.endScope(cc.End())
		ends = append(ends, c.emit(OpJump, -1, at))
		c.fn.Chunk.Patch(next, int32(c.fn.Chunk.Len()))
	}
	for _, pc := range ends {
		c.fn.Chunk.Patch(pc, int32(c.fn.Chunk.Len()))
	}
	c.endScope(x.Rbrace)
}

// declareAll makes the top len(lhs) stack values the locals a `:=` names.
//
// The values are already in their slots in order, and boxing works on the top
// of the stack, so a captured name that is not last is boxed in place.
func (c *compiler) declareAll(lhs []ast.Expr) {
	first := int32(len(c.locals))
	for _, l := range lhs {
		id, ok := l.(*ast.Ident)
		if !ok {
			c.unsupported(l.Pos(), "this declaration target")
			return
		}
		c.addLocal(id.Name, c.info.ObjectOf(id))
	}
	for i, l := range lhs {
		id := l.(*ast.Ident)
		if o := c.info.ObjectOf(id); o != nil && c.boxed[o] {
			slot := first + int32(i)
			c.emit(OpGetLocal, slot, id.Pos())
			c.emit(OpBox, 0, id.Pos())
			c.emit(OpSetLocal, slot, id.Pos())
		}
	}
}
