package check_test

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bjornaer/ymir/compiler/check"
	"github.com/bjornaer/ymir/compiler/load"
	"github.com/bjornaer/ymir/compiler/parser"
)

// The Phase 2 exit gate.
//
// conformance/run.py checks only that each `compile-error` substring appears
// somewhere in stdout or stderr. It never checks the line or the column, and it
// cannot tell a compile error from a runtime failure that happened to print the
// right word. PLAN.md's bar is "the right error at the right position", so
// position is enforced here, in Go, against the same case files.
//
// The table below is the source of truth for what the checker is expected to
// catch. It grows one milestone at a time; a case with a `compile-error` header
// that is absent from the table is reported as pending rather than failing, so
// the test output doubles as the Phase 2 progress report.

// want is one expected diagnostic.
type want struct {
	line, col int      // 1-based, as token.Position reports them
	contains  []string // substrings the message must contain, in no order
}

// expected maps a conformance case id to the diagnostics the checker must
// produce, in position order. An entry with no diagnostics means the case must
// check clean even though it is a compile-error case elsewhere — there are none
// of those today.
//
// Every entry names the milestone that added it, so an unexplained gap is
// visible.
var expected = map[string][]want{
	// Phase 6b — `mut` arguments, method values, immutable elements.
	"decl/mut_argument_must_be_a_place":       {{13, 10, []string{"mut"}}},
	"decl/mut_argument_type_is_exact":         {{15, 11, []string{"?int"}}},
	"decl/mut_argument_must_be_mutable":       {{13, 10, []string{"not mutable"}}},
	"decl/method_value_mut_receiver_rejected": {{19, 12, []string{"shift", "mut"}}},
	"types/string_byte_not_assignable":        {{10, 5, []string{"immutable"}}},
	"types/tuple_element_not_assignable":      {{10, 5, []string{"immutable"}}},

	// Modules. A position may be in a file the case imports.
	"module/alias_replaces_name":             {{12, 11, []string{"undefined", "geo"}}},
	"module/assign_to_imported_const":        {{12, 5, []string{"cannot assign", "SCALE"}}},
	"module/error_in_imported_module":        {{4, 12, []string{"undefined", "cuont"}}},
	"module/import_cycle":                    {{3, 8, []string{"cycle", "lib.cycle_a", "lib.cycle_b"}}},
	"module/imported_call_is_checked":        {{12, 22, []string{"string", "int"}}},
	"module/imported_main":                   {{3, 6, []string{"main"}}},
	"module/imported_name_mismatch":          {{1, 8, []string{"lib.another"}}},
	"module/method_on_imported_type":         {{11, 7, []string{"method", "Point"}}},
	"module/missing_module":                  {{8, 8, []string{"nope.missing"}}},
	"module/missing_stdlib_module":           {{8, 8, []string{"stdlib.nope"}}},
	"module/module_is_not_a_value":           {{12, 11, []string{"geo", "not a value"}}},
	"module/same_type_name_in_two_modules":   {{16, 24, []string{"lib.geo.Point"}}},
	"module/unexported_const":                {{12, 15, []string{"not exported", "SECRET"}}},
	"module/unexported_func":                 {{12, 15, []string{"not exported", "helper"}}},
	"module/unexported_method":               {{13, 13, []string{"not exported", "secret"}}},
	"module/unexported_type":                 {{11, 15, []string{"not exported", "Hidden"}}},
	"module/unexported_var":                  {{12, 15, []string{"not exported", "calls"}}},
	"module/union_pattern_ambiguous":         {{14, 9, []string{"ReadError", "ambiguous"}}},
	"module/unknown_member":                  {{11, 15, []string{"subtract"}}},
	"concurrency/spawn_reaches_imported_var": {{11, 11, []string{"calls"}}},

	// M3 — scope resolution.
	"decl/undefined_variable": {{10, 11, []string{"undefined", "cuont"}}},
	// The error belongs on the *second* print(inner), at line 13. The use on
	// line 11 is inside the if-block where inner is still live.
	"scope/block_scope": {{13, 11, []string{"undefined", "inner"}}},

	"decl/redeclared_in_same_scope": {{10, 5, []string{"count", "redeclared"}}},
	"decl/blank_cannot_be_read":     {{10, 11, []string{"blank identifier"}}},
	"decl/assign_to_const":          {{11, 5, []string{"cannot assign to constant", "LIMIT"}}},
	"control/break_outside_loop":    {{10, 9, []string{"break outside a loop"}}},
	"decl/ambiguous_variant":        {{17, 10, []string{"ambiguous variant", "Point"}}},

	// Type formation, also M3: a written type is rejected where it is written.
	"types/union_member_must_be_enum":    {{12, 28, []string{"union members must be enums", "int"}}},
	"types/nullable_rejects_linear":      {{8, 14, []string{"unrestricted", "qubit", "linear"}}},
	"types/map_key_must_be_hashable":     {{14, 21, []string{"map key", "Color", "not hashable"}}},
	"types/matrix_element_must_be_float": {{9, 22, []string{"float or complex", "int"}}},
	"types/undefined_type":               {{13, 19, []string{"undefined type", "Poitn"}}},
	"types/container_of_linear_rejected": {{8, 21, []string{"array cannot hold qubit", "linear"}}},

	// M4 — literals, operators, inference, assignability, constant folding.
	"types/no_implicit_conversion":      {{11, 13, []string{"mismatched types", "int", "float"}}},
	"types/nil_not_on_plain_type":       {{10, 10, []string{"int is never nil"}}},
	"types/const_overflow_is_error":     {{8, 38, []string{"overflows int"}}},
	"decl/no_zero_value_needs_init":     {{14, 9, []string{"Shape has no zero value"}}},
	"types/chan_has_no_zero_value":      {{9, 9, []string{"chan[int] has no zero value"}}},
	"types/const_division_by_zero":      {{8, 23, []string{"division by zero"}}},
	"types/no_truthiness":               {{10, 8, []string{"if condition is int", "want bool"}}},
	"types/complex_not_ordered":         {{11, 10, []string{"complex is not ordered"}}},
	"types/complex_needs_literal_parts": {{10, 12, []string{"mismatched types float and complex"}}},
	"types/modulo_only_on_int":          {{11, 13, []string{"only on int", "float"}}},
	"decl/cannot_infer_from_nil":        {{9, 5, []string{"cannot infer a type", "nil"}}},

	// M5 — calls, method sets, selection, return values.
	"expr/call_arity_mismatch":      {{13, 16, []string{"add takes 2 arguments", "got 1"}}},
	"expr/call_argument_type":       {{13, 18, []string{"cannot use float as int"}}},
	"expr/multi_valued_call_nested": {{13, 11, []string{"multi-valued call", "divmod"}}},
	"expr/enum_has_no_fields":       {{15, 13, []string{"inspected only by match", "Shape"}}},
	"errors/error_set_not_superset": {{17, 15, []string{"?(IOError | ParseError)", "?IOError"}}},

	// M7 — nullables and narrowing (N1-N6).
	"types/nullable_needs_narrowing":       {{14, 13, []string{"?int must be narrowed", "int"}}},
	"types/narrowing_ends_at_reassignment": {{16, 17, []string{"?int must be narrowed"}}},
	"types/narrowing_is_not_flow_typing":   {{17, 13, []string{"?int must be narrowed"}}},

	// M6 — composite literals and indexing.
	"types/array_is_homogeneous":             {{9, 15, []string{"same type", "float", "int"}}},
	"types/empty_literal_needs_annotation":   {{9, 11, []string{"cannot infer the element type"}}},
	"types/matrix_rows_must_match":           {{9, 44, []string{"same length"}}},
	"decl/struct_literal_must_be_exhaustive": {{14, 22, []string{"Point literal is missing y"}}},
	"expr/struct_literal_unknown_field":      {{14, 32, []string{"Point has no field z"}}},
	"expr/tuple_index_out_of_range":          {{10, 13, []string{"no element 2"}}},
	// M6 — nullables and narrowing.
	// M7 — match exhaustiveness.
	// M8 — match exhaustiveness.
	"match/exhaustiveness":              {{15, 5, []string{"not exhaustive", "Point"}}},
	"match/duplicate_arm":               {{16, 9, []string{"duplicate arm", "Shape.Circle"}}},
	"match/pattern_arity":               {{15, 9, []string{"Circle carries 1 value", "binds 2"}}},
	"match/nil_arm_needs_a_nullable":    {{15, 9, []string{"Shape is never nil"}}},
	"errors/match_unnarrowed_needs_nil": {{16, 5, []string{"?IOError", "exactly one nil arm"}}},
	"errors/match_union_exhaustive": {
		{12, 5, []string{"not exhaustive", "ParseError.UnexpectedEOF"}},
		{12, 5, []string{"exactly one nil arm"}},
	},
	"match/union_needs_qualified_pattern": {
		{13, 9, []string{"must name its enum", "IOError.NotFound"}},
		{14, 9, []string{"must name its enum", "ParseError.UnexpectedEOF"}},
	},

	// M11 — linearity L1-L6.
	"quantum/linear_unconsumed":           {{9, 5, []string{"q is not consumed"}}},
	"quantum/no_cloning_by_move":          {{11, 13, []string{"use of moved value q1"}}},
	"quantum/linear_used_twice":           {{11, 13, []string{"use of moved value q"}}},
	"quantum/linear_branches_must_agree":  {{10, 5, []string{"branches disagree about q"}}},
	"quantum/linear_not_captured":         {{11, 17, []string{"closure cannot capture q"}}},
	"quantum/linear_not_consumed_in_loop": {{10, 26, []string{"consumed inside a loop"}}},

	// M10 — returns on every path, main's signature.
	"decl/missing_return":             {{12, 1, []string{"missing return", "classify"}}},
	"decl/main_takes_no_parameters":   {{8, 11, []string{"main takes no parameters"}}},
	"decl/main_bad_result":            {{8, 16, []string{"nothing or an error set"}}},
	"decl/main_not_called_explicitly": {{9, 5, []string{"must not be called explicitly"}}},

	// M9 — error sets, try, unhandled errors.
	"errors/try_requires_superset":       {{16, 10, []string{"try propagates ParseError", "not a subset", "IOError"}}},
	"errors/unhandled_is_compile_error":  {{14, 5, []string{"unhandled error result", "divide"}}},
	"errors/try_needs_a_fallible_caller": {{15, 13, []string{"no error position"}}},
	"errors/try_on_infallible_call":      {{15, 10, []string{"try needs a call that can fail", "double"}}},
	"errors/try_needs_zero_values":       {{20, 13, []string{"zero value of every other result", "Shape has none"}}},
	"errors/unread_error_binding":        {{15, 11, []string{"err holds an error that is never read"}}},
	// M9 — returns on every path.

	// Phase 4 suite growth — one case per MUST in chapters 01–06.
	"lexical/quantum_keyword_reserved":                 {{11, 5, []string{"measure is a reserved word"}}},
	"types/empty_map_literal_needs_annotation":         {{9, 10, []string{"cannot infer"}}},
	"types/enum_not_comparable_to_nil":                 {{15, 10, []string{"nil"}}},
	"types/func_has_no_zero_value":                     {{9, 9, []string{"no zero value"}}},
	"types/map_key_struct_with_array_field":            {{13, 21, []string{"hashable"}}},
	"types/narrowing_not_on_field":                     {{16, 19, []string{"narrowed"}}},
	"types/narrowing_not_through_and":                  {{17, 17, []string{"narrowed"}}},
	"types/nil_not_assignable_to_plain":                {{9, 18, []string{"nil"}}},
	"types/nullable_not_assignable_to_plain":           {{14, 18, []string{"?int"}}},
	"types/struct_identity_is_nominal":                 {{17, 22, []string{"Celsius"}}},
	"types/union_has_no_zero_value":                    {{12, 9, []string{"no zero value"}}},
	"types/union_not_assignable_to_member":             {{13, 22, []string{"IOError"}}},
	"types/union_not_comparable_to_nil":                {{12, 10, []string{"nil"}}},
	"decl/assign_to_undeclared":                        {{9, 5, []string{"count"}}},
	"decl/const_initializer_not_constant":              {{12, 16, []string{"constant expression"}}},
	"decl/local_visible_only_after_declaration":        {{9, 11, []string{"undefined"}}},
	"decl/multi_valued_call_single_name":               {{13, 10, []string{"multi-valued call"}}},
	"expr/operands_must_be_identical_types":            {{9, 21, []string{"mismatched types"}}},
	"errors/try_multi_valued_nested":                   {{15, 11, []string{"multi-valued"}}},
	"quantum/try_with_live_linear":                     {{16, 13, []string{"try"}}},
	"control/continue_outside_loop":                    {{10, 9, []string{"continue"}}},
	"control/for_does_not_terminate":                   {{12, 1, []string{"missing return"}}},
	"control/for_init_scoped_to_loop":                  {{12, 11, []string{"undefined"}}},
	"control/while_true_with_break_does_not_terminate": {{12, 1, []string{"missing return"}}},
	"errors/unnarrowed_error_only_compares_to_nil":     {{20, 10, []string{"cannot use ?IOError as IOError in the call to show"}}},
	"match/arm_bindings_are_scoped_to_the_arm":         {{17, 30, []string{"undefined"}}},
	"match/duplicate_nil_arm":                          {{17, 9, []string{"a match may have at most one nil arm"}}},
	"match/duplicate_wildcard":                         {{18, 9, []string{"duplicate"}}},
	"match/nil_arm_forbidden_when_narrowed":            {{17, 13, []string{"nil"}}},
	"quantum/linear_match_arms_must_agree":             {{19, 5, []string{"q"}}},
	"quantum/linear_not_consumed_in_while":             {{11, 17, []string{"inside a loop"}}},
	"quantum/linear_not_passed_to_spawn":               {{14, 18, []string{"spawn"}}},
	"quantum/linear_not_compared":                      {{10, 14, []string{"must not be compared"}}},

	// Phase 7 — quantum.
	"quantum/adjoint_needs_a_gate": {
		{17, 13, []string{"adjoint needs the name of a gate"}},
		{19, 16, []string{"controlled needs the name of a gate"}},
	},
	"quantum/blank_not_linear": {
		{13, 5, []string{"_ cannot discard a qubit, which is linear"}},
		{14, 5, []string{"_ cannot discard a qubit, which is linear"}},
	},
	"quantum/borrowed_and_consumed_in_one_call": {
		{14, 18, []string{"f borrows q, and another argument consumes it"}},
	},
	"quantum/borrowed_not_consumed": {
		{9, 13, []string{"cannot consume q, which is borrowed"}},
	},
	"quantum/borrows_must_be_distinct": {
		{17, 21, []string{"quantum.cnot borrows q twice, and two mut borrows must be distinct"}},
		{22, 24, []string{"quantum.cnot borrows the same qubits twice, and two mut borrows must be distinct"}},
		{23, 13, []string{"both borrows the same qubits twice, and two mut borrows must be distinct"}},
	},
	"quantum/consumed_in_short_circuit": {
		{10, 30, []string{"q is consumed only if the right side of && runs"}},
	},
	"quantum/gate_body_unitary": {
		{18, 5, []string{"a gate cannot call print"}},
		{19, 19, []string{"a gate cannot call half, which is not a gate"}},
		{20, 19, []string{"a gate cannot use the module-level var angle"}},
		{21, 5, []string{"a gate cannot call quantum.seed, which is not a gate"}},
		{22, 10, []string{"a gate cannot allocate a qubit"}},
		{23, 5, []string{"a gate cannot call discard"}},
		{24, 10, []string{"a gate cannot contain a function literal"}},
		{25, 17, []string{"a gate cannot range over a map, whose order differs from one run to the next"}},
		{28, 11, []string{"a gate cannot depend on a measurement outcome"}},
	},
	"quantum/gate_parameters": {
		{11, 15, []string{"q is not consumed"}},
		{11, 15, []string{"a gate borrows its qubits, so q must be `mut`"}},
		{15, 27, []string{"a gate cannot write to a classical argument, so n must not be `mut`"}},
	},
	"quantum/linear_method_value": {
		{16, 12, []string{"method release cannot be used as a value, because its receiver is linear"}},
	},
	"quantum/linear_module_var": {
		{8, 5, []string{"a module-level var cannot hold a qubit, which is linear"}},
	},
	"quantum/linear_not_assigned": {
		{13, 5, []string{"cannot assign to a qubit, which is linear: what it holds would be lost"}},
		{17, 5, []string{"cannot assign to a qubit, which is linear: what it holds would be lost"}},
		{21, 5, []string{"cannot assign to a qubit, which is linear: what it holds would be lost"}},
	},
	"quantum/live_at_break": {
		{12, 13, []string{"q is not consumed on this path"}},
	},
	"quantum/live_at_return": {
		{11, 9, []string{"q is not consumed on this path"}},
	},
	"quantum/no_cloning": {
		{13, 15, []string{"use of moved value q1"}},
	},
	"quantum/register_element_not_consumed": {
		{10, 13, []string{"cannot consume one qubit of a register"}},
		{11, 10, []string{"cannot consume one qubit of a register"}},
	},
	"quantum/struct_field_moves": {
		{13, 11, []string{"use of moved value p"}},
	},
	"quantum/struct_two_linear_fields": {
		{11, 5, []string{"p is not consumed"}},
		{12, 13, []string{"cannot move a out of Both, which has other linear fields"}},
		{13, 13, []string{"cannot move b out of Both, which has other linear fields"}},
	},
	"quantum/try_in_gate": {
		{16, 13, []string{"try returns early with an error, and this function has no error position to return it in"}},
		{16, 17, []string{"a gate cannot call readFile, which is not a gate"}},
		{17, 5, []string{"a gate cannot call print"}},
	},
	"quantum/wildcard_arm_not_linear": {
		{12, 9, []string{"a _ arm would drop a Slot, which is linear"}},
		{15, 9, []string{"_ cannot discard a qubit, which is linear"}},
	},

	// Phase 5 — concurrency.
	"concurrency/array_not_sendable_to_spawn":             {{16, 18, []string{"sendable"}}},
	"concurrency/chan_of_array_rejected":                  {{10, 21, []string{"sendable"}}},
	"concurrency/chan_of_func_rejected":                   {{9, 21, []string{"sendable"}}},
	"concurrency/range_over_channel_binds_one_name":       {{11, 12, []string{"binds one name"}}},
	"concurrency/select_case_must_communicate":            {{11, 14, []string{"a single send or receive"}}},
	"concurrency/select_one_default":                      {{11, 9, []string{"at most one default"}}},
	"concurrency/send_to_non_channel":                     {{10, 7, []string{"want a channel"}}},
	"concurrency/send_wrong_type":                         {{10, 11, []string{"cannot use string as int"}}},
	"concurrency/spawn_builtin_rejected":                  {{9, 11, []string{"spawn needs a declared function"}}},
	"concurrency/spawn_captures_array":                    {{11, 19, []string{"captures xs"}}},
	"concurrency/spawn_captures_assigned_local":           {{13, 15, []string{"captures n"}}},
	"concurrency/spawn_func_value":                        {{14, 11, []string{"sendable"}}},
	"concurrency/spawn_mut_parameter":                     {{19, 11, []string{"mut"}}},
	"concurrency/spawn_reaches_module_var":                {{21, 11, []string{"module-level var total"}}},
	"concurrency/spawn_reaches_module_var_by_mention":     {{22, 11, []string{"module-level var total"}}},
	"concurrency/spawn_reaches_module_var_through_method": {{23, 11, []string{"module-level var config"}}},
	"concurrency/spawn_try_rejected":                      {{13, 11, []string{"spawn cannot take a try"}}},
	"concurrency/struct_with_array_not_sendable":          {{15, 21, []string{"sendable"}}},
	"concurrency/two_value_receive_needs_zero_value":      {{15, 14, []string{"needs a zero value"}}},
	"quantum/linear_select_cases_must_agree":              {{10, 5, []string{"branches disagree about q"}}},
}

