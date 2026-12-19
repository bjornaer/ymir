package check

import (
	"github.com/bjornaer/ymir/compiler/ast"
	"github.com/bjornaer/ymir/compiler/token"
	"github.com/bjornaer/ymir/compiler/types"
)

// Builtin calls.
//
// Each is typed ad hoc rather than through a types.Func, because most are
// polymorphic in a way no Func can express: v1 has no user-facing generics
// (R33). `print` is variadic for the same reason, which
// chapter 04 calls a wart to be removed once generics land.

// measureResult is the result list of a consuming quantum operation.
func measureResult(name string) []types.Type {
	if name == "measure" {
		return []types.Type{types.BitEnum}
	}
	return nil // reset and discard release the qubit and yield nothing
}

func (c *checker) builtinCall(scope *Scope, x *ast.CallExpr, name string) []types.Type {
	if name == "adjoint" || name == "controlled" {
		return c.gateCombinator(scope, x, name)
	}
	var args []types.Type
	if name == "len" {
		for _, a := range x.Args {
			args = append(args, c.base(scope, a)) // a length is read, not taken
		}
	} else {
		args = c.argTypes(scope, x)
	}

	switch name {
	case "print":
		// Variadic over anything that may be read. A linear value may not be:
		// printing one would read it without consuming it.
		for i, a := range args {
			if types.IsLinear(a) {
				c.errorf(x.Args[i].Pos(), "cannot print %s, which is linear", a)
				continue
			}
			c.requireRenderable(x.Args[i].Pos(), a, "print")
		}
		return nil

	case "len":
		if !c.wantArity(x, "len", 1, args) {
			return []types.Type{types.Int}
		}
		switch args[0].(type) {
		case *types.Array, *types.Map, *types.QReg:
		default:
			if types.Identical(args[0], types.String) || types.IsInvalid(args[0]) {
				break
			}
			c.errorf(x.Args[0].Pos(), "len is defined on array, map, string and qreg, got %s", args[0])
		}
		return []types.Type{types.Int}

	case "append":
		// "append(xs, 4) # mutates xs in place" (chapter 02 §array), so it
		// yields nothing.
		if !c.wantArity(x, "append", 2, args) {
			return nil
		}
		arr, ok := args[0].(*types.Array)
		if !ok {
			if !types.IsInvalid(args[0]) {
				c.errorf(x.Args[0].Pos(), "append needs an array, got %s", args[0])
			}
			return nil
		}
		c.requireMutable(x.Args[0], "append to")
		c.assignableTo(x.Args[1].Pos(), args[1], arr.Elem, "the call to append")
		return nil

	case "copy":
		if !c.wantArity(x, "copy", 1, args) {
			return []types.Type{types.Invalid}
		}
		// "There is no copy(q) and no way to write one — copy is defined only
		// on unrestricted types" (chapter 08 §No-cloning).
		if types.IsLinear(args[0]) {
			c.hint(x.Args[0].Pos(),
				"copy is defined only on unrestricted types, and "+args[0].String()+" is linear",
				"this is the no-cloning theorem; there is no way to duplicate it")
			return []types.Type{types.Invalid}
		}
		return []types.Type{args[0]}

	case "delete":
		if !c.wantArity(x, "delete", 2, args) {
			return nil
		}
		m, ok := args[0].(*types.Map)
		if !ok {
			if !types.IsInvalid(args[0]) {
				c.errorf(x.Args[0].Pos(), "delete needs a map, got %s", args[0])
			}
			return nil
		}
		c.requireMutable(x.Args[0], "delete from")
		c.assignableTo(x.Args[1].Pos(), args[1], m.Key, "the call to delete")
		return nil

	case "chars":
		if !c.wantArity(x, "chars", 1, args) {
			return []types.Type{&types.Array{Elem: types.Int}}
		}
		if !types.IsInvalid(args[0]) && !types.Identical(args[0], types.String) {
			c.errorf(x.Args[0].Pos(), "chars needs a string, got %s", args[0])
		}
		return []types.Type{&types.Array{Elem: types.Int}}

	case "range":
		// range(a, b) and range(a, b, step). Chapter 05 §for shows both.
		if len(args) < 1 || len(args) > 3 {
			c.errorf(x.Rparen, "range takes 1 to 3 int arguments, got %d", len(args))
			return []types.Type{&types.Array{Elem: types.Int}}
		}
		for i, a := range args {
			if !types.IsInvalid(a) && !types.Identical(a, types.Int) {
				c.errorf(x.Args[i].Pos(), "range takes int arguments, got %s", a)
			}
		}
		return []types.Type{&types.Array{Elem: types.Int}}

	case "enumerate":
		if !c.wantArity(x, "enumerate", 1, args) {
			return []types.Type{types.Invalid}
		}
		arr, ok := args[0].(*types.Array)
		if !ok {
			if !types.IsInvalid(args[0]) {
				c.errorf(x.Args[0].Pos(), "enumerate needs an array, got %s", args[0])
			}
			return []types.Type{types.Invalid}
		}
		return []types.Type{&types.Array{Elem: &types.Tuple{Elems: []types.Type{types.Int, arr.Elem}}}}

	case "str":
		if !c.wantArity(x, "str", 1, args) {
			return []types.Type{types.String}
		}
		if types.IsLinear(args[0]) {
			c.errorf(x.Args[0].Pos(), "cannot convert %s to string, it is linear", args[0])
			return []types.Type{types.String}
		}
		c.requireRenderable(x.Args[0].Pos(), args[0], "str()")
		return []types.Type{types.String}

	case "panic":
		if !c.wantArity(x, "panic", 1, args) {
			return nil
		}
		if !types.IsInvalid(args[0]) && !types.Identical(args[0], types.String) {
			c.errorf(x.Args[0].Pos(), "panic takes a string message, got %s", args[0])
		}
		return nil

	case "Error":
		// "Error(s) is sugar for error.Msg(s)" (chapter 06).
		if !c.wantArity(x, "Error", 1, args) {
			return []types.Type{types.ErrorEnum}
		}
		if !types.IsInvalid(args[0]) && !types.Identical(args[0], types.String) {
			c.errorf(x.Args[0].Pos(), "Error takes a string message, got %s", args[0])
		}
		return []types.Type{types.ErrorEnum}

	case "close":
		if !c.wantArity(x, "close", 1, args) {
			return nil
		}
		if _, ok := args[0].(*types.Chan); !ok && !types.IsInvalid(args[0]) {
			c.errorf(x.Args[0].Pos(), "close needs a channel, got %s", args[0])
		}
		return nil

	case "real", "imag":
		if !c.wantArity(x, name, 1, args) {
			return []types.Type{types.Float}
		}
		if !types.IsInvalid(args[0]) && !types.Identical(args[0], types.Complex) {
			c.errorf(x.Args[0].Pos(), "%s needs a complex, got %s", name, args[0])
		}
		return []types.Type{types.Float}

	case "make_chan":
		c.hint(x.Fun.Pos(),
			"make_chan needs an element type",
			"write make_chan[int]() or make_chan[int](capacity)")
		return []types.Type{types.Invalid}

	case "measure", "reset", "discard":
		// The consuming operations of chapter 08 §Allocation and disposal.
		// Each takes its argument by value, so the ordinary argument path already
		// consumed it. A register is released whole, and measured by measure_all.
		if !c.wantArity(x, name, 1, args) {
			return measureResult(name)
		}
		_, ok := args[0].(*types.Qubit)
		if _, isReg := args[0].(*types.QReg); isReg && name != "measure" {
			ok = true
		}
		if !ok && !types.IsInvalid(args[0]) {
			c.errorf(x.Args[0].Pos(), "%s needs a qubit, got %s", name, args[0])
		}
		return measureResult(name)

	case "measure_all":
		if !c.wantArity(x, "measure_all", 1, args) {
			return []types.Type{&types.Array{Elem: types.BitEnum}}
		}
		if _, isReg := args[0].(*types.QReg); !isReg && !types.IsInvalid(args[0]) {
			c.errorf(x.Args[0].Pos(), "measure_all needs a qreg, got %s", args[0])
		}
		return []types.Type{&types.Array{Elem: types.BitEnum}}
	}

	c.errorf(x.Fun.Pos(), "internal: builtin %s has no signature", name)
	return []types.Type{types.Invalid}
}

