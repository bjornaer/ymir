package bytecode

import (
	"github.com/bjornaer/ymir/compiler/ast"
	"github.com/bjornaer/ymir/compiler/types"
)

// Numeric conversions, complex numbers, matrices, and constants.
// Chapter 02 §Numeric conversion, §matrix[T]; chapter 03 §Constants.

// conversion compiles int(x), float(x) and complex(x).
//
// Chapter 02 lists exactly what they do: float of an int, int of a float
// (truncating, panicking on NaN, infinity or out of range), and complex of an
// int or a float. Converting a value to its own type is the value. The checker
// also admits a complex source to int and float, which the spec does not
// define — real() and imag() are how a complex comes apart — so that is
// refused rather than given a meaning here (open question Q25).
func (c *compiler) conversion(name string, x *ast.CallExpr) {
	from := c.typeOf(x.Args[0])
	c.expr(x.Args[0])
	switch {
	case name == "int" && types.Identical(from, types.Float):
		c.emit(OpIntOfFloat, 0, x.Fun.Pos())
	case name == "float" && types.Identical(from, types.Int):
		c.emit(OpFloatOfInt, 0, x.Fun.Pos())
	case name == "complex" && (types.Identical(from, types.Int) || types.Identical(from, types.Float)):
		c.emit(OpToComplex, 0, x.Fun.Pos())
	case types.Identical(from, c.conversionTarget(name)):
		// int(int), float(float), complex(complex): the value itself.
	default:
		c.errs.AddHint(x.Pos(),
			name+"("+from.String()+") is not specified",
			"chapter 02 §Numeric conversion defines float(int), int(float) and complex(int or float); use real() or imag() for a complex; open question Q25 in PLAN.md")
	}
}

func (c *compiler) conversionTarget(name string) types.Type {
	switch name {
	case "int":
		return types.Int
	case "float":
		return types.Float
	}
	return types.Complex
}

// matrixLit compiles a rectangular nested literal the checker typed as a
// matrix (chapter 04 §Composite literals): the elements row by row, then the
// column count.
func (c *compiler) matrixLit(x *ast.ArrayLit) {
	cols := -1
	for _, row := range x.Elements {
		r, ok := row.(*ast.ArrayLit)
		if !ok {
			c.unsupported(row.Pos(), "a matrix row that is not a literal")
			return
		}
		if cols >= 0 && len(r.Elements) != cols {
			c.errs.Addf(r.Pos(), "internal: a ragged literal the checker typed as a matrix")
			return
		}
		cols = len(r.Elements)
		for _, e := range r.Elements {
			c.expr(e)
		}
	}
	if cols < 0 {
		cols = 0
	}
	c.constant(Const{Kind: ConstInt, I: int64(cols)}, x.Pos())
	c.emit(OpMakeMatrix, int32(len(x.Elements)), x.Pos())
}

// constant emits the folded value of a `const` (chapter 03 §Constants). A
// constant has no storage at runtime; its value is written where it is named.
func (c *compiler) constValue(v any, x *ast.Ident) bool {
	switch k := v.(type) {
	case int64:
		c.constant(Const{Kind: ConstInt, I: k}, x.Pos())
	case float64:
		c.constant(Const{Kind: ConstFloat, F: k}, x.Pos())
	case complex128:
		c.constant(Const{Kind: ConstComplex, F: real(k), G: imag(k)}, x.Pos())
	case string:
		c.constant(Const{Kind: ConstString, S: k}, x.Pos())
	case bool:
		if k {
			c.emit(OpTrue, 0, x.Pos())
		} else {
			c.emit(OpFalse, 0, x.Pos())
		}
	default:
		return false
	}
	return true
}
