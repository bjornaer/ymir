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
		c.ident(x)
		return
	case *ast.SelectorExpr:
		if _, i := c.field(x); i >= 0 {
			c.place(x.X)
			c.emit(OpGetField, int32(i), x.Sel.Pos())
			return
		}
	case *ast.IndexExpr:
		if c.indexable(x) {
			c.place(x.X)
			c.expr(x.Index)
			c.emit(OpIndex, 0, x.Rbrack)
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
	if _, i := c.field(x); i >= 0 {
		c.place(x.X)
		c.emit(OpGetField, int32(i), x.Sel.Pos())
		c.copyIfStruct(c.typeOf(x), x.Sel.Pos())
		return
	}
	// A method named without being called is a function value, which arrives
	// with closures.
	c.unsupported(x.Pos(), "a method value")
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
// order). A `mut` parameter gets the caller's object uncopied, which is what
// makes it a reference; any other gets a copy.
func (c *compiler) args(fn int, args []ast.Expr) {
	muts := c.muts[fn]
	for i, a := range args {
		if i < len(muts) && muts[i] {
			c.place(a)
		} else {
			c.expr(a)
		}
	}
}

// checkMutParams reports a `mut` parameter the VM cannot yet honour.
//
// A mut struct is a reference by sharing its object. A mut array shares its
// storage, which covers element writes and append; rebinding it is refused
// where it is written (assignIdent). A mut int or enum would need a reference
// to the caller's *binding*, which does not exist yet; compiling it as a copy
// would silently drop the caller's update.
func (c *compiler) checkMutParams(d *ast.FuncDecl) {
	ps := d.Params
	if d.Recv != nil {
		ps = append([]*ast.Param{d.Recv}, ps...)
	}
	for _, p := range ps {
		if !p.Mut {
			continue
		}
		o := c.info.ObjectOf(p.Name)
		if o == nil {
			continue
		}
		if _, isArr := o.Type.(*types.Array); !isArr && structOf(o.Type) == nil {
			c.unsupported(p.Name.Pos(), "a `mut` parameter that is not a struct or an array")
		}
	}
}

// mentionsStruct reports whether rendering a value of type t could reach a
// struct. str() of a struct is not specified (R11 covers enums only), so the
// compiler refuses rather than inventing an output format.
func mentionsStruct(t types.Type, seen map[*types.Named]bool) bool {
	n, ok := types.Underlying(t).(*types.Named)
	if !ok {
		return false
	}
	if n.Kind == types.Struct {
		return true
	}
	if seen[n] {
		return false
	}
	seen[n] = true
	for _, v := range n.Variants {
		for _, p := range v.Payload {
			if mentionsStruct(p, seen) {
				return true
			}
		}
	}
	return false
}

func (c *compiler) refuseStructRendering(args []ast.Expr) bool {
	for _, a := range args {
		if mentionsStruct(c.typeOf(a), map[*types.Named]bool{}) {
			c.errs.AddHint(a.Pos(),
				"rendering a struct is not specified",
				"R11 defines str() for enums only; see PLAN.md open questions")
			return true
		}
	}
	return false
}
