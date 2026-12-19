package bytecode

import (
	"github.com/bjornaer/ymir/compiler/ast"
	"github.com/bjornaer/ymir/compiler/check"
	"github.com/bjornaer/ymir/compiler/token"
	"github.com/bjornaer/ymir/compiler/types"
)

// Enum values, `match`, and `try`.
//
// An error value is an enum value (R1), so these arrive together: nothing in
// chapter 06 can run until an enum can be built, tested, and taken apart.

// variantKey identifies a variant by its enum's identity, not its name. Two
// enums may share a variant name, and a union's match must tell them apart.
type variantKey struct {
	enum *types.Named
	name string
}

// variant interns a variant into Program.Variants and returns its index.
func (c *compiler) variant(e *types.Named, name string) int32 {
	k := variantKey{e, name}
	if i, ok := c.variants[k]; ok {
		return i
	}
	v := e.LookupVariant(name)
	arity := 0
	if v != nil {
		arity = len(v.Payload)
	}
	i := int32(len(c.program.Variants))
	c.program.Variants = append(c.program.Variants, &Variant{
		Enum:    e.Name,
		Name:    name,
		Arity:   arity,
		IsError: e == types.ErrorEnum,
	})
	c.variants[k] = i
	return i
}

// makeEnum compiles a variant construction: the payload arguments, then the
// instruction that wraps them.
func (c *compiler) makeEnum(e *types.Named, name string, args []ast.Expr, pos token.Position) {
	for _, a := range args {
		c.expr(a)
	}
	c.emit(OpMakeEnum, c.variant(e, name), pos)
}

// enumOf returns the enum a variant-denoting object constructs: an unqualified
// variant (check.EnumVariant) or an enum type name used as a qualifier.
func (c *compiler) enumOf(id *ast.Ident, kind check.ObjKind) *types.Named {
	o := c.info.ObjectOf(id)
	if o == nil || o.Kind != kind {
		return nil
	}
	n, ok := o.Type.(*types.Named)
	if !ok || n.Kind != types.Enum {
		return nil
	}
	return n
}

// qualifiedVariant recognizes `IOError.NotFound`, returning the enum when the
// selector's left side names an enum type.
func (c *compiler) qualifiedVariant(sel *ast.SelectorExpr) *types.Named {
	o := c.denoted(sel.X)
	if o == nil || o.Kind != check.TypeName {
		return nil
	}
	if n, ok := o.Type.(*types.Named); ok && n.Kind == types.Enum {
		return n
	}
	return nil
}

// denoted returns the object a name refers to, `area` or `geo.area`, or nil for
// any other expression.
func (c *compiler) denoted(e ast.Expr) *check.Object {
	switch x := e.(type) {
	case *ast.Ident:
		return c.info.ObjectOf(x)
	case *ast.SelectorExpr:
		return c.info.Uses[x.Sel] // recorded only for a member of a module
	}
	return nil
}

// ---------------------------------------------------------------------------
// match

// matchStmt compiles a match statement.
//
// The scrutinee is evaluated once into a hidden local. Each arm tests it and
// falls through to the next arm on a miss:
//
//	<scrutinee>                       hidden local s
//	GetLocal s; IsVariant V; JumpIfFalse next
//	GetLocal s; Payload i             one per bound name, which becomes its slot
//	<body>
//	Jump end
//	next: ...
//
// The checker has proved the arms exhaustive (chapter 05 §Exhaustiveness), so
// running past the last arm is a compiler bug and panics rather than silently
// continuing.
func (c *compiler) matchStmt(m *ast.MatchStmt) {
	members, _ := types.Members(types.Underlying(c.typeOf(m.X)))

	c.beginScope()
	c.expr(m.X)
	subj := c.addLocal("", nil)

	var ends []int
	exhaustiveByWildcard := false
	for _, arm := range m.Arms {
		p := arm.Pattern
		next := -1
		var e *types.Named // the enum a variant pattern names
		switch {
		case p.IsWildcard:
			exhaustiveByWildcard = true
		case p.IsNil:
			c.emit(OpGetLocal, subj, p.Pos())
			c.emit(OpNil, 0, p.Pos())
			c.emit(OpEq, 0, p.Pos())
			next = c.emit(OpJumpIfFalse, -1, p.Pos())
		default:
			e = c.patternEnum(p, members)
			if e == nil {
				c.errs.Addf(p.Pos(), "internal: the checker resolved this pattern but the compiler cannot")
				c.endScope(m.Rbrace)
				return
			}
			c.emit(OpGetLocal, subj, p.Pos())
			c.emit(OpIsVariant, c.variant(e, p.Variant.Name), p.Pos())
			next = c.emit(OpJumpIfFalse, -1, p.Pos())
		}

		// "Bindings introduced by a pattern are scoped to that arm."
		c.beginScope()
		for i, b := range p.Binds {
			if b == nil {
				continue // `_`
			}
			c.emit(OpGetLocal, subj, b.Pos())
			c.emit(OpPayload, int32(i), b.Pos())
			// A binding owns its struct; the enum's payload stays untouched.
			if v := e.LookupVariant(p.Variant.Name); v != nil && i < len(v.Payload) {
				c.copyIfStruct(v.Payload[i], b.Pos())
			}
			c.declareLocal(b)
		}
		c.stmt(arm.Body)
		c.endScope(arm.Body.End())

		if next < 0 {
			break // a `_` arm catches everything; later arms are unreachable
		}
		ends = append(ends, c.emit(OpJump, -1, p.Pos()))
		c.fn.Chunk.Patch(next, int32(c.fn.Chunk.Len()))
	}

	if !exhaustiveByWildcard {
		c.constant(Const{Kind: ConstString, S: "internal: no match arm matched"}, m.Keyword)
		c.emit(OpPanic, 0, m.Keyword)
	}
	for _, pc := range ends {
		c.fn.Chunk.Patch(pc, int32(c.fn.Chunk.Len()))
	}
	c.endScope(m.Rbrace)
}

