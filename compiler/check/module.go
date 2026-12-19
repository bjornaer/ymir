package check

import (
	"github.com/bjornaer/ymir/compiler/ast"
	"github.com/bjornaer/ymir/compiler/types"
)

// Reaching into an imported module. Chapter 03 §Imports and §Exports.

// member resolves a name after `module.`, reporting one that does not exist or
// is not exported, and returns nil for those.
func (c *checker) member(module *Object, id *ast.Ident) *Object {
	if module.members == nil {
		return nil // the import was reported
	}
	o := module.members.Lookup(id.Name)
	if o == nil {
		c.errorf(id.Pos(), "module %s has no member %s", module.path, id.Name)
		return nil
	}
	if !o.Exported {
		hint := "mark its declaration `export`"
		if o.Kind == Var {
			hint = "a module-level var cannot be exported; export a function that returns it"
		}
		c.hint(id.Pos(), id.Name+" is not exported by module "+module.path, hint)
		return nil
	}
	c.info.Uses[id] = o
	return o
}

// moduleNamed returns the module an expression names, or nil.
func (c *checker) moduleNamed(scope *Scope, e ast.Expr) *Object {
	id, ok := e.(*ast.Ident)
	if !ok {
		return nil
	}
	o, _ := scope.LookupParent(id.Name)
	if o == nil || o.Kind != Module {
		return nil
	}
	c.info.Uses[id] = o
	return o
}

// typeNamed returns the type an expression names, `Shape` or `geo.Shape`, or
// nil when it names no type. reported is true when the expression is a module
// member that does not resolve, and has been reported.
func (c *checker) typeNamed(scope *Scope, e ast.Expr) (o *Object, reported bool) {
	switch x := e.(type) {
	case *ast.Ident:
		o, _ = scope.LookupParent(x.Name)
		if o == nil || o.Kind != TypeName {
			return nil, false
		}
		c.info.Uses[x] = o
		return o, false
	case *ast.SelectorExpr:
		m := c.moduleNamed(scope, x.X)
		if m == nil {
			return nil, false
		}
		if o = c.member(m, x.Sel); o == nil {
			return nil, true
		}
		if o.Kind != TypeName {
			return nil, false
		}
		return o, false
	}
	return nil, false
}

// visibleMethod finds a method this module may use on a receiver, or nil. A
// method is private to its module unless exported, like any declaration.
func (c *checker) visibleMethod(recv types.Type, id *ast.Ident) *method {
	m := c.lookupMethod(recv, id.Name)
	if m != nil {
		c.info.Links[id] = m.decl.Name.Pos()
	}
	if m != nil && !m.decl.Export && recv.(*types.Named).Module != c.module {
		c.hint(id.Pos(),
			"method "+id.Name+" of "+recv.String()+" is not exported by module "+recv.(*types.Named).Module,
			"mark its declaration `export`")
	}
	return m
}
