// Package bytecode defines Ymir's instruction set and compiles a checked
// syntax tree into it.
//
// The machine is a stack machine. Registers would be faster and are harder to
// compile to and to read; Phase 3 exists to pin down semantics, and a stack
// makes both the compiler and a disassembly listing obvious. Nothing here
// forecloses a register pass later, because the bytecode is not a distributed
// artifact — it is produced and consumed in the same process.
//
// Arithmetic opcodes are **typed**: AddInt and AddFloat, not one polymorphic
// Add. The checker has already proved the operand types and recorded them in
// check.Info, so emitting a typed opcode spends information the compiler
// already has instead of re-deriving it at runtime. It also puts resolved
// question R5's overflow trap exactly where it belongs — on the int opcodes
// only, with float left to IEEE.
//
// This package does not import vm. The dependency runs the other way.
package bytecode

// Op is an instruction opcode.
type Op uint8

const (
	// OpNop does nothing. Never emitted; it makes a zero-valued Instr
	// harmless rather than an accidental Const 0.
	OpNop Op = iota

	// --- constants and literals. A is a constant index for OpConst.
	OpConst
	OpNil
	OpTrue
	OpFalse

	// --- stack
	OpPop

	// --- variables. A is a slot for locals, an index for globals.
	OpGetLocal
	OpSetLocal
	OpGetGlobal
	OpSetGlobal

	// --- int arithmetic. Each traps on overflow (R5); OpDivInt and OpModInt
	// also trap on a zero divisor.
	OpAddInt
	OpSubInt
	OpMulInt
	OpDivInt
	OpModInt
	OpPowInt
	OpNegInt

	// --- float arithmetic. IEEE throughout: no trap, and division by zero
	// yields an infinity (chapter 04 §Operand typing).
	OpAddFloat
	OpSubFloat
	OpMulFloat
	OpDivFloat
	OpPowFloat
	OpNegFloat

	// --- string
	OpConcat

	// --- comparison. Ordered comparison is typed for the same reason
	// arithmetic is; equality is not, because it is defined on every
	// unrestricted type and dispatches on the value's kind.
	OpEq
	OpNe
	OpLtInt
	OpLeInt
	OpGtInt
	OpGeInt
	OpLtFloat
	OpLeFloat
	OpGtFloat
	OpGeFloat
	OpLtString
	OpLeString
	OpGtString
	OpGeString

	// --- logic. && and || short-circuit, which the compiler lowers to jumps;
	// OpNot is the only logical instruction.
	OpNot

	// --- control flow. A is an absolute pc within the same chunk.
	OpJump
	OpJumpIfFalse
	OpJumpIfTrue

	// --- calls. A is an index into Program.Funcs. Arity is fixed at compile
	// time and lives on the callee, so it is not encoded here. Calling a
	// function *value* needs an operand for the argument count and arrives
	// with closures in Phase 4.
	OpCall
	OpReturn

	// --- builtins. A is the argument count, because print is variadic
	// (chapter 04 calls that a wart to be removed once generics land).
	OpPrint
	OpPanic
	OpStr // str(x): pops a value, pushes its rendering (R11 for enums)

	// --- enums. A is an index into Program.Variants.
	//
	// OpMakeEnum pops the variant's payload, first element deepest, and pushes
	// the enum value. OpIsVariant pops a value and pushes whether it is that
	// variant, which is how a match arm tests its pattern. OpPayload pops an
	// enum value and pushes payload element A, which binds a pattern name.
	OpMakeEnum
	OpIsVariant
	OpPayload

	// --- error propagation. `try` lowers to
	//
	//	<call>            ..., r1..rk, err
	//	TryNil ok         nil: pop it, jump to ok
	//	<zero values>     ..., err, z1..zn
	//	Rotate n          ..., z1..zn, err
	//	Return n+1
	//	ok:
	//
	// OpRotate moves the value A below the top to the top.
	OpTryNil
	OpRotate

	// --- structs. Value semantics (chapter 02 §Structs) rest on one
	// invariant: every struct object is owned by exactly one place — a binding
	// or a field. Reading a struct out of a place in value position copies it
	// (OpCopy), and assigning a struct into a place overwrites the object
	// already there (OpOverwrite) rather than replacing it, so a place's object
	// never changes identity. A `mut` struct parameter is then a reference to
	// the caller's binding simply by being handed that object uncopied.
	//
	// OpMakeStruct: A indexes Program.Literals; pops the fields in the order
	// the literal wrote them. OpGetField pops a struct and pushes field A.
	// OpSetField pops a value and then a struct, and stores field A.
	// OpCopy pops a value and pushes a deep copy of it if it is a struct.
	// OpOverwrite pops a value and then a target struct, and copies the
	// value's fields into the target. The target is pushed first so that an
	// assignment evaluates left to right (chapter 04 §Evaluation order).
	OpMakeStruct
	OpGetField
	OpSetField
	OpCopy
	OpOverwrite

	// --- arrays. Reference semantics (chapter 02 §array[T]): an array value
	// points at shared storage, so these mutate what every reference sees.
	//
	// OpMakeArray pops A elements, first deepest, and pushes a new array.
	// OpIndex pops an index and then an array, and pushes the element,
	// panicking when the index is out of range. OpSetIndex pops a value, an
	// index, and an array, and stores the element, with the same check.
	// OpLen pops an array or string and pushes its length. OpAppend pops a
	// value and then an array, and appends in place. OpRange pops A int
	// arguments (1 to 3) and pushes the array range() denotes. OpClone is
	// copy(): an array gets new storage.
	OpMakeArray
	OpIndex
	OpSetIndex
	OpLen
	OpAppend
	OpRange
	OpClone

	// --- maps. Reference semantics, like arrays (chapter 02 §map[K, V]).
	//
	// OpMakeMap pops A key/value pairs, first deepest, and pushes a new map.
	// OpMapGet pops a key and a map and pushes the value, panicking when the
	// key is absent. OpMapLookup is the two-value form: it pops a zero value,
	// a key and a map, and pushes the value (or the zero) and whether it was
	// present. OpMapSet pops a value, a key and a map. OpMapDelete pops a key
	// and a map. OpMapEntries pops a map and pushes two arrays, its keys and
	// its values, in one order — which is how `for k, v in m` iterates.
	OpMakeMap
	OpMapGet
	OpMapLookup
	OpMapSet
	OpMapDelete
	OpMapEntries

	// OpBytes pops a string and pushes an array of its bytes as ints, which is
	// what `for b in s` iterates (chapter 05 §for).
	OpBytes

	// OpChars pops a string and pushes chars(s), an array of its Unicode
	// scalar values as ints (chapter 02 §string).
	OpChars

	// --- closures (see funcs.go). A cell is a box a captured binding lives
	// in, so it outlives its frame and is shared with every closure that
	// captures it.
	//
	// OpBox pops a value and pushes a new cell holding it. OpUnbox pops a cell
	// and pushes its value. OpSetBoxed pops a value into the cell in local
	// slot A. OpGetUpval / OpSetUpval read and write the value in the running
	// closure's cell A; OpGetUpvalBox pushes cell A itself, to hand it to a
	// nested closure. OpClosure pops Program.Funcs[A].Upvals cells and pushes
	// a closure over function A. OpFuncRef pushes function A as a value.
	// OpCallValue calls the func value beneath A arguments.
	OpBox
	OpUnbox
	OpSetBoxed
	OpGetUpval
	OpSetUpval
	OpGetUpvalBox
	OpClosure
	OpFuncRef
	OpCallValue

	// --- `mut` parameters. A `mut` struct parameter shares the caller's
	// object. Any other type is passed as a reference to the caller's place,
	// which the callee's slot holds like a cell, so OpUnbox and OpSetBoxed
	// read and write through it.
	//
	// OpRefLocal and OpRefGlobal push a reference to local or global A.
	// OpRefField pops a struct and refers to its field A. OpRefIndex pops an
	// index and an array or a map, and fails as OpIndex and OpMapGet do.
	OpRefLocal
	OpRefGlobal
	OpRefField
	OpRefIndex

	// OpBindMethod pops a receiver and pushes a closure over method A with
	// that receiver bound: the value of `p.get`.
	OpBindMethod

	// OpNative calls Program.Natives[A] on the running function's parameters
	// and pushes its results.
	OpNative

	// --- tuples. Immutable, value semantics (chapter 02 §tuple). OpMakeTuple
	// pops A elements, first deepest. OpTupleGet pops a tuple and pushes
	// element A. OpEnumerate pops an array and pushes enumerate(xs), an array
	// of (index, element) tuples.
	OpMakeTuple
	OpTupleGet
	OpEnumerate

	// OpDup pushes a copy of the top A values, in order. Compound assignment
	// uses it to evaluate a target's base and index once (chapter 05
	// §Assignment: "x evaluated once").
	OpDup

	// --- numeric conversion (chapter 02 §Numeric conversion). OpIntOfFloat
	// truncates toward zero and panics on NaN, an infinity, or a value out of
	// int range. OpFloatOfInt is exact below 2^53. OpToComplex takes an int
	// or a float. OpReal and OpImag take a complex apart.
	OpIntOfFloat
	OpFloatOfInt
	OpToComplex
	OpReal
	OpImag

	// --- complex arithmetic, IEEE like float: no trap.
	OpAddComplex
	OpSubComplex
	OpMulComplex
	OpDivComplex
	OpPowComplex
	OpNegComplex

	// --- matrices (chapter 02 §matrix[T]). OpMakeMatrix pops a column count,
	// then A*cols elements in row-major order. The element-wise opcodes and
	// OpMatMul (`@`) panic on a shape mismatch.
	OpMakeMatrix
	OpAddMatrix
	OpSubMatrix
	OpMulMatrix
	OpMatMul

	// --- concurrency (chapter 07). A channel is a reference value.
	//
	// OpMakeChan pops a capacity and, when A is 1, the element type's zero
	// value beneath it, which is what a receive yields once the channel is
	// closed and drained. OpSend pops a value and a channel. OpRecv pops a
	// channel and pushes the value; when A is 1 it pushes whether one was sent
	// as well. OpClose pops a channel. OpSelect performs Program.Selects[A]:
	// it pops every case's operands and pushes the received value (or nil),
	// whether one was sent, and the index of the case that proceeded.
	// OpSpawn and OpSpawnValue pop exactly what OpCall and OpCallValue do, and
	// run the call in a new task.
	OpMakeChan
	OpSend
	OpRecv
	OpClose
	OpSelect
	OpSpawn
	OpSpawnValue

	// --- quantum (chapter 08). A qubit is a handle into the running task's
	// state vector, and a qreg is an array of them. No Ymir code may assign
	// either, so a `mut` one is passed as the handle, not as a reference.

	// OpQubit pushes a new qubit, or a register of A when A is not 0.
	OpQubit
	// OpMeasure pops a qubit and pushes its bit, or a register and an array.
	OpMeasure
	// OpRelease pops a qubit or a register and frees it.
	OpRelease
	// OpDistinct panics if two of the values it looks at share a qubit. Bit i of
	// A selects the value i below the top of the stack. Nothing is popped.
	OpDistinct
	// OpGateBegin starts holding back the gates that run, and OpGateEnd applies
	// what was held: inverted and in reverse when A is 0, and when A is 1 under
	// the control of the qubit in slot 0.
	OpGateBegin
	OpGateEnd

	// OpHalt ends execution. Emitted at the end of the entry sequence.
	OpHalt
)

