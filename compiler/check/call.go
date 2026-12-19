package check

import (
	"strconv"
	"strings"

	"github.com/bjornaer/ymir/compiler/ast"
	"github.com/bjornaer/ymir/compiler/token"
	"github.com/bjornaer/ymir/compiler/types"
)

// Calls.
//
// "Argument count and types MUST match exactly. There are no default
// parameters, no variadic user functions, and no keyword arguments in v1."
// (chapter 04 §Calls)
//
// A callee is an arbitrary expression, so `f(a)`, `p.magnitude()`,
// `math.sqrt(2.0)`, `Circle(2.0)`, `fs[0](1)` and `get()()` all arrive here.
// Sorting out which is which is most of the work.

// call types a call and returns its result list, which may be empty.
func (c *checker) call(scope *Scope, x *ast.CallExpr) []types.Type {
	// A few callees are not values and must be recognized before the operand
	// is typed, or resolving them as values would report a spurious error.
	switch fun := x.Fun.(type) {
	case *ast.Ident:
		if fun.Name == "main" {
			// "main is invoked automatically; it MUST NOT be called
			// explicitly." (chapter 03 §main)
			if o, _ := scope.LookupParent("main"); o != nil && o.Kind == Func {
				c.hint(fun.Pos(),
					"main is invoked by the runtime and must not be called explicitly",
					"move the work into a function both main and this caller can call")
			}
		}
		if o, _ := scope.LookupParent(fun.Name); o != nil {
			switch o.Kind {
			case Builtin:
				c.info.Uses[fun] = o
				c.info.Types[fun] = types.Invalid
				return c.builtinCall(scope, x, fun.Name)
			case TypeName:
				c.info.Uses[fun] = o
				c.info.Types[fun] = types.Invalid
				return c.conversionCall(scope, x, fun.Name, o.Type)
			}
		}
		if o := c.variants[fun.Name]; len(o) > 0 {
			if v := c.variant(fun); v != nil {
				c.info.Uses[fun] = v
				c.info.Types[fun] = types.Invalid
				return c.variantCall(scope, x, v, fun.Name)
			}
		}

	case *ast.SelectorExpr:
		if rs, handled := c.qualifiedCall(scope, x, fun); handled {
			return rs
		}

	case *ast.IndexExpr:
		// `make_chan[int](10)`: a builtin applied to a type argument. It is the
		// only one, and it exists because v1 has no user-facing generics
		// (R33).
		if id, ok := fun.X.(*ast.Ident); ok && id.Name == "make_chan" {
			if o, _ := scope.LookupParent(id.Name); o != nil && o.Kind == Builtin {
				c.info.Uses[id] = o
				c.info.Types[id] = types.Invalid
				return c.makeChanCall(scope, x, fun)
			}
		}
		// `qreg[3]()` allocates a register (chapter 08 §Registers). Its width
		// is a compile-time constant, not a type argument, which is why it does
		// not go through the generic-type path.
		if id, ok := fun.X.(*ast.Ident); ok && id.Name == "qreg" {
			c.info.Types[id] = types.Invalid
			return c.qregCall(scope, x, fun)
		}
	}

	// An ordinary value that must be callable. The callee is typed first, so
	// the arguments can be typed against its parameters.
	fnType := c.expr(scope, x.Fun)
	if types.IsInvalid(fnType) {
		c.argTypes(scope, x)
		return []types.Type{types.Invalid}
	}
	sig, ok := fnType.(*types.Func)
	if !ok {
		c.argTypes(scope, x)
		c.errorf(x.Fun.Pos(), "cannot call %s, which is not a function", fnType)
		return []types.Type{types.Invalid}
	}
	c.callWithSig(scope, x, calleeName(x.Fun), sig, nil)
	return sig.Results
}

// callWithParams types arguments against known parameter types and checks them.
func (c *checker) callWithParams(scope *Scope, x *ast.CallExpr, name string, params []types.Type) {
	c.callWithSig(scope, x, name, &types.Func{Params: params}, nil)
}

// callWithSig is callWithParams for a signature that carries `mut` markers, so
// a borrowed argument is not consumed (rule L3). recv is the receiver when it is
// borrowed too, and nil otherwise.
func (c *checker) callWithSig(scope *Scope, x *ast.CallExpr, name string, sig *types.Func, recv ast.Expr) {
	before := c.snapshotLinear()
	args := c.argTypesWant(scope, x, sig)
	c.checkArgs(x, name, sig, args)

	var borrowed []ast.Expr
	if recv != nil {
		borrowed = append(borrowed, recv)
	}
	for i, a := range x.Args {
		if sig.MutAt(i) {
			borrowed = append(borrowed, a)
		}
	}
	c.checkNoAliasedBorrows(name, borrowed, before)
}

