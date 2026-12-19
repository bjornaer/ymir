package check

import (
	"strconv"
	"strings"

	"github.com/bjornaer/ymir/compiler/ast"
	"github.com/bjornaer/ymir/compiler/token"
	"github.com/bjornaer/ymir/compiler/types"
)

// Concurrency. Chapter 07: channel statements, and the rules that keep two
// tasks from ever holding the same mutable storage (resolved questions R28 and
// R31).

// A chanElem is a channel element type waiting to be checked for sendability.
type chanElem struct {
	pos token.Position
	typ types.Type
}

// chanOf builds chan[elem].
func (c *checker) chanOf(pos token.Position, elem types.Type) types.Type {
	if types.IsInvalid(elem) || !c.requireUnrestricted(pos, elem, "chan") {
		return types.Invalid
	}
	c.chanElems = append(c.chanElems, chanElem{pos, elem})
	return &types.Chan{Elem: elem}
}

func (c *checker) sendStmt(scope *Scope, x *ast.SendStmt) {
	t := c.expr(scope, x.Chan)
	ch, ok := t.(*types.Chan)
	if !ok {
		if !types.IsInvalid(t) {
			c.errorf(x.ArrowPos, "invalid operation: send to %s, want a channel", t)
		}
		c.expr(scope, x.Value)
		return
	}
	c.assignableTo(x.Value.Pos(), c.exprWant(scope, x.Value, ch.Elem), ch.Elem, "the send")
}

// selectStmt checks a select. Its cases are branches, so rule L4 applies to
// them as it does to the arms of a match.
func (c *checker) selectStmt(scope *Scope, x *ast.SelectStmt) {
	before := c.snapshotLinear()
	var after []linearState
	var labels []string
	hasDefault := false
	for _, cc := range x.Cases {
		c.restoreLinear(before)
		// `case v := <-ch:` binds v for that case only.
		inner := NewScope(scope, BlockScope)
		if cc.Comm == nil {
			if hasDefault {
				c.errorf(cc.Keyword, "a select may have at most one default case")
			}
			hasDefault = true
		} else if !isComm(cc.Comm) {
			c.hint(cc.Comm.Pos(),
				"a select case must be a single send or receive",
				"write `case v := <-ch:`, `case <-ch:`, `case ch <- v:` or `case default:`")
		} else {
			c.stmt(inner, cc.Comm)
		}
		for _, s := range cc.Body {
			c.stmt(inner, s)
		}
		c.checkScopeExit(inner)
		after = append(after, c.snapshotLinear())
		labels = append(labels, "the case at line "+strconv.Itoa(cc.Keyword.Line))
	}
	c.restoreLinear(before)
	c.joinBranches(x.Keyword, before, after, labels)
}

// isComm reports whether s is one of chapter 09's RecvStmt and SendStmt forms.
func isComm(s ast.Stmt) bool {
	switch x := s.(type) {
	case *ast.SendStmt:
		return true
	case *ast.ExprStmt:
		return isReceive(x.X)
	case *ast.AssignStmt:
		return (x.Tok == token.DEFINE || x.Tok == token.ASSIGN) &&
			len(x.Lhs) <= 2 && len(x.Rhs) == 1 && isReceive(x.Rhs[0])
	}
	return false
}

func isReceive(e ast.Expr) bool {
	u, ok := unparen(e).(*ast.UnaryExpr)
	return ok && u.Op == token.CHAN_OP
}

func unparen(e ast.Expr) ast.Expr {
	for {
		p, ok := e.(*ast.ParenExpr)
		if !ok {
			return e
		}
		e = p.X
	}
}

// ---------------------------------------------------------------------------
// What may cross a task boundary