func TestConformanceCasesCheck(t *testing.T) {
	root := filepath.Join("..", "..", "conformance", "cases")
	if _, err := os.Stat(root); err != nil {
		t.Skipf("conformance suite not present: %v", err)
	}

	// Deeper files are modules the cases import, not cases.
	files, err := filepath.Glob(filepath.Join(root, "*", "*.ymr"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatalf("no conformance cases found under %s", root)
	}

	var pending []string
	for _, path := range files {
		rel, _ := filepath.Rel(root, path)
		t.Run(filepath.ToSlash(rel), func(t *testing.T) {
			src, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("reading case: %v", err)
			}
			hdr, err := parseHeader(string(src))
			if err != nil {
				t.Fatalf("malformed case header: %v", err)
			}
			name := filepath.ToSlash(rel)
			// The expectation table is keyed by case id, which is the path
			// without the extension — the same key run.py uses.
			caseID := strings.TrimSuffix(name, ".ymr")

			if _, errs := parser.ParseFile(name, string(src)); !errs.Empty() {
				// A compile-error case whose rule is syntactic stops at the
				// parser; TestConformanceCasesParse holds it to its asserted
				// message. Anything else failing to parse is a broken case.
				if len(hdr.compileError) > 0 {
					t.Skipf("rejected by the parser, which is where this rule lives")
				}
				t.Fatalf("case does not parse, which the Phase 1 gate should have caught:\n%s", errs.Render())
			}

			mods, errs, err := load.Load(path)
			if err != nil {
				t.Fatal(err)
			}
			if errs.Empty() {
				_, errs = check.Program(mods)
			}
			got := errs.All()

			if len(hdr.compileError) == 0 {
				// The other half of the gate, and the easier one to forget:
				// a case that is supposed to run must type-check clean. A
				// false positive here is as much a bug as a missed error.
				if len(got) != 0 {
					t.Fatalf("case must check clean, but the checker reported:\n%s", errs.Render())
				}
				return
			}

			wants, known := expected[caseID]
			if !known {
				pending = append(pending, caseID)
				t.Skipf("not yet implemented; expects a compile error mentioning %q", hdr.compileError)
			}

			if len(got) != len(wants) {
				t.Fatalf("got %d diagnostics, want %d:\n%s", len(got), len(wants), errs.Render())
			}
			for i, w := range wants {
				g := got[i]
				if g.Pos.Line != w.line || g.Pos.Column != w.col {
					t.Errorf("diagnostic %d at %d:%d, want %d:%d\n  %s",
						i, g.Pos.Line, g.Pos.Column, w.line, w.col, g.Msg)
				}
				for _, sub := range w.contains {
					if !strings.Contains(g.Msg, sub) {
						t.Errorf("diagnostic %d message %q does not contain %q", i, g.Msg, sub)
					}
				}
			}

			// What run.py will check, checked here too so the two agree.
			all := errs.Render()
			for _, sub := range hdr.compileError {
				if !strings.Contains(all, sub) {
					t.Errorf("no diagnostic contains %q, which the case header requires:\n%s", sub, all)
				}
			}
		})
	}

	if len(pending) > 0 {
		t.Logf("%d compile-error cases not yet implemented: %s",
			len(pending), strings.Join(pending, ", "))
	}
}