// qualifiedCall handles `a.b(...)`: a module member, a qualified enum variant,
// or a method.
func (c *checker) qualifiedCall(scope *Scope, x *ast.CallExpr, sel *ast.SelectorExpr) ([]types.Type, bool) {
	if c.moduleNamed(scope, sel.X) != nil {
		// A function of another module is called like any function value; the
		// ordinary path resolves it through selector.
		return nil, false
	}
	o, reported := c.typeNamed(scope, sel.X)
	if reported {
		c.argTypes(scope, x)
		return []types.Type{types.Invalid}, true
	}
	if o != nil {
		if named, isNamed := o.Type.(*types.Named); isNamed && named.Kind == types.Enum {
			v := named.LookupVariant(sel.Sel.Name)
			if v == nil {
				c.errorf(sel.Sel.Pos(), "enum %s has no variant %s", named.Name, sel.Sel.Name)
				c.argTypes(scope, x)
				return []types.Type{types.Invalid}, true
			}
			c.info.Links[sel.Sel] = c.declAt[v]
			c.callWithParams(scope, x, named.Name+"."+v.Name, v.Payload)
			return []types.Type{named}, true
		}
	}

	// A method. The receiver is an ordinary expression.
	recv := c.borrow(scope, sel.X, nil)
	if types.IsInvalid(recv) {
		c.argTypes(scope, x)
		return []types.Type{types.Invalid}, true
	}
	m := c.visibleMethod(recv, sel.Sel)
	if m == nil {
		// Not a method. It may be a function-valued field, which the ordinary
		// path below handles.
		return nil, false
	}
	name := recv.String() + "." + sel.Sel.Name
	if m.mutRecv {
		c.callWithSig(scope, x, name, m.sig, sel.X)
		c.requireBorrowable(sel.X, recv, recv, sel.Sel.Name)
	} else {
		c.move(unparen(sel.X), recv)
		c.callWithSig(scope, x, name, m.sig, nil)
	}
	return m.sig.Results, true
}

// variantCall constructs an enum variant named without its enum.
func (c *checker) variantCall(scope *Scope, x *ast.CallExpr, o *Object, name string) []types.Type {
	named, ok := o.Type.(*types.Named)
	if !ok {
		return []types.Type{types.Invalid}
	}
	v := named.LookupVariant(name)
	if v == nil {
		return []types.Type{types.Invalid}
	}
	c.callWithParams(scope, x, named.Name+"."+name, v.Payload)
	return []types.Type{named}
}

// conversionCall handles float(x), int(x), complex(x), and qubit().
//
// These share their names with type names, which is why they are recognized
// from the call site rather than from scope.
func (c *checker) conversionCall(scope *Scope, x *ast.CallExpr, name string, target types.Type) []types.Type {
	args := c.argTypes(scope, x)

	switch name {
	case "float", "int", "complex":
		if !c.wantArity(x, name, 1, args) {
			return []types.Type{target}
		}
		switch {
		case types.IsInvalid(args[0]):
		case !types.IsNumeric(args[0]):
			c.errorf(x.Args[0].Pos(), "cannot convert %s to %s", args[0], name)
		case types.Identical(args[0], types.Complex) && name != "complex":
			// "float(x) int -> float, int(x) float -> int, complex(x) int or
			// float -> complex" is the whole list (chapter 02 §Numeric
			// conversion, resolved question R21).
			c.hint(x.Args[0].Pos(),
				"cannot convert complex to "+name+": that would drop the imaginary part",
				"take real(z) or imag(z), which are floats")
		}
		return []types.Type{target}

	case "qubit":
		// Allocation: `q := qubit()` yields a fresh qubit in |0>, which the
		// linearity checker then requires be consumed exactly once.
		c.wantArity(x, "qubit", 0, args)
		return []types.Type{types.QubitType}
	}

	// A struct or enum name used as a call. Struct literals are written
	// Point{...}, not Point(...), and an enum is constructed by variant.
	c.hint(x.Fun.Pos(),
		name+" is a type, not a function",
		"a struct is built with "+name+"{field: value}, an enum by naming a variant")
	return []types.Type{types.Invalid}
}

// qregCall types `qreg[N]()`, whose width is a compile-time constant.
func (c *checker) qregCall(scope *Scope, x *ast.CallExpr, idx *ast.IndexExpr) []types.Type {
	args := c.argTypes(scope, x)
	c.wantArity(x, "qreg", 0, args)

	lit, ok := idx.Index.(*ast.BasicLit)
	if !ok || lit.Kind != token.INT {
		c.hint(idx.Index.Pos(),
			"qreg takes a constant integer width",
			"write qreg[4]()")
		return []types.Type{types.Invalid}
	}
	n, err := strconv.Atoi(lit.Value)
	if err != nil || n <= 0 {
		c.errorf(idx.Index.Pos(), "qreg width must be a positive integer, got %s", lit.Value)
		return []types.Type{types.Invalid}
	}
	return []types.Type{&types.QReg{N: n}}
}

