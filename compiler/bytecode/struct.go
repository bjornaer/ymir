package bytecode

import (
	"strconv"
	"strings"

	"github.com/bjornaer/ymir/compiler/ast"
	"github.com/bjornaer/ymir/compiler/token"
	"github.com/bjornaer/ymir/compiler/types"
)

// Structs and methods. Chapter 02 §Structs, chapter 03 §Parameter passing.
//
// "Value semantics: assignment copies." The mechanism is described on
// OpMakeStruct: every struct object has exactly one owning place, reads copy,
// and assignment into a struct place overwrites in place.

// structOf returns the struct type t denotes, or nil. A ?Point is not a
// struct place: it may hold nil, so there is no object to overwrite.
func structOf(t types.Type) *types.Named {
	n, ok := t.(*types.Named)
	if !ok || n.Kind != types.Struct {
		return nil
	}
	return n
}

// holdsStruct reports whether a value of type t may be a struct object that a
// read must copy — a struct, or a nullable one.
func holdsStruct(t types.Type) bool { return structOf(types.Underlying(t)) != nil }

// runtimeStruct interns a struct type's runtime description.
func (c *compiler) runtimeStruct(n *types.Named) *Struct {
	if s, ok := c.structs[n]; ok {
		return s
	}
	s := &Struct{Name: n.Name}
	for _, f := range n.Fields {
		s.Fields = append(s.Fields, f.Name)
	}
	c.structs[n] = s
	return s
}

// literal interns a construction shape and returns its index.
func (c *compiler) literal(n *types.Named, order []int) int32 {
	parts := make([]string, len(order))
	for i, o := range order {
		parts[i] = strconv.Itoa(o)
	}
	key := n.Key() + "{" + strings.Join(parts, ",") + "}"
	if i, ok := c.literals[key]; ok {
		return i
	}
	i := int32(len(c.program.Literals))
	c.program.Literals = append(c.program.Literals, &Literal{Struct: c.runtimeStruct(n), Order: order})
	c.literals[key] = i
	return i
}

func fieldIndex(n *types.Named, name string) int {
	for i, f := range n.Fields {
		if f.Name == name {
			return i
		}
	}
	return -1
}

// structLit compiles `Point{x: 1, y: 2}`. Fields are evaluated in the order
// written — chapter 04 §Evaluation order is left to right everywhere it speaks
// — and stored in declaration order.
func (c *compiler) structLit(x *ast.StructLit) {
	n := structOf(c.typeOf(x))
	if n == nil {
		c.errs.Addf(x.Pos(), "internal: a struct literal the checker did not type as a struct")
		return
	}
	order := make([]int, len(x.Fields))
	for i, f := range x.Fields {
		order[i] = fieldIndex(n, f.Name.Name)
		c.expr(f.Value)
	}
	c.emit(OpMakeStruct, c.literal(n, order), x.Pos())
}

// zeroStruct pushes a struct whose every field is its zero value (chapter 02
// §Zero values: "struct is field-wise zero").
func (c *compiler) zeroStruct(n *types.Named, pos token.Position) {
	order := make([]int, len(n.Fields))
	for i, f := range n.Fields {
		order[i] = i
		c.zero(f.Type, pos)
	}
	c.emit(OpMakeStruct, c.literal(n, order), pos)
}

// field returns the struct and field index a selector reads, or nil when it is
// not a field access.
func (c *compiler) field(x *ast.SelectorExpr) (*types.Named, int) {
	n := structOf(types.Underlying(c.typeOf(x.X)))
	if n == nil {
		return nil, -1
	}
	i := fieldIndex(n, x.Sel.Name)
	if i < 0 {
		return nil, -1
	}
	return n, i
}

// place loads the object a place holds without copying it: the operand of a
// field write, the base of a field read, or a `mut` argument. Anything that is
// not a place is an ordinary value, already fresh.
func (c *compiler) place(e ast.Expr) {
	switch x := e.(type) {
	case *ast.ParenExpr:
		c.place(x.X)
		return
	case *ast.Ident:
		c.loadVar(x)
		return
	case *ast.SelectorExpr:
		if _, i := c.field(x); i >= 0 {
			c.place(x.X)
			c.emit(OpGetField, int32(i), x.Sel.Pos())
			return
		}
	case *ast.IndexExpr:
		if c.indexPlace(x) {
			return
		}
	}
	c.expr(e)
}

// selector compiles a selector in value position: a qualified enum variant, or
// a field read, copied when the field holds a struct.
func (c *compiler) selector(x *ast.SelectorExpr) {
	if e := c.qualifiedVariant(x); e != nil {
		c.makeEnum(e, x.Sel.Name, nil, x.Sel.Pos())
		return
	}
	if c.info.Uses[x.Sel] != nil {
		c.loadVar(x.Sel) // a constant or a function of another module
		return
	}
	if _, i := c.field(x); i >= 0 {
		c.place(x.X)
		c.emit(OpGetField, int32(i), x.Sel.Pos())
		c.copyIfStruct(c.typeOf(x), x.Sel.Pos())
		return
	}
	// A method named without being called: a function value holding a copy of
	// the receiver. The checker has refused a `mut` receiver here.
	if recv, ok := c.typeOf(x.X).(*types.Named); ok {
		if idx, ok := c.methodIdx[methodKey{recv, x.Sel.Name}]; ok {
			c.expr(x.X)
			c.emit(OpBindMethod, int32(idx), x.Sel.Pos())
			return
		}
	}
	c.unsupported(x.Pos(), "this selector")
}