// TestTourChecks holds examples/tour.ymr to the same bar as a clean conformance
// case. It exercises the whole grammar in one file, so it is the broadest single
// check that a new rule has not become a false positive.
func TestTourChecks(t *testing.T) {
	path := filepath.Join("..", "..", "examples", "tour.ymr")
	mods, errs, err := load.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !errs.Empty() {
		t.Fatalf("tour does not load:\n%s", errs.Render())
	}
	if _, errs = check.Program(mods); !errs.Empty() {
		t.Fatalf("tour must check clean, but the checker reported:\n%s", errs.Render())
	}
}

// ---------------------------------------------------------------------------
// The `#@` header
//
// A deliberate second implementation of conformance/run.py's Case._parse. Go
// tests cannot call it, and shelling out to Python from a unit test is worse
// than 40 lines of duplication. TestHeaderParserAgreesWithRunPy pins the two
// together on the directives this file relies on.

type header struct {
	id           string
	compileError []string
	skip         string
}

func parseHeader(src string) (*header, error) {
	h := &header{}
	var block *[]string

	sc := bufio.NewScanner(strings.NewReader(src))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())

		// A blank line or an ordinary comment does not end the header; any
		// other non-directive line does. errors/unhandled_is_compile_error has
		// a blank line in the middle of its header and relies on this.
		if line == "" {
			continue
		}
		if !strings.HasPrefix(line, "#@") {
			if strings.HasPrefix(line, "#") {
				continue
			}
			break
		}

		rest := strings.TrimSpace(strings.TrimPrefix(line, "#@"))

		if strings.HasPrefix(rest, "|") {
			if block == nil {
				return nil, fmt.Errorf("continuation line with no block directive: %q", line)
			}
			*block = append(*block, strings.TrimPrefix(rest[1:], " "))
			continue
		}

		block = nil
		key, arg, _ := strings.Cut(rest, " ")
		arg = strings.TrimSpace(arg)

		switch key {
		case "case":
			h.id = arg
		case "compile-error":
			block = &h.compileError
		case "skip":
			if arg == "" {
				arg = "no reason given"
			}
			h.skip = arg
		case "spec", "exit", "stdout", "stdout-contains", "stderr-contains", "args", "stdin":
			// Not consulted here. The output directives are block directives,
			// so their continuation lines must still be absorbed.
			if key != "spec" && key != "exit" && key != "args" {
				var discard []string
				block = &discard
			}
		default:
			return nil, fmt.Errorf("unknown directive %q", key)
		}
	}
	return h, sc.Err()
}

