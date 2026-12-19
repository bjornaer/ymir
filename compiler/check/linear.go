package check

import (
	"sort"

	"github.com/bjornaer/ymir/compiler/ast"
	"github.com/bjornaer/ymir/compiler/token"
	"github.com/bjornaer/ymir/compiler/types"
)

// Linearity, rules L1 through L6 of chapter 02.
//
// Built in Phase 2 per decision D3, before the quantum fragment that supplies the
// only linear types: "it constrains how bindings, assignment, calls, and scope
// exit are all defined."
//
// An expression of linear type is either moved, which consumes the binding it
// comes from, or borrowed, which only looks at it. exprWant moves unless c.borrow
// asked otherwise, and everything that takes a value goes through it.
//
// The state is one bit per binding — consumed, or not — carried in a map that
// branches snapshot and restore. That is the whole mechanism; there is no
// dataflow lattice, because Ymir has no goto and no fallthrough, so control flow
// is the statement tree.

// linearState is the position at which a binding was consumed. Absent means
// still live. The nil key marks a path that control has left, by a return, a
// break, a continue or a panic: nothing after it runs, so it agrees with any
// other branch.
type linearState map[*Object]token.Position

func (s linearState) left() bool { _, ok := s[nil]; return ok }

// leave marks the current path as left.
func (c *checker) leave(pos token.Position) { c.consumed[nil] = pos }

func (c *checker) snapshotLinear() linearState {
	out := make(linearState, len(c.consumed))
	for k, v := range c.consumed {
		out[k] = v
	}
	return out
}

// restoreLinear resets the state to a snapshot.
//
// It copies rather than aliasing. Assigning the snapshot directly would let the
// next branch mutate the baseline the join is about to compare against, so every
// branch after the first would start from the previous one's effects — which
// silently defeats L4 rather than failing loudly.
func (c *checker) restoreLinear(s linearState) {
	out := make(linearState, len(s))
	for k, v := range s {
		out[k] = v
	}
	c.consumed = out
}

// isLinearBinding reports whether an object is one this analysis tracks.
func isLinearBinding(o *Object) bool {
	// A borrowed binding is not owned here: the caller still holds the
	// obligation, and rule L3 says a `mut` parameter borrows for the call's
	// duration rather than consuming.
	return o != nil && o.Kind == Var && !o.Borrowed && types.IsLinear(o.Type)
}

// use reports a read of a binding that was moved.
//
// L1: "two uses is an error (linear value used twice)".
// L2: "Binding a linear value to a new name invalidates the old name. Reading a
// moved-from binding is a compile error. This is the no-cloning theorem,
// enforced by the type checker."
func (c *checker) use(o *Object, id *ast.Ident) {
	if at, already := c.consumed[o]; already && isLinearBinding(o) {
		c.hint(id.Pos(),
			"use of moved value "+id.Name,
			o.Type.String()+" is linear, so it is consumed exactly once; it was already used at "+at.String())
	}
}

// move consumes the binding a linear value is taken out of, once e is typed. A
// value that comes from no binding, such as a call's result, needs nothing: the
// taker now owns it.
func (c *checker) move(e ast.Expr, t types.Type) {
	if !types.IsLinear(t) {
		return
	}
	switch x := e.(type) {
	case *ast.Ident:
		o := c.info.Uses[x]
		if o == nil || o.Kind != Var {
			return
		}
		if o.Borrowed {
			c.hint(x.Pos(), "cannot consume "+x.Name+", which is borrowed",
				"`mut` lends it for the duration of the call (rule L3); take it by value to own it")
			return
		}
		if _, already := c.consumed[o]; !already {
			c.consumed[o] = x.Pos()
		}

	case *ast.SelectorExpr:
		// Taking out the only linear field takes the struct apart. With several,
		// the others would be left in a struct nothing may name again (R50).
		base := c.info.Types[x.X]
		if n, ok := base.(*types.Named); ok && linearFields(n) > 1 {
			c.hint(x.Pos(), "cannot move "+x.Sel.Name+" out of "+n.Name+", which has other linear fields",
				"they would never be consumed; return several values, or use a qreg")
			return
		}
		c.move(unparen(x.X), base)

	case *ast.IndexExpr:
		c.hint(x.Pos(), "cannot consume one qubit of a register",
			"indexing a register borrows the qubit; measure_all, reset and discard take the whole register")
	}
}

func linearFields(n *types.Named) int {
	count := 0
	for _, f := range n.Fields {
		if types.IsLinear(f.Type) {
			count++
		}
	}
	return count
}