// patternEnum works out which enum a variant pattern names, the same way the
// checker's resolvePattern does: a qualifier's choice is recorded in Uses, and an
// unqualified pattern is only legal against a single enum.
func (c *compiler) patternEnum(p *ast.Pattern, members []*types.Named) *types.Named {
	if p.Enum == nil {
		if len(members) == 1 {
			return members[0]
		}
		return nil
	}
	if o := c.info.Uses[p.Enum]; o != nil {
		e, _ := o.Type.(*types.Named)
		return e
	}
	return nil
}

// ---------------------------------------------------------------------------
// try

// tryExpr compiles `try f(...)` and returns how many values it leaves: the
// callee's results with the error position removed (chapter 06 §Propagation).
//
// On a non-nil error it returns from the enclosing function with that error in
// the error position and the zero value of every other result. Operands of an
// enclosing expression may still be on the stack at that point; Return
// discards the whole frame, so they go with it.
func (c *compiler) tryExpr(x *ast.TryExpr) int {
	call, ok := x.Call.(*ast.CallExpr)
	if !ok {
		c.unsupported(x.Pos(), "`try` on this expression")
		return 0
	}
	n := c.call(call)

	ok2 := c.emit(OpTryNil, -1, x.Keyword)
	others := c.results[:len(c.results)-1]
	for _, t := range others {
		c.zero(t, x.Keyword)
	}
	c.emit(OpRotate, int32(len(others)), x.Keyword)
	c.emit(OpReturn, int32(len(c.results)), x.Keyword)
	c.fn.Chunk.Patch(ok2, int32(c.fn.Chunk.Len()))

	return n - 1
}

// zero pushes the zero value of a type (chapter 02 §Zero values).
//
// The checker has already refused a type with none. The composite zeros arrive
// with their types; until then they are reported rather than faked as nil.
func (c *compiler) zero(t types.Type, pos token.Position) {
	if n := structOf(t); n != nil {
		c.zeroStruct(n, pos)
		return
	}
	switch x := t.(type) {
	case *types.Nullable:
		c.emit(OpNil, 0, pos)
		return
	case *types.Array:
		c.emit(OpMakeArray, 0, pos) // empty; a fresh one each time
		return
	case *types.Map:
		c.emit(OpMakeMap, 0, pos)
		return
	case *types.Tuple:
		for _, e := range x.Elems {
			c.zero(e, pos)
		}
		c.emit(OpMakeTuple, int32(len(x.Elems)), pos)
		return
	case *types.Matrix:
		c.constant(Const{Kind: ConstInt}, pos) // no columns
		c.emit(OpMakeMatrix, 0, pos)           // and no rows
		return
	case *types.Basic:
		switch x.Kind {
		case types.KindInt:
			c.constant(Const{Kind: ConstInt}, pos)
			return
		case types.KindFloat:
			c.constant(Const{Kind: ConstFloat}, pos)
			return
		case types.KindComplex:
			c.constant(Const{Kind: ConstComplex}, pos)
			return
		case types.KindString:
			c.constant(Const{Kind: ConstString}, pos)
			return
		case types.KindBool:
			c.emit(OpFalse, 0, pos)
			return
		}
	}
	c.unsupported(pos, "the zero value of "+t.String())
}