// TestHeaderParserMatchesCaseIDs checks this file's header parser against the
// invariant run.py enforces: a case's declared id equals its path under cases/.
// If the two parsers disagree about where a header ends, this is where it shows.
func TestHeaderParserMatchesCaseIDs(t *testing.T) {
	root := filepath.Join("..", "..", "conformance", "cases")
	if _, err := os.Stat(root); err != nil {
		t.Skipf("conformance suite not present: %v", err)
	}

	files, err := filepath.Glob(filepath.Join(root, "*", "*.ymr"))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range files {
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		h, err := parseHeader(string(src))
		if err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}
		rel, _ := filepath.Rel(root, path)
		wantID := strings.TrimSuffix(filepath.ToSlash(rel), ".ymr")
		if h.id != wantID {
			t.Errorf("%s: header declares case %q, want %q", path, h.id, wantID)
		}
	}
	if len(files) == 0 {
		t.Fatal("no cases inspected")
	}
}

// TestExpectedTableHasNoStaleEntries guards the other direction: an entry for a
// case that no longer exists, or that no longer expects a compile error, is a
// silent hole in the gate.
func TestExpectedTableHasNoStaleEntries(t *testing.T) {
	root := filepath.Join("..", "..", "conformance", "cases")
	if _, err := os.Stat(root); err != nil {
		t.Skipf("conformance suite not present: %v", err)
	}
	for id := range expected {
		path := filepath.Join(root, filepath.FromSlash(id)+".ymr")
		src, err := os.ReadFile(path)
		if err != nil {
			t.Errorf("expected table names %q, which does not exist", id)
			continue
		}
		h, err := parseHeader(string(src))
		if err != nil {
			t.Errorf("%s: %v", id, err)
			continue
		}
		if len(h.compileError) == 0 {
			t.Errorf("expected table names %q, but that case does not declare a compile-error", id)
		}
	}
}