// borrow types one expression without moving it.
func (c *checker) borrow(scope *Scope, e ast.Expr, want types.Type) types.Type {
	c.borrowing = true
	return c.exprWant(scope, e, want)
}

// base types what a field, an element or a length is read from, which does not
// consume it. A linear value with no name would be lost after the read.
func (c *checker) base(scope *Scope, e ast.Expr) types.Type {
	t := c.borrow(scope, e, nil)
	if types.IsLinear(t) && !isPlace(e) {
		c.hint(e.Pos(), "this "+t.String()+" is not consumed", "bind it to a name first, and consume it afterwards")
	}
	return t
}

func isPlace(e ast.Expr) bool {
	switch unparen(e).(type) {
	case *ast.Ident, *ast.SelectorExpr, *ast.IndexExpr:
		return true
	}
	return false
}

// checkDiscarded reports `_` standing where a linear value would be bound.
func (c *checker) checkDiscarded(pos token.Position, t types.Type) {
	if types.IsLinear(t) {
		c.hint(pos, "_ cannot discard a "+t.String()+", which is linear",
			"name it, then measure, reset or discard it")
	}
}

// liveIn returns the linear bindings still unconsumed in scope and those around
// it, up to but not including stop, and never past the enclosing function.
func (c *checker) liveIn(scope, stop *Scope) []*Object {
	var live []*Object
	for s := scope; s != nil && s != stop; s = s.parent {
		for _, o := range s.names {
			if _, used := c.consumed[o]; isLinearBinding(o) && !used {
				live = append(live, o)
			}
		}
		if s.kind == FuncScope {
			break
		}
	}
	// Map iteration is unordered; sort so the diagnostics are deterministic.
	sort.Slice(live, func(i, j int) bool { return live[i].Pos.Offset < live[j].Pos.Offset })
	return live
}

const consumeHint = " must be consumed exactly once: measure, reset or discard it, return it, or pass it on"

// checkScopeExit reports linear bindings that leave a scope unconsumed.
//
// L1: "Every linear binding MUST be consumed exactly once on every path from
// its introduction to the end of its scope. Zero uses is an error."
func (c *checker) checkScopeExit(s *Scope) {
	if !c.consumed.left() {
		for _, o := range c.liveIn(s, s.parent) {
			c.hint(o.Pos, o.Name+" is not consumed", "a "+o.Type.String()+consumeHint)
		}
	}
	// Their scope is over, so the branches around it must not compare them.
	for _, o := range s.names {
		delete(c.consumed, o)
	}
}

// leaveScopes is checkScopeExit for a statement that jumps out of every scope
// inside stop: a return, a break or a continue.
func (c *checker) leaveScopes(pos token.Position, scope, stop *Scope) {
	if !c.consumed.left() {
		for _, o := range c.liveIn(scope, stop) {
			c.hint(pos, o.Name+" is not consumed on this path", "a "+o.Type.String()+consumeHint)
		}
	}
	c.leave(pos)
}

// joinBranches enforces L4 across the arms of an if or a match.
//
// "Every branch of an `if` or `match` MUST leave the same set of linear bindings
// live. Consuming a qubit in one arm but not another is an error."
//
// before is the state on entry; after holds one state per branch, and labels
// names them for the diagnostic.
func (c *checker) joinBranches(pos token.Position, before linearState, after []linearState, labels []string) {
	// Only the branches that reach the statement after this one have to agree.
	var reached []linearState
	var names []string
	for i, st := range after {
		if !st.left() {
			reached, names = append(reached, st), append(names, labels[i])
		}
	}
	if len(reached) == 0 {
		if len(after) > 0 {
			c.restoreLinear(after[0])
		}
		return
	}
	c.joinReached(pos, before, reached, names)
}

func (c *checker) joinReached(pos token.Position, before linearState, after []linearState, labels []string) {
	// Collect every binding some branch consumed but another did not.
	disagreed := map[*Object]bool{}
	for _, o := range trackedIn(before, after) {
		consumedIn := 0
		for _, st := range after {
			if _, ok := st[o]; ok {
				consumedIn++
			}
		}
		if consumedIn != 0 && consumedIn != len(after) {
			disagreed[o] = true
		}
	}

	var names []*Object
	for o := range disagreed {
		names = append(names, o)
	}
	sort.Slice(names, func(i, j int) bool { return names[i].Pos.Offset < names[j].Pos.Offset })

	for _, o := range names {
		var consuming, leaving []string
		for i, st := range after {
			if _, ok := st[o]; ok {
				consuming = append(consuming, labels[i])
			} else {
				leaving = append(leaving, labels[i])
			}
		}
		c.hint(pos,
			"branches disagree about "+o.Name+": consumed in "+joinNames(consuming)+
				", still live in "+joinNames(leaving),
			"every branch must leave the same linear bindings live (rule L4)")
	}

	// Merge conservatively: anything consumed on any path is treated as
	// consumed, so a disagreement produces one diagnostic rather than two.
	merged := linearState{}
	for _, st := range after {
		for o, at := range st {
			if _, ok := merged[o]; !ok {
				merged[o] = at
			}
		}
	}
	c.restoreLinear(merged)
}

