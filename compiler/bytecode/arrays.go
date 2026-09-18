package bytecode

import (
	"github.com/bjornaer/ymir/compiler/ast"
	"github.com/bjornaer/ymir/compiler/token"
	"github.com/bjornaer/ymir/compiler/types"
)

// Arrays, indexing, and `for`-in. Chapter 02 §array[T], chapter 04 §Indexing
// and selection, chapter 05 §for.
//
// An array has reference semantics, so an array value is a pointer to shared
// storage and needs none of the copying structs do. Its elements are places,
// though: a struct element is owned by its storage slot, read out by copy and
// assigned by overwrite, exactly like a struct field.

func (c *compiler) arrayLit(x *ast.ArrayLit) {
	if _, ok := c.typeOf(x).(*types.Array); !ok {
		// A rectangular float or complex literal is a matrix (chapter 04
		// §Composite literals), which is not an array.
		c.unsupported(x.Pos(), "a "+c.typeOf(x).String()+" literal")
		return
	}
	for _, e := range x.Elements {
		c.expr(e)
	}
	c.emit(OpMakeArray, int32(len(x.Elements)), x.Pos())
}

// indexable reports whether an indexing expression is one this compiler
// handles: an array. Strings and maps are indexed too, by other rules.
func (c *compiler) indexable(x *ast.IndexExpr) bool {
	_, ok := types.Underlying(c.typeOf(x.X)).(*types.Array)
	return ok
}

// index compiles `xs[i]` in value position.
func (c *compiler) index(x *ast.IndexExpr) {
	if !c.indexable(x) {
		c.unsupported(x.Pos(), "indexing a "+c.typeOf(x.X).String())
		return
	}
	c.place(x.X)
	c.expr(x.Index)
	c.emit(OpIndex, 0, x.Rbrack)
	c.copyIfStruct(c.typeOf(x), x.Rbrack)
}

// assignIndex compiles `xs[i] = e`.
func (c *compiler) assignIndex(lhs *ast.IndexExpr, rhs ast.Expr, at token.Position) {
	if !c.indexable(lhs) {
		c.unsupported(lhs.Pos(), "assigning to an element of a "+c.typeOf(lhs.X).String())
		return
	}
	if structOf(c.typeOf(lhs)) != nil {
		c.place(lhs)
		c.expr(rhs)
		c.emit(OpOverwrite, 0, at)
		return
	}
	c.place(lhs.X)
	c.expr(lhs.Index)
	c.expr(rhs)
	c.emit(OpSetIndex, 0, at)
}

// arrayBuiltin compiles len, append, copy and range, reporting false for any
// other name.
func (c *compiler) arrayBuiltin(name string, x *ast.CallExpr) (results int, ok bool) {
	switch name {
	case "len":
		t := types.Underlying(c.typeOf(x.Args[0]))
		if _, isArr := t.(*types.Array); !isArr && !types.Identical(t, types.String) {
			c.unsupported(x.Pos(), "len of a "+t.String())
			return 1, true
		}
		c.place(x.Args[0])
		c.emit(OpLen, 0, x.Fun.Pos())
		return 1, true

	case "append":
		// "append(xs, 4) # mutates xs in place" — through the storage every
		// reference shares.
		c.place(x.Args[0])
		c.expr(x.Args[1])
		c.emit(OpAppend, 0, x.Fun.Pos())
		return 0, true

	case "copy":
		switch t := types.Underlying(c.typeOf(x.Args[0])).(type) {
		case *types.Array:
		case *types.Named:
			if t.Kind != types.Struct {
				// An enum is immutable, so a copy is the value itself.
				c.expr(x.Args[0])
				return 1, true
			}
		case *types.Basic:
			c.expr(x.Args[0])
			return 1, true
		default:
			c.unsupported(x.Pos(), "copy of a "+t.String())
			return 1, true
		}
		c.place(x.Args[0])
		c.emit(OpClone, 0, x.Fun.Pos())
		return 1, true

	case "range":
		for _, a := range x.Args {
			c.expr(a)
		}
		c.emit(OpRange, int32(len(x.Args)), x.Fun.Pos())
		return 1, true
	}
	return 0, false
}

// rangeStmt compiles `for x in xs` over an array:
//
//	<xs>          hidden local a
//	Const 0       hidden local i
//	top:  i < len(a), else -> end
//	      x := a[i]  (copied if a struct), <body>
//	next: i = i + 1; Jump top
//	end:
//
// `range(...)` is an array like any other, so it needs no case of its own.
func (c *compiler) rangeStmt(x *ast.RangeStmt) {
	if _, ok := types.Underlying(c.typeOf(x.X)).(*types.Array); !ok || len(x.Names) != 1 {
		c.unsupported(x.Pos(), "this form of `for`-in")
		return
	}

	c.beginScope()
	c.expr(x.X)
	arr := c.addLocal("", nil)
	c.constant(Const{Kind: ConstInt}, x.Keyword)
	i := c.addLocal("", nil)

	top := c.fn.Chunk.Len()
	c.emit(OpGetLocal, i, x.Keyword)
	c.emit(OpGetLocal, arr, x.Keyword)
	c.emit(OpLen, 0, x.Keyword)
	c.emit(OpLtInt, 0, x.Keyword)
	toEnd := c.emit(OpJumpIfFalse, -1, x.Keyword)

	c.loops = append(c.loops, &loop{start: top, locals: len(c.locals)})
	c.beginScope()
	c.emit(OpGetLocal, arr, x.Keyword)
	c.emit(OpGetLocal, i, x.Keyword)
	c.emit(OpIndex, 0, x.Keyword)
	if o := c.info.ObjectOf(x.Names[0]); o != nil {
		c.copyIfStruct(o.Type, x.Keyword)
	}
	c.declareLocal(x.Names[0])
	c.block(x.Body)
	c.endScope(x.Body.Rbrace)
	l := c.loops[len(c.loops)-1]
	c.loops = c.loops[:len(c.loops)-1]

	next := int32(c.fn.Chunk.Len())
	for _, pc := range l.continues {
		c.fn.Chunk.Patch(pc, next)
	}
	c.emit(OpGetLocal, i, x.Keyword)
	c.constant(Const{Kind: ConstInt, I: 1}, x.Keyword)
	c.emit(OpAddInt, 0, x.Keyword)
	c.emit(OpSetLocal, i, x.Keyword)
	c.emit(OpJump, int32(top), x.Keyword)

	end := int32(c.fn.Chunk.Len())
	c.fn.Chunk.Patch(toEnd, end)
	for _, pc := range l.breaks {
		c.fn.Chunk.Patch(pc, end)
	}
	c.endScope(x.Body.Rbrace)
}