// checkNoAliasedBorrows enforces chapter 08 §Gates: "Two `mut` borrows in one
// call MUST refer to distinct qubits. cnot(q, q) is a compile error where
// aliasing is statically visible, and a panic otherwise."
//
// before is the linear state the arguments were typed from: one that is borrowed
// here and consumed by another argument would be gone before the call runs.
func (c *checker) checkNoAliasedBorrows(name string, borrowed []ast.Expr, before linearState) {
	var places []string
	for _, a := range borrowed {
		id, isIdent := unparen(a).(*ast.Ident)
		if root, ok := rootOf(a).(*ast.Ident); ok {
			o := c.info.Uses[root]
			at, consumed := c.consumed[o]
			if _, already := before[o]; o != nil && consumed && !already {
				c.hint(at, name+" borrows "+root.Name+", and another argument consumes it",
					"the arguments are evaluated before the call, so it would borrow nothing")
			}
		}
		if !isIdent && !types.IsLinear(c.info.TypeOf(a)) {
			continue
		}
		place, known := placeOf(a)
		if !known {
			continue // not statically visible; a runtime check per chapter 08
		}
		for i, p := range places {
			if p == place || strings.HasPrefix(p, place+".") || strings.HasPrefix(place, p+".") {
				what := "the same qubits"
				if isIdent && p == place {
					what = id.Name
				}
				c.hint(a.Pos(),
					name+" borrows "+what+" twice, and two mut borrows must be distinct",
					"the first is at "+borrowed[i].Pos().String())
				break
			}
		}
		places = append(places, place)
	}
}

// placeOf names the place an expression denotes, so that one place holds another
// when its name is a prefix. known is false past an index that is not a literal.
func placeOf(e ast.Expr) (name string, known bool) {
	switch x := unparen(e).(type) {
	case *ast.Ident:
		return x.Name, true
	case *ast.SelectorExpr:
		name, known = placeOf(x.X)
		return name + "." + x.Sel.Name, known
	case *ast.IndexExpr:
		lit, ok := x.Index.(*ast.BasicLit)
		if name, known = placeOf(x.X); !ok || !known {
			return "", false
		}
		return name + "." + lit.Value, true
	}
	return "", false
}

// makeChanCall types `make_chan[T]()` and `make_chan[T](capacity)`.
func (c *checker) makeChanCall(scope *Scope, x *ast.CallExpr, idx *ast.IndexExpr) []types.Type {
	var elem types.Type = types.Invalid
	if te, ok := idx.Index.(*ast.TypeExpr); ok {
		elem = c.chanOf(te.Type.Pos(), c.resolveType(scope, te.Type))
	}
	args := c.argTypes(scope, x)

	switch len(args) {
	case 0:
		// Unbuffered.
	case 1:
		if !types.IsInvalid(args[0]) && !types.Identical(args[0], types.Int) {
			c.errorf(x.Args[0].Pos(), "channel capacity must be int, got %s", args[0])
		}
	default:
		c.errorf(x.Rparen, "make_chan takes at most one argument, the capacity")
	}

	if types.IsInvalid(elem) {
		return []types.Type{types.Invalid}
	}
	return []types.Type{elem}
}

// argTypes types every argument, left to right, which is the normative
// evaluation order (chapter 04 §Evaluation order).
func (c *checker) argTypes(scope *Scope, x *ast.CallExpr) []types.Type {
	return c.argTypesWant(scope, x, &types.Func{})
}

// argTypesWant types arguments against the parameters they fill. The type lets a
// composite literal be typed from it, and `mut` borrows: "Passing a linear value
// as an argument consumes it, unless the parameter is declared `mut`" (rule L3).
func (c *checker) argTypesWant(scope *Scope, x *ast.CallExpr, sig *types.Func) []types.Type {
	args := make([]types.Type, len(x.Args))
	for i, a := range x.Args {
		var want types.Type
		if i < len(sig.Params) {
			want = sig.Params[i]
		}
		if sig.MutAt(i) {
			args[i] = c.borrow(scope, a, want)
			continue
		}
		args[i] = c.exprWant(scope, a, want)
	}
	return args
}