// opNames is indexed by Op. A missing entry is a bug, not a fallback, so
// Op.String reports the number rather than inventing a name.
var opNames = [...]string{
	OpNop:         "Nop",
	OpConst:       "Const",
	OpNil:         "Nil",
	OpTrue:        "True",
	OpFalse:       "False",
	OpPop:         "Pop",
	OpGetLocal:    "GetLocal",
	OpSetLocal:    "SetLocal",
	OpGetGlobal:   "GetGlobal",
	OpSetGlobal:   "SetGlobal",
	OpAddInt:      "AddInt",
	OpSubInt:      "SubInt",
	OpMulInt:      "MulInt",
	OpDivInt:      "DivInt",
	OpModInt:      "ModInt",
	OpPowInt:      "PowInt",
	OpNegInt:      "NegInt",
	OpAddFloat:    "AddFloat",
	OpSubFloat:    "SubFloat",
	OpMulFloat:    "MulFloat",
	OpDivFloat:    "DivFloat",
	OpPowFloat:    "PowFloat",
	OpNegFloat:    "NegFloat",
	OpConcat:      "Concat",
	OpEq:          "Eq",
	OpNe:          "Ne",
	OpLtInt:       "LtInt",
	OpLeInt:       "LeInt",
	OpGtInt:       "GtInt",
	OpGeInt:       "GeInt",
	OpLtFloat:     "LtFloat",
	OpLeFloat:     "LeFloat",
	OpGtFloat:     "GtFloat",
	OpGeFloat:     "GeFloat",
	OpLtString:    "LtString",
	OpLeString:    "LeString",
	OpGtString:    "GtString",
	OpGeString:    "GeString",
	OpNot:         "Not",
	OpJump:        "Jump",
	OpJumpIfFalse: "JumpIfFalse",
	OpJumpIfTrue:  "JumpIfTrue",
	OpCall:        "Call",
	OpReturn:      "Return",
	OpPrint:       "Print",
	OpPanic:       "Panic",
	OpStr:         "Str",
	OpMakeEnum:    "MakeEnum",
	OpIsVariant:   "IsVariant",
	OpPayload:     "Payload",
	OpTryNil:      "TryNil",
	OpRotate:      "Rotate",
	OpMakeStruct:  "MakeStruct",
	OpGetField:    "GetField",
	OpSetField:    "SetField",
	OpCopy:        "Copy",
	OpOverwrite:   "Overwrite",
	OpMakeArray:   "MakeArray",
	OpIndex:       "Index",
	OpSetIndex:    "SetIndex",
	OpLen:         "Len",
	OpAppend:      "Append",
	OpRange:       "Range",
	OpClone:       "Clone",
	OpMakeMap:     "MakeMap",
	OpMapGet:      "MapGet",
	OpMapLookup:   "MapLookup",
	OpMapSet:      "MapSet",
	OpMapDelete:   "MapDelete",
	OpMapEntries:  "MapEntries",
	OpBytes:       "Bytes",
	OpChars:       "Chars",
	OpBox:         "Box",
	OpUnbox:       "Unbox",
	OpSetBoxed:    "SetBoxed",
	OpGetUpval:    "GetUpval",
	OpSetUpval:    "SetUpval",
	OpGetUpvalBox: "GetUpvalBox",
	OpClosure:     "Closure",
	OpFuncRef:     "FuncRef",
	OpCallValue:   "CallValue",
	OpRefLocal:    "RefLocal",
	OpRefGlobal:   "RefGlobal",
	OpRefField:    "RefField",
	OpRefIndex:    "RefIndex",
	OpBindMethod:  "BindMethod",
	OpNative:      "Native",
	OpMakeTuple:   "MakeTuple",
	OpTupleGet:    "TupleGet",
	OpEnumerate:   "Enumerate",
	OpDup:         "Dup",
	OpIntOfFloat:  "IntOfFloat",
	OpFloatOfInt:  "FloatOfInt",
	OpToComplex:   "ToComplex",
	OpReal:        "Real",
	OpImag:        "Imag",
	OpAddComplex:  "AddComplex",
	OpSubComplex:  "SubComplex",
	OpMulComplex:  "MulComplex",
	OpDivComplex:  "DivComplex",
	OpPowComplex:  "PowComplex",
	OpNegComplex:  "NegComplex",
	OpMakeMatrix:  "MakeMatrix",
	OpAddMatrix:   "AddMatrix",
	OpSubMatrix:   "SubMatrix",
	OpMulMatrix:   "MulMatrix",
	OpMatMul:      "MatMul",
	OpMakeChan:    "MakeChan",
	OpSend:        "Send",
	OpRecv:        "Recv",
	OpClose:       "Close",
	OpSelect:      "Select",
	OpSpawn:       "Spawn",
	OpSpawnValue:  "SpawnValue",
	OpQubit:       "Qubit",
	OpMeasure:     "Measure",
	OpRelease:     "Release",
	OpDistinct:    "Distinct",
	OpGateBegin:   "GateBegin",
	OpGateEnd:     "GateEnd",
	OpHalt:        "Halt",
}