// checkSendability runs after every body is checked.
func (c *checker) checkSendability(file *ast.File) {
	for _, e := range c.chanElems {
		if bad := types.Unsendable(e.typ); bad != nil {
			c.hint(e.pos,
				"a channel's element type must be sendable, but "+unsendableReason(e.typ, bad),
				"send the elements one at a time, or a struct of primitives")
		}
	}
	if len(c.spawns) == 0 {
		return
	}

	funcs := map[*Object]*ast.FuncDecl{}
	for _, d := range file.Decls {
		if f, ok := d.(*ast.FuncDecl); ok && f.Recv == nil {
			funcs[c.info.Defs[f.Name]] = f
		}
	}
	s := &spawnChecker{checker: c, funcs: funcs, assigned: c.assignedBindings(file)}
	for _, x := range c.spawns {
		s.check(x)
	}
}

func unsendableReason(t, bad types.Type) string {
	if t == bad {
		return t.String() + " is not sendable"
	}
	return t.String() + " is not sendable because it holds " + bad.String()
}

type spawnChecker struct {
	*checker
	funcs    map[*Object]*ast.FuncDecl
	assigned map[*Object]token.Position
}

func (s *spawnChecker) check(x *ast.SpawnStmt) {
	call, ok := x.Call.(*ast.CallExpr)
	if !ok {
		s.hint(x.Call.Pos(), "spawn cannot take a try: the new task has no caller to propagate to",
			"spawn a function that handles the error itself")
		return
	}

	// The callee runs in the new task; the receiver and the arguments are
	// evaluated in this one (chapter 07 §Tasks).
	var body ast.Node
	var sig *types.Func
	var name string
	switch fun := unparen(call.Fun).(type) {
	case *ast.Ident:
		name = fun.Name
		o := s.info.Uses[fun]
		if d := s.funcs[o]; d != nil {
			body, sig = d.Body, s.sigs[d]
		} else if o == nil {
			return // undefined, and reported
		}
	case *ast.SelectorExpr:
		name = fun.Sel.Name
		if m := s.methodOf(fun); m != nil {
			body, sig = m.decl.Body, m.sig
			if m.mutRecv {
				s.hint(fun.X.Pos(),
					"cannot spawn "+name+": it borrows its receiver as mut, and the task would outlive the borrow",
					"have one task own the value and send it requests over a channel")
				return
			}
			s.sendable(fun.X, "the receiver of a spawned call")
		}
	case *ast.FuncLit:
		name = "the function literal"
		body = fun.Body
		sig, _ = s.info.Types[fun].(*types.Func)
		s.captures(fun)
	}
	if sig == nil {
		if t := s.info.Types[call.Fun]; t != nil && !types.IsInvalid(t) {
			s.hint(call.Fun.Pos(), "cannot spawn a function value: "+t.String()+" is not sendable",
				"spawn a declared function, a method, or a function literal")
		} else if !s.reportedAt(call) {
			s.hint(call.Fun.Pos(), "spawn needs a declared function, a method, or a function literal",
				"wrap it: spawn func() { ... }()")
		}
		return
	}

	for i, a := range call.Args {
		if sig.MutAt(i) {
			s.hint(a.Pos(),
				"cannot spawn "+name+": it borrows this argument as mut, and the task would outlive the borrow",
				"have one task own the value and send it requests over a channel")
			continue
		}
		s.sendable(a, "an argument of a spawned call")
	}

	if v, use, via := s.reaches(body, map[ast.Node]bool{}); v != nil {
		path := ""
		if len(via) > 0 {
			path = " through " + strings.Join(via, ", ")
		}
		s.hint(call.Pos(),
			"spawned code reaches the module-level var "+v.Name+path+", which other tasks share",
			"it is named at "+use.String()+"; pass the value as an argument, or send it over a channel")
	}
}

func (s *spawnChecker) sendable(e ast.Expr, what string) {
	t := s.info.TypeOf(e)
	if types.IsLinear(t) {
		return // rule L5 reports it
	}
	if bad := types.Unsendable(t); bad != nil {
		s.hint(e.Pos(), what+" must be sendable, but "+unsendableReason(t, bad),
			"two tasks would share its storage; send the elements over a channel instead")
	}
}

