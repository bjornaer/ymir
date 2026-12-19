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
	if _, ok := c.typeOf(x).(*types.Matrix); ok {
		c.matrixLit(x)
		return
	}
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

// container returns what an indexing expression indexes: an array, a map, or
// a string (chapter 04 §Indexing and selection). Anything else is nil.
func (c *compiler) container(x *ast.IndexExpr) types.Type {
	switch t := types.Underlying(c.typeOf(x.X)).(type) {
	case *types.Array, *types.Map, *types.QReg:
		return t
	case *types.Basic:
		if t.Kind == types.KindString {
			return t
		}
	}
	return nil
}

// indexPlace loads an element without copying it: the base of a field write,
// or a `mut` argument. A string's byte is never a place.
func (c *compiler) indexPlace(x *ast.IndexExpr) bool {
	switch c.container(x).(type) {
	case *types.Array, *types.QReg:
		c.place(x.X)
		c.expr(x.Index)
		c.emit(OpIndex, 0, x.Rbrack)
		return true
	case *types.Map:
		c.place(x.X)
		c.expr(x.Index)
		c.emit(OpMapGet, 0, x.Rbrack)
		return true
	}
	return false
}

// index compiles `xs[i]`, `m[k]`, and `s[i]` in value position.
//
// A string index yields the byte as an int (chapter 02 §string); a single-value
// map index panics on an absent key (chapter 02 §map[K, V]).
func (c *compiler) index(x *ast.IndexExpr) {
	switch c.container(x).(type) {
	case nil:
		c.unsupported(x.Pos(), "indexing a "+c.typeOf(x.X).String())
	case *types.Basic:
		c.expr(x.X)
		c.expr(x.Index)
		c.emit(OpIndex, 0, x.Rbrack)
	default:
		c.indexPlace(x)
		c.copyIfStruct(c.typeOf(x), x.Rbrack)
	}
}