func (c *compiler) copyIfStruct(t types.Type, pos token.Position) {
	if holdsStruct(t) {
		c.emit(OpCopy, 0, pos)
	}
}

// assignField compiles `p.x = e`.
func (c *compiler) assignField(lhs *ast.SelectorExpr, rhs ast.Expr, at token.Position) {
	n, i := c.field(lhs)
	if n == nil {
		c.unsupported(lhs.Pos(), "assigning to this target")
		return
	}
	if structOf(n.Fields[i].Type) != nil {
		c.place(lhs)
		c.expr(rhs)
		c.emit(OpOverwrite, 0, at)
		return
	}
	c.place(lhs.X)
	c.expr(rhs)
	c.emit(OpSetField, int32(i), at)
}

// ---------------------------------------------------------------------------
// Methods

type methodKey struct {
	recv *types.Named
	name string
}

// methodCall compiles `recv.m(args)`, reporting ok=false when the selector is
// not a method.
//
// "A receiver marked mut receives a mutable reference; otherwise it receives a
// copy" (chapter 02 §Structs). Methods are not virtual, so the callee is fixed
// here by the receiver's static type.
func (c *compiler) methodCall(x *ast.CallExpr, sel *ast.SelectorExpr) (int, bool) {
	recv, ok := types.Underlying(c.typeOf(sel.X)).(*types.Named)
	if !ok {
		return 0, false
	}
	idx, ok := c.methodIdx[methodKey{recv, sel.Sel.Name}]
	if !ok {
		return 0, false
	}
	c.args(idx, append([]ast.Expr{sel.X}, x.Args...))
	c.emit(OpCall, int32(idx), sel.Sel.Pos())
	return c.program.Funcs[idx].Results, true
}

// args pushes a call's arguments left to right (chapter 04 §Evaluation
// order): a reference to the caller's place for a `mut` parameter, and a copy
// for any other.
func (c *compiler) args(fn int, args []ast.Expr) {
	muts := c.muts[fn]
	mut := func(i int) bool { return i < len(muts) && muts[i] }
	for i, a := range args {
		if mut(i) {
			c.borrow(a)
		} else {
			c.expr(a)
		}
	}
	c.distinct(args, mut)
}

// borrow pushes what a `mut` parameter receives. A struct is its own object,
// uncopied, and a linear value is a handle no code can replace; anything else needs a reference to the place that holds it. The
// checker has required the argument to be a place of exactly the parameter's
// type, so both sides agree on which it is.
func (c *compiler) borrow(e ast.Expr) {
	if t := c.typeOf(e); structOf(t) != nil || types.IsLinear(t) {
		c.place(e)
		return
	}
	switch x := e.(type) {
	case *ast.ParenExpr:
		c.borrow(x.X)
		return
	case *ast.Ident:
		o := c.info.ObjectOf(x).Origin()
		if i, ok := c.upvals[o]; ok {
			c.emit(OpGetUpvalBox, i, x.Pos())
			return
		}
		if slot, ok := c.resolveLocal(x); ok {
			if c.boxed[o] {
				c.emit(OpGetLocal, slot, x.Pos()) // already a cell or a reference
			} else {
				c.emit(OpRefLocal, slot, x.Pos())
			}
			return
		}
		if slot, ok := c.globals[o]; ok {
			c.emit(OpRefGlobal, slot, x.Pos())
			return
		}
	case *ast.SelectorExpr:
		if _, i := c.field(x); i >= 0 {
			c.place(x.X)
			c.emit(OpRefField, int32(i), x.Sel.Pos())
			return
		}
	case *ast.IndexExpr:
		c.place(x.X)
		c.expr(x.Index)
		c.emit(OpRefIndex, 0, x.Rbrack)
		return
	}
	c.errs.Addf(e.Pos(), "internal: a `mut` argument that is not a place")
}

// isRef reports whether a parameter's slot holds a reference (see borrow).
func (c *compiler) isRef(p *ast.Param) bool {
	o := c.info.ObjectOf(p.Name)
	return p.Mut && o != nil && structOf(o.Type) == nil && !types.IsLinear(o.Type)
}

// markRefs makes every use of a reference parameter go through it, exactly as
// a use of a boxed binding goes through its cell.
func (c *compiler) markRefs(ps []*ast.Param) {
	for _, p := range ps {
		if c.isRef(p) {
			c.boxed[c.info.ObjectOf(p.Name)] = true
		}
	}
}