// captures checks what a spawned function literal takes from its scope.
// Closures capture by reference, so anything either task can change is shared.
func (s *spawnChecker) captures(lit *ast.FuncLit) {
	inside := map[*Object]bool{}
	ast.Inspect(lit, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && s.info.Defs[id] != nil {
			inside[s.info.Defs[id]] = true
		}
		return true
	})
	seen := map[*Object]bool{}
	ast.Inspect(lit.Body, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		if !ok {
			return true
		}
		o := s.info.Uses[id].Origin()
		if o == nil || o.Kind != Var || inside[o] || seen[o] || s.isModuleVar(o) {
			return true
		}
		seen[o] = true
		prefix := "the spawned closure captures " + o.Name
		if types.IsLinear(o.Type) {
			return true // rule L5 reports it
		}
		if bad := types.Unsendable(o.Type); bad != nil {
			s.hint(id.Pos(), prefix+", and "+unsendableReason(o.Type, bad),
				"two tasks would share its storage; send the elements over a channel instead")
		} else if o.Borrowed {
			s.hint(id.Pos(), prefix+", a mut borrow the task would outlive",
				"pass a copy to the closure as an argument")
		} else if at, ok := s.assigned[o]; ok {
			s.hint(id.Pos(), prefix+", which is assigned at line "+strconv.Itoa(at.Line)+", so two tasks would share it",
				"pass it to the closure as an argument")
		}
		return true
	})
}

// reaches finds a module-level var that code under n names, directly or through
// any function it mentions. Mentioning is enough: a function value is not
// sendable, so every function a task can call is one its own code names.
func (s *spawnChecker) reaches(n ast.Node, seen map[ast.Node]bool) (v *Object, use token.Position, via []string) {
	if seen[n] {
		return nil, use, nil
	}
	seen[n] = true
	ast.Inspect(n, func(n ast.Node) bool {
		if v != nil {
			return false
		}
		var next *ast.FuncDecl
		switch x := n.(type) {
		case *ast.Ident:
			o := s.info.Uses[x].Origin()
			if s.isModuleVar(o) {
				v, use = o, x.Pos()
				return false
			}
			next = s.funcs[o]
		case *ast.SelectorExpr:
			if m := s.methodOf(x); m != nil {
				next = m.decl
			}
		}
		if next != nil && next.Body != nil {
			if v, use, via = s.reaches(next.Body, seen); v != nil {
				via = append([]string{next.Name.Name}, via...)
				return false
			}
		}
		return true
	})
	return v, use, via
}

func (c *checker) isModuleVar(o *Object) bool {
	_, ok := c.varOrder[o]
	return ok
}

func (c *checker) methodOf(x *ast.SelectorExpr) *method {
	return c.lookupMethod(c.info.Types[x.X], x.Sel.Name)
}

// assignedBindings finds every binding something writes after declaring it, and
// where: an assignment, `++`, a store to a field, or a loan to a mut parameter
// or receiver (chapter 07 §What a spawned call may reach).
func (c *checker) assignedBindings(file *ast.File) map[*Object]token.Position {
	out := map[*Object]token.Position{}
	mark := func(e ast.Expr) {
		id, ok := rootOf(e).(*ast.Ident)
		if !ok {
			return
		}
		if o := c.info.Uses[id].Origin(); o != nil {
			if _, dup := out[o]; !dup {
				out[o] = id.Pos()
			}
		}
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			if x.Tok != token.DEFINE {
				for _, l := range x.Lhs {
					mark(l)
				}
			}
		case *ast.IncDecStmt:
			mark(x.X)
		case *ast.CallExpr:
			sig, _ := c.info.Types[x.Fun].(*types.Func)
			if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
				if m := c.methodOf(sel); m != nil {
					sig = m.sig
					if m.mutRecv {
						mark(sel.X)
					}
				}
			}
			if sig != nil {
				for i, a := range x.Args {
					if sig.MutAt(i) {
						mark(a)
					}
				}
			}
		}
		return true
	})
	return out
}