func (o Op) String() string {
	if int(o) < len(opNames) && opNames[o] != "" {
		return opNames[o]
	}
	return "Op(" + itoa(int(o)) + ")"
}

// HasOperand reports whether an opcode reads its A field. Used by the
// disassembler, and by tests that assert an encoding carries no junk.
func (o Op) HasOperand() bool {
	switch o {
	case OpConst, OpGetLocal, OpSetLocal, OpGetGlobal, OpSetGlobal,
		OpJump, OpJumpIfFalse, OpJumpIfTrue, OpCall, OpPrint,
		OpMakeEnum, OpIsVariant, OpPayload, OpTryNil, OpRotate,
		OpMakeStruct, OpGetField, OpSetField, OpMakeArray, OpRange, OpMakeMap,
		OpSetBoxed, OpGetUpval, OpSetUpval, OpGetUpvalBox, OpClosure, OpFuncRef,
		OpCallValue, OpMakeTuple, OpTupleGet, OpDup, OpMakeMatrix,
		OpQubit, OpDistinct, OpGateEnd,
		OpMakeChan, OpRecv, OpSelect, OpSpawn, OpSpawnValue:
		return true
	}
	return false
}

// IsJump reports whether A is a program counter rather than an index. The
// compiler patches these after the target is known.
func (o Op) IsJump() bool {
	return o == OpJump || o == OpJumpIfFalse || o == OpJumpIfTrue || o == OpTryNil
}