// assignIndex compiles `xs[i] = e` and `m[k] = e`.
func (c *compiler) assignIndex(lhs *ast.IndexExpr, rhs ast.Expr, at token.Position) {
	switch c.container(lhs).(type) {
	case *types.Map:
		// The VM overwrites a struct already stored under the key, so the
		// element keeps its identity as an array element does.
		c.place(lhs.X)
		c.expr(lhs.Index)
		c.expr(rhs)
		c.emit(OpMapSet, 0, at)
		return
	case *types.Array:
	default:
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

// arrayBuiltin compiles len, append, copy, range, delete and chars, reporting
// false for any other name.
func (c *compiler) arrayBuiltin(name string, x *ast.CallExpr) (results int, ok bool) {
	switch name {
	case "len":
		t := types.Underlying(c.typeOf(x.Args[0]))
		switch t.(type) {
		case *types.Array, *types.Map, *types.QReg:
		default:
			if !types.Identical(t, types.String) {
				c.unsupported(x.Pos(), "len of a "+t.String())
				return 1, true
			}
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
		case *types.Array, *types.Map:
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

	case "delete":
		c.place(x.Args[0])
		c.expr(x.Args[1])
		c.emit(OpMapDelete, 0, x.Fun.Pos())
		return 0, true

	case "chars":
		c.expr(x.Args[0])
		c.emit(OpChars, 0, x.Fun.Pos())
		return 1, true

	case "enumerate":
		c.expr(x.Args[0])
		c.emit(OpEnumerate, 0, x.Fun.Pos())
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

// rangeStmt compiles the range form of `for` (chapter 05 §for):
//
//	for x in xs                  over array[T]
//	for b in s                   over a string, byte by byte
//	for k in m                   over map[K, V], keys only
//	for i, x in enumerate(xs)    over array[tuple[int, T]], spread across the names
//	for k, v in m                over map[K, V]
//	for v in ch                  over chan[T], until closed (rangeChan)
//
// Each but the last is lowered to a loop over one or more hidden arrays of equal length, the
// i-th name bound to the i-th array's element:
//
//	<sources>     hidden locals s0, s1...
//	Const 0       hidden local i
//	top:  i < len(s0), else -> end
//	      name_j := s_j[i]  (copied if a struct), <body>
//	next: i = i + 1; Jump top
//	end:
//
// A map yields its keys and its values as two arrays taken when the loop
// starts (OpMapEntries). `range(...)` is an array like any other.
func (c *compiler) rangeStmt(x *ast.RangeStmt) {
	over := types.Underlying(c.typeOf(x.X))
	if _, ok := over.(*types.Chan); ok {
		c.rangeChan(x)
		return
	}
	sources := 0
	unpack := false // each element is a tuple spread across the names
	isString := false
	switch t := over.(type) {
	case *types.Array:
		sources = 1
		if tup, ok := t.Elem.(*types.Tuple); ok && len(x.Names) > 1 && len(tup.Elems) == len(x.Names) {
			// `for i, x in enumerate(xs)`: enumerate is an array of pairs.
			unpack = true
		}
	case *types.Map:
		// Two names bind key and value; one binds the key (R16). Either way
		// the loop walks a snapshot taken now (R17).
		sources = len(x.Names)
		if sources != 1 && sources != 2 {
			sources = 2
		}
	case *types.Basic:
		if t.Kind == types.KindString {
			// "for b in s yields its bytes as int, consistent with s[i]" (R16).
			sources, isString = 1, true
		}
	}
	if sources == 0 || (len(x.Names) != sources && !unpack) {
		c.unsupported(x.Pos(), "this form of `for`-in")
		return
	}

	c.beginScope()
	c.expr(x.X)
	if isString {
		c.emit(OpBytes, 0, x.Keyword)
	}
	if _, isMap := over.(*types.Map); isMap {
		c.emit(OpMapEntries, 0, x.Keyword)
		if sources == 1 {
			c.emit(OpPop, 0, x.Keyword) // the values; only the keys are bound
		}
	}
	src := make([]int32, sources)
	for j := range src {
		src[j] = c.addLocal("", nil)
	}
	c.constant(Const{Kind: ConstInt}, x.Keyword)
	i := c.addLocal("", nil)

	top := c.fn.Chunk.Len()
	c.emit(OpGetLocal, i, x.Keyword)
	c.emit(OpGetLocal, src[0], x.Keyword)
	c.emit(OpLen, 0, x.Keyword)
	c.emit(OpLtInt, 0, x.Keyword)
	toEnd := c.emit(OpJumpIfFalse, -1, x.Keyword)

	c.loops = append(c.loops, &loop{start: top, locals: len(c.locals)})
	c.beginScope()
	for j, name := range x.Names {
		if unpack {
			c.emit(OpGetLocal, src[0], x.Keyword)
			c.emit(OpGetLocal, i, x.Keyword)
			c.emit(OpIndex, 0, x.Keyword)
			c.emit(OpTupleGet, int32(j), x.Keyword)
		} else {
			c.emit(OpGetLocal, src[j], x.Keyword)
			c.emit(OpGetLocal, i, x.Keyword)
			c.emit(OpIndex, 0, x.Keyword)
		}
		if o := c.info.ObjectOf(name); o != nil {
			c.copyIfStruct(o.Type, x.Keyword)
		}
		c.declareLocal(name)
	}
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

// mapLit compiles `{k: v, ...}`, including the empty `{}` whose type comes
// from the annotation it is assigned to.
func (c *compiler) mapLit(x *ast.MapLit) {
	if _, ok := c.typeOf(x).(*types.Map); !ok {
		c.errs.Addf(x.Pos(), "internal: a map literal the checker did not type as a map")
		return
	}
	for _, e := range x.Entries {
		c.expr(e.Key)
		c.expr(e.Value)
	}
	c.emit(OpMakeMap, int32(len(x.Entries)), x.Pos())
}

// mapLookup compiles the two-value form `v, ok := m[k]`, reporting false when
// the expression is not a map index. An absent key yields the zero value of V
// (chapter 04 §Indexing and selection: "ok is false if absent").
func (c *compiler) mapLookup(e ast.Expr) bool {
	x, ok := e.(*ast.IndexExpr)
	if !ok {
		return false
	}
	m, ok := c.container(x).(*types.Map)
	if !ok {
		return false
	}
	if !types.HasZeroValue(m.Value) {
		c.errs.AddHint(x.Pos(),
			"the two-value form on a map of "+m.Value.String()+" is not specified",
			m.Value.String()+" has no zero value to yield for an absent key; open question Q22 in PLAN.md")
		return true
	}
	c.place(x.X)
	c.expr(x.Index)
	c.zero(m.Value, x.Rbrack)
	c.emit(OpMapLookup, 0, x.Rbrack)
	c.copyIfStruct(m.Value, x.Rbrack)
	return true
}