// checkArgs enforces exact arity and assignability.
func (c *checker) checkArgs(x *ast.CallExpr, name string, sig *types.Func, args []types.Type) {
	params := sig.Params
	if !c.wantArity(x, name, len(params), args) {
		return
	}
	for i, p := range params {
		ok := c.assignableTo(x.Args[i].Pos(), args[i], p, "the call to "+name)
		if ok && sig.MutAt(i) {
			c.requireBorrowable(x.Args[i], args[i], p, name)
		}
	}
}

func (c *checker) wantArity(x *ast.CallExpr, name string, want int, args []types.Type) bool {
	if len(args) == want {
		return true
	}
	pos := x.Rparen
	if len(args) > want && want < len(x.Args) {
		pos = x.Args[want].Pos()
	}
	c.errorf(pos, "%s takes %s, got %d", name, plural(want, "argument"), len(args))
	return false
}

// calleeName renders a callee for a diagnostic.
func calleeName(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		return calleeName(x.X) + "." + x.Sel.Name
	}
	return "this call"
}

// requireBorrowable checks an argument to a `mut` parameter, which the callee
// may assign: it must be a place, one this code may itself write, and of exactly
// the parameter's type, since the callee may store any value of that (R44).
func (c *checker) requireBorrowable(e ast.Expr, got, want types.Type, name string) {
	switch x := unparen(e).(type) {
	case *ast.Ident:
	case *ast.IndexExpr:
		if types.Identical(c.info.Types[x.X], types.String) {
			c.errorf(e.Pos(), "cannot pass a byte of a string to the mut parameter of %s: a string is immutable", name)
			return
		}
	case *ast.SelectorExpr:
		if c.info.Uses[x.Sel] != nil {
			c.errorf(e.Pos(), "cannot pass %s of another module to the mut parameter of %s", calleeName(x), name)
			return
		}
	default:
		c.hint(e.Pos(), "the mut parameter of "+name+" needs a variable, a field or an element",
			"the callee writes to it; bind the value to a variable first")
		return
	}
	if !types.IsInvalid(got) && !types.Identical(got, want) {
		c.hint(e.Pos(), "cannot pass "+got.String()+" to the mut parameter of "+name+", which is "+want.String(),
			"the callee may store any "+want.String()+" there, so the types must match exactly")
		return
	}
	c.requireMutable(e, "pass to the mut parameter of "+name)
}

// requireMutable reports when a mutable receiver is taken from something that
// cannot provide one.
func (c *checker) requireMutable(e ast.Expr, what string) {
	id, ok := rootOf(e).(*ast.Ident)
	if !ok {
		return // reached through a call's result, which nothing else names
	}
	o := c.info.Uses[id]
	if o == nil {
		return
	}
	if o.Kind == Const || (o.Kind == Var && !o.Mutable) {
		c.hint(e.Pos(),
			"cannot "+what+": "+id.Name+" is not mutable",
			"mark the parameter `mut` to take a mutable reference")
	}
}

// ---------------------------------------------------------------------------
// Method sets

// method is one declared method.
type method struct {
	sig     *types.Func
	mutRecv bool
	name    string
	decl    *ast.FuncDecl
}

// collectMethods records every method against its receiver type.
//
// "Methods are not virtual — the receiver's type is statically known at every
// call site" (chapter 02 §Structs), so a flat table per named type is the whole
// mechanism. There is no embedding and no promotion.
func (c *checker) collectMethods(file *ast.File) {
	for _, d := range file.Decls {
		x, isFunc := d.(*ast.FuncDecl)
		if !isFunc || x.Recv == nil {
			continue
		}
		recv := c.recvs[x]
		named, ok := recv.(*types.Named)
		if !ok || named.Module != c.module {
			if !types.IsInvalid(recv) {
				c.hint(x.Recv.Pos(),
					"cannot declare a method on "+recv.String(),
					"a receiver must be a struct or enum declared in this module")
			}
			continue
		}
		set := c.methods[named]
		if set == nil {
			set = map[string]*method{}
			c.methods[named] = set
		}
		if _, dup := set[x.Name.Name]; dup {
			c.errorf(x.Name.Pos(), "%s already has a method %s", named.Name, x.Name.Name)
			continue
		}
		if named.LookupField(x.Name.Name) != nil {
			c.errorf(x.Name.Pos(), "%s already has a field %s", named.Name, x.Name.Name)
			continue
		}
		set[x.Name.Name] = &method{sig: c.sigs[x], mutRecv: x.Recv.Mut, name: x.Name.Name, decl: x}
	}
}

// lookupMethod finds a method on a receiver type, seeing through a nullable
// only insofar as reporting is concerned: a ?T must be narrowed first (N4), and
// that error is reported where the receiver is used.
func (c *checker) lookupMethod(recv types.Type, name string) *method {
	named, ok := recv.(*types.Named)
	if !ok {
		return nil
	}
	return c.methods[named][name]
}