// requireRenderable rejects a value `print` and `str()` have no rendering for.
//
// Chapter 02 §Rendering fixes the output of every type but two: a function and
// a channel have nothing to show but an address, so rendering one is a compile
// error (resolved question R12). The check is recursive because an enum payload
// or a container element may hold one.
func (c *checker) requireRenderable(pos token.Position, t types.Type, what string) {
	if bad := unrenderable(t, map[*types.Named]bool{}); bad != nil {
		c.hint(pos,
			"cannot render "+t.String()+" with "+what+", because it holds a "+bad.String(),
			"a function or a channel has no rendering (chapter 02 §Rendering); print what identifies it instead")
	}
}

// unrenderable returns the function or channel type reachable from t, or nil.
func unrenderable(t types.Type, seen map[*types.Named]bool) types.Type {
	switch x := t.(type) {
	case *types.Func, *types.Chan:
		return x
	case *types.Nullable:
		return unrenderable(x.Elem, seen)
	case *types.Array:
		return unrenderable(x.Elem, seen)
	case *types.Matrix:
		return unrenderable(x.Elem, seen)
	case *types.Map:
		if bad := unrenderable(x.Key, seen); bad != nil {
			return bad
		}
		return unrenderable(x.Value, seen)
	case *types.Tuple:
		for _, e := range x.Elems {
			if bad := unrenderable(e, seen); bad != nil {
				return bad
			}
		}
	case *types.Named:
		if seen[x] {
			return nil
		}
		seen[x] = true
		for _, f := range x.Fields {
			if bad := unrenderable(f.Type, seen); bad != nil {
				return bad
			}
		}
		for _, v := range x.Variants {
			for _, p := range v.Payload {
				if bad := unrenderable(p, seen); bad != nil {
					return bad
				}
			}
		}
	}
	return nil
}