// trackedIn returns every linear binding any branch touched.
func trackedIn(before linearState, after []linearState) []*Object {
	seen := map[*Object]bool{}
	var out []*Object
	for _, st := range after {
		for o := range st {
			if _, already := before[o]; already {
				continue // consumed before the branch; not the branch's doing
			}
			if !seen[o] {
				seen[o] = true
				out = append(out, o)
			}
		}
	}
	return out
}

// checkLoopBody enforces L6.
//
// "A `while` or `for` body MUST NOT consume a linear binding declared outside
// it, since the body runs an unknown number of times."
func (c *checker) checkLoopBody(pos token.Position, before linearState) {
	if c.consumed.left() {
		return // it does not run again, and what it left was checked there
	}
	var offenders []*Object
	for o := range c.consumed {
		if _, wasConsumed := before[o]; wasConsumed {
			continue
		}
		if !c.declaredInCurrentLoop[o] {
			offenders = append(offenders, o)
		}
	}
	sort.Slice(offenders, func(i, j int) bool { return offenders[i].Pos.Offset < offenders[j].Pos.Offset })

	for _, o := range offenders {
		c.hint(pos,
			o.Name+" is consumed inside a loop, but declared outside it",
			"the body runs an unknown number of times, so it would be consumed more than once (rule L6)")
		// Treat it as consumed from here, so scope exit does not report the
		// same mistake a second time as "not consumed".
		before[o] = pos
	}
}

// checkDroppedLinear reports a call whose linear result nobody binds.
//
// Rule L1 counts the value, not the name: a `qubit` returned into a statement
// context has been produced and never consumed, which is the same error as
// letting a binding fall out of scope. There is no implicit discard — chapter 08
// requires `discard` to be written.
func (c *checker) checkDroppedLinear(call *ast.CallExpr, results []types.Type) {
	for _, r := range results {
		if !types.IsLinear(r) {
			continue
		}
		c.hint(call.Pos(),
			"the "+r.String()+" returned by "+calleeName(call.Fun)+" is not consumed",
			"bind it and consume it; a linear value going out of scope is never an implicit discard")
		return
	}
}

// checkNoLinearCapture enforces L5 for closures.
//
// "A closure MUST NOT capture a linear value. A spawn'd call MUST NOT be passed
// one. Both would make single-use unverifiable."
func (c *checker) checkNoLinearCapture(scope *Scope, lit *ast.FuncLit) {
	ast.Inspect(lit.Body, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		if !ok {
			return true
		}
		o := c.info.Uses[id]
		if o == nil || o.Kind != Var || !types.IsLinear(o.Type) {
			return true
		}
		// A binding declared inside the literal is not a capture.
		if _, inner := scope.LookupParent(o.Name); inner == nil {
			return true
		}
		if o != c.outerBinding(scope, o.Name) {
			return true
		}
		c.hint(id.Pos(),
			"a closure cannot capture "+id.Name+", which is linear",
			"single use cannot be verified across a closure's lifetime (rule L5)")
		if _, already := c.consumed[o]; !already {
			c.consumed[o] = id.Pos() // say it once, not again at the end of the scope
		}
		return true
	})
}

// outerBinding resolves a name in the scope enclosing a function literal.
func (c *checker) outerBinding(scope *Scope, name string) *Object {
	o, _ := scope.LookupParent(name)
	return o
}

// checkNoLinearSpawn enforces the other half of L5.
func (c *checker) checkNoLinearSpawn(scope *Scope, call ast.Expr) {
	x, ok := call.(*ast.CallExpr)
	if !ok {
		return
	}
	args := x.Args
	if sel, ok := unparen(x.Fun).(*ast.SelectorExpr); ok && c.methodOf(sel) != nil {
		args = append([]ast.Expr{sel.X}, args...)
	}
	for _, a := range args {
		t := c.info.TypeOf(a)
		if !types.IsLinear(t) {
			continue
		}
		what := "a " + t.String()
		if id, ok := unparen(a).(*ast.Ident); ok {
			what = id.Name
		}
		c.hint(a.Pos(),
			"a spawned call cannot be passed "+what+", which is linear",
			"the task outlives this scope, so single use cannot be verified (rule L5)")
	}
}
