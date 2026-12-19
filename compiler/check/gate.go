package check

import (
	"github.com/bjornaer/ymir/compiler/ast"
	"github.com/bjornaer/ymir/compiler/token"
	"github.com/bjornaer/ymir/compiler/types"
)

// Gates. Chapter 08 §User-defined gates: a gate is restricted to unitary
// operations, which is what lets adjoint and controlled transform one.

// gateCombinator types `adjoint(g)` and `controlled(g)`, whose argument must
// name a gate. They are typed here rather than as calls because a function type
// does not say whether its function is a gate.
func (c *checker) gateCombinator(scope *Scope, x *ast.CallExpr, name string) []types.Type {
	invalid := []types.Type{types.Invalid}
	if len(x.Args) != 1 {
		c.wantArity(x, name, 1, c.argTypes(scope, x))
		return invalid
	}
	t := c.expr(scope, x.Args[0])
	if types.IsInvalid(t) {
		return invalid
	}
	sig, ok := t.(*types.Func)
	if !ok || !c.isGate(x.Args[0]) {
		c.hint(x.Args[0].Pos(), name+" needs the name of a gate",
			"only a `gate` declaration is known to be unitary, not a function or a value holding one")
		if !ok {
			return invalid
		}
	}
	if name == "controlled" {
		sig = &types.Func{
			Params: append([]types.Type{types.QubitType}, sig.Params...),
			Mut:    append([]bool{true}, sig.Mut...),
		}
	}
	return []types.Type{sig}
}

// isGate reports whether an expression names a gate, or is a combinator applied
// to one.
func (c *checker) isGate(e ast.Expr) bool {
	var id *ast.Ident
	switch x := unparen(e).(type) {
	case *ast.Ident:
		id = x
	case *ast.SelectorExpr:
		id = x.Sel
	case *ast.CallExpr:
		return c.isCombinator(x)
	default:
		return false
	}
	d := c.funcs[c.info.Uses[id]]
	return d != nil && d.IsGate
}

func (c *checker) isCombinator(x *ast.CallExpr) bool {
	id, ok := unparen(x.Fun).(*ast.Ident)
	if !ok {
		return false
	}
	o := c.info.Uses[id]
	return o != nil && o.Kind == Builtin && (id.Name == "adjoint" || id.Name == "controlled")
}

// notInGate names the builtins with an effect a gate must not have.
var notInGate = map[string]bool{
	"print": true, "panic": true, "close": true, "make_chan": true,
	"measure": true, "measure_all": true, "reset": true, "discard": true,
}

// checkGate enforces the restriction on a gate whose body has been typed.
//
// It is a list of what is allowed, not an analysis of what is harmful: calls go
// to gates, to stdlib.math and to builtins without effects. An ordinary function
// is refused whatever it does, so that changing its body cannot break a gate in
// another module.
func (c *checker) checkGate(d *ast.FuncDecl) {
	if !d.IsGate {
		return
	}
	if d.Name.Name == "main" {
		c.errorf(d.Name.Pos(), "main must be a function, not a gate")
	}
	for i, p := range d.Params {
		t := c.sigs[d].Params[i]
		switch {
		case types.IsLinear(t) && !p.Mut:
			c.hint(p.Pos(), "a gate borrows its qubits, so "+p.Name.Name+" must be `mut`",
				"write "+p.Name.Name+": mut "+t.String())
		case !types.IsLinear(t) && p.Mut:
			c.hint(p.Pos(), "a gate cannot write to a classical argument, so "+p.Name.Name+" must not be `mut`",
				"adjoint could not undo the write")
		}
	}
	if c.module == "stdlib.quantum" {
		return // the gates every other one is made of
	}

	deny := func(pos token.Position, what string) {
		c.hint(pos, "a gate cannot "+what,
			"its body must be unitary, so that adjoint and controlled can be derived from it")
	}
	ast.Inspect(d.Body, func(n ast.Node) bool {
		if e, ok := n.(ast.Expr); ok {
			if t := c.info.Types[e]; t != nil && types.Identical(types.Underlying(t), types.BitEnum) {
				c.hint(e.Pos(), "a gate cannot depend on a measurement outcome",
					"match on the outcome in a function, and apply the gate in an arm")
				return false
			}
		}
		switch x := n.(type) {
		case *ast.Ident:
			if o := c.info.Uses[x].Origin(); c.isModuleVar(o) {
				deny(x.Pos(), "use the module-level var "+x.Name)
			}
		case *ast.FuncLit:
			deny(x.Pos(), "contain a function literal")
			return false
		case *ast.SpawnStmt:
			deny(x.Pos(), "spawn a task")
			return false
		case *ast.SendStmt:
			deny(x.Pos(), "use a channel")
		case *ast.SelectStmt:
			deny(x.Pos(), "use a channel")
			return false
		case *ast.UnaryExpr:
			if x.Op == token.CHAN_OP {
				deny(x.Pos(), "use a channel")
			}
		case *ast.RangeStmt:
			switch c.info.TypeOf(x.X).(type) {
			case *types.Chan:
				deny(x.X.Pos(), "use a channel")
			case *types.Map:
				deny(x.X.Pos(), "range over a map, whose order differs from one run to the next")
			}
		case *ast.CallExpr:
			if what := c.notUnitary(x); what != "" {
				deny(x.Pos(), what)
			}
		}
		return true
	})
}

// notUnitary says what is wrong with a call in a gate body, or "".
func (c *checker) notUnitary(x *ast.CallExpr) string {
	if c.isGate(x.Fun) || c.isCombinator(x) {
		return ""
	}
	var o *Object
	switch fun := unparen(x.Fun).(type) {
	case *ast.Ident:
		o = c.info.Uses[fun]
		if o == nil {
			return "" // undefined, and reported
		}
		switch o.Kind {
		case EnumVariant:
			return ""
		case TypeName:
			if fun.Name == "qubit" {
				return "allocate a qubit"
			}
			return "" // a conversion
		case Builtin:
			if notInGate[fun.Name] {
				return "call " + fun.Name
			}
			return ""
		}
	case *ast.SelectorExpr:
		o = c.info.Uses[fun.Sel]
		if o == nil && c.methodOf(fun) == nil {
			return "" // a qualified variant
		}
		if m := c.modules["stdlib.math"]; o != nil && m != nil && m.Lookup(o.Name) == o {
			return ""
		}
	case *ast.IndexExpr:
		if id, ok := fun.X.(*ast.Ident); ok && id.Name == "qreg" {
			return "allocate a register"
		}
	}
	return "call " + calleeName(x.Fun) + ", which is not a gate"
}
