package vm

import (
	"math"
	"math/cmplx"

	"github.com/bjornaer/ymir/compiler/bytecode"
)

// Numeric conversion, complex arithmetic and matrices. Chapter 02 §Numeric
// conversion and §matrix[T]; chapter 06 §panic.

// A Matrix is rows×cols elements in row-major order, every one a float or
// every one a complex. Value semantics are not specified for matrices beyond
// "two-dimensional, rectangular", and nothing in the language mutates one in
// place, so copies of the Value may share it.
type Matrix struct {
	Rows, Cols int
	Elems      []Value
}

func MakeMatrix(m *Matrix) Value { return Value{Kind: KindMatrix, Ref: m} }

// AsMatrix returns the matrix a KindMatrix value holds, or nil.
func (v Value) AsMatrix() *Matrix {
	m, _ := v.Ref.(*Matrix)
	return m
}

func (v Value) complex128() complex128 { return complex(v.F, v.G) }

func fromComplex(z complex128) Value { return Complex(real(z), imag(z)) }

// numeric executes a conversion, complex or matrix opcode, or reports that it
// is not one.
func (v *VM) numeric(in bytecode.Instr) (bool, error) {
	switch in.Op {
	case bytecode.OpIntOfFloat:
		f := v.pop().F
		// "int(x) where x is NaN, infinite, or out of int range is a panic,
		// not a wrapped value." 2^63 itself is out of range; -2^63 is not.
		if math.IsNaN(f) || math.IsInf(f, 0) || f >= 9223372036854775808.0 || f < -9223372036854775808.0 {
			return true, v.panicf("int() of %s: not a finite value in int range", formatFloat(f))
		}
		v.push(Int(int64(f))) // Go's conversion truncates toward zero

	case bytecode.OpFloatOfInt:
		v.push(Float(float64(v.pop().N)))

	case bytecode.OpToComplex:
		x := v.pop()
		if x.Kind == KindInt {
			v.push(Complex(float64(x.N), 0))
		} else {
			v.push(Complex(x.F, 0))
		}

	case bytecode.OpReal:
		v.push(Float(v.pop().F))
	case bytecode.OpImag:
		v.push(Float(v.pop().G))

	case bytecode.OpNegComplex:
		x := v.pop()
		v.push(Complex(-x.F, -x.G))

	case bytecode.OpAddComplex, bytecode.OpSubComplex, bytecode.OpMulComplex,
		bytecode.OpDivComplex, bytecode.OpPowComplex:
		b, a := v.pop(), v.pop()
		v.push(fromComplex(complexOp(in.Op, a.complex128(), b.complex128())))

	case bytecode.OpMakeMatrix:
		cols := int(v.pop().N)
		rows := int(in.A)
		n := rows * cols
		elems := make([]Value, n)
		copy(elems, v.stack[len(v.stack)-n:])
		v.stack = v.stack[:len(v.stack)-n]
		v.push(MakeMatrix(&Matrix{Rows: rows, Cols: cols, Elems: elems}))

	case bytecode.OpAddMatrix, bytecode.OpSubMatrix, bytecode.OpMulMatrix:
		b, a := v.pop().AsMatrix(), v.pop().AsMatrix()
		if a.Rows != b.Rows || a.Cols != b.Cols {
			return true, v.panicf("matrix shapes %dx%d and %dx%d do not match", a.Rows, a.Cols, b.Rows, b.Cols)
		}
		op := map[bytecode.Op]bytecode.Op{
			bytecode.OpAddMatrix: bytecode.OpAddComplex,
			bytecode.OpSubMatrix: bytecode.OpSubComplex,
			bytecode.OpMulMatrix: bytecode.OpMulComplex,
		}[in.Op]
		elems := make([]Value, len(a.Elems))
		for i := range elems {
			elems[i] = elemOp(op, a.Elems[i], b.Elems[i])
		}
		v.push(MakeMatrix(&Matrix{Rows: a.Rows, Cols: a.Cols, Elems: elems}))

	case bytecode.OpMatMul:
		b, a := v.pop().AsMatrix(), v.pop().AsMatrix()
		// "Dimension mismatch in @ is a compile error where both operands'
		// shapes are known statically, and a panic otherwise."
		if a.Cols != b.Rows {
			return true, v.panicf("cannot multiply a %dx%d matrix by a %dx%d matrix", a.Rows, a.Cols, b.Rows, b.Cols)
		}
		elems := make([]Value, a.Rows*b.Cols)
		for i := 0; i < a.Rows; i++ {
			for j := 0; j < b.Cols; j++ {
				var sum Value
				for k := 0; k < a.Cols; k++ {
					p := elemOp(bytecode.OpMulComplex, a.Elems[i*a.Cols+k], b.Elems[k*b.Cols+j])
					if k == 0 {
						sum = p
					} else {
						sum = elemOp(bytecode.OpAddComplex, sum, p)
					}
				}
				if a.Cols == 0 {
					sum = Float(0)
				}
				elems[i*b.Cols+j] = sum
			}
		}
		v.push(MakeMatrix(&Matrix{Rows: a.Rows, Cols: b.Cols, Elems: elems}))

	default:
		return false, nil
	}
	return true, nil
}

func complexOp(op bytecode.Op, a, b complex128) complex128 {
	switch op {
	case bytecode.OpAddComplex:
		return a + b
	case bytecode.OpSubComplex:
		return a - b
	case bytecode.OpMulComplex:
		return a * b
	case bytecode.OpDivComplex:
		return a / b
	}
	return cmplx.Pow(a, b)
}

// elemOp applies a complex opcode to two matrix elements, staying float when
// both are floats. A matrix is homogeneous, so they always agree.
func elemOp(op bytecode.Op, a, b Value) Value {
	if a.Kind == KindFloat {
		switch op {
		case bytecode.OpAddComplex:
			return Float(a.F + b.F)
		case bytecode.OpSubComplex:
			return Float(a.F - b.F)
		}
		return Float(a.F * b.F)
	}
	return fromComplex(complexOp(op, a.complex128(), b.complex128()))
}
