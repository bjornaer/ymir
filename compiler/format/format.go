// Package format rewrites Ymir source in its one standard layout.
//
// It works on tokens, not on a printed syntax tree, so what it may change is
// small: the space between two tokens on a line, indentation, blank lines, and
// a `;` at the end of a line. It never joins or splits lines, and Source checks
// that the tokens and comments came through unchanged before returning.
package format

import (
	"errors"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/bjornaer/ymir/compiler/ast"
	"github.com/bjornaer/ymir/compiler/diag"
	"github.com/bjornaer/ymir/compiler/lexer"
	"github.com/bjornaer/ymir/compiler/parser"
	"github.com/bjornaer/ymir/compiler/token"
)

// Source formats a file. A file that does not parse is returned as diagnostics.
func Source(name, src string) (string, *diag.List, error) {
	file, errs := parser.ParseFile(name, src)
	if !errs.Empty() {
		return "", errs, nil
	}
	toks := scan(name, src)
	out := render(layout(toks, literalBraces(file, toks)))
	if !slices.EqualFunc(toks, scan(name, out), func(a, b tok) bool {
		return a.Kind == b.Kind && a.Lit == b.Lit && slices.EqualFunc(a.comments, b.comments,
			func(x, y comment) bool { return x.text == y.text })
	}) {
		return "", errs, errors.New(name + ": internal: formatting would change the program, so it was left alone")
	}
	return out, errs, nil
}

// A tok is a token with the source text it came from and the comments before it.
type tok struct {
	token.Token
	text     string
	newlines int // line ends between it and whatever precedes it
	comments []comment
}

type comment struct {
	text     string
	newlines int // line ends before it: 0 for one that follows code
}

// scan lexes src, dropping statement ends that are only a newline, or a `;`
// that a newline makes redundant.
func scan(name, src string) []tok {
	l := lexer.New(name, src, diag.NewList(name, src))
	var out []tok
	at := 0 // the end of the last token kept
	for {
		t := l.Next()
		start := t.Pos.Offset
		if t.Kind == token.SEMI {
			if src[start] != ';' {
				continue
			}
			rest := strings.TrimLeft(src[start+1:], " \t\r")
			if rest == "" || rest[0] == '\n' || rest[0] == '#' {
				// Not a token, and not text between two either.
				src = src[:start] + " " + src[start+1:]
				continue
			}
		}
		k := tok{Token: t, text: src[start:l.Offset()]}
		for _, line := range strings.SplitAfter(src[at:start], "\n") {
			text, isComment := "", false
			if i := strings.IndexByte(line, '#'); i >= 0 {
				text, isComment = strings.TrimRight(line[i:], " \t\r\n"), true
			}
			if isComment {
				k.comments = append(k.comments, comment{text, k.newlines})
				k.newlines = 0
			}
			if strings.HasSuffix(line, "\n") {
				k.newlines++
			}
		}
		at = l.Offset()
		out = append(out, k)
		if t.Kind == token.EOF {
			return out
		}
	}
}

// literalBraces returns the offsets of the braces of struct and map literals,
// which are written tight where a block's are not. Only the parser can tell
// `if x {` from `x{`.
func literalBraces(file *ast.File, toks []tok) map[int]bool {
	tight := map[int]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.MapLit:
			tight[x.Lbrace.Offset], tight[x.Rbrace.Offset] = true, true
		case *ast.StructLit:
			tight[x.Rbrace.Offset] = true
			end := x.Type.End().Offset
			i, _ := slices.BinarySearchFunc(toks, end, func(t tok, at int) int { return t.Pos.Offset - at })
			tight[toks[i].Pos.Offset] = true
		}
		return true
	})
	return tight
}

// A line is one line of output.
type line struct {
	indent  int
	blank   bool // a blank line goes before it
	code    string
	arrow   int // where the `=>` of a match arm is in code, or 0
	comment string
}

// A bracket is one that is open. Brackets opened on one line indent once.
type bracket struct {
	line     int
	isSelect bool
}

func layout(toks []tok, tight map[int]bool) []line {
	var lines []line
	var open []bracket
	depth := func() int {
		n, last := 0, -1
		for _, b := range open {
			if b.line != last {
				n, last = n+1, b.line
			}
		}
		return n
	}

	var prev tok // the last token; Kind INVALID at the start of the file
	prevUnary := false
	startDepth := 0 // the brackets open when the current line started
	for i, t := range toks {
		closes := t.Kind == token.RPAREN || t.Kind == token.RBRACK || t.Kind == token.RBRACE

		// The indentation of a line starting here, and of a comment before it.
		inner := depth()
		outer := inner
		if len(open) > 0 && open[len(open)-1].isSelect && t.Kind != token.CASE {
			inner++ // a statement of a select case
		}
		if closes {
			n := len(open)
			for j := i; n > 0 && isCloser(toks[j].Kind) && (j == i || toks[j].newlines == 0 && len(toks[j].comments) == 0); j++ {
				n--
			}
			saved := open
			open = open[:n]
			outer = depth()
			open = saved
		} else {
			outer = inner
			if continues(prev.Kind) && !prevUnary {
				outer++
			}
		}

		afterOpen := isOpener(prev.Kind) || prev.Kind == token.INVALID
		for _, c := range t.comments {
			if c.newlines == 0 && len(lines) > 0 && lines[len(lines)-1].comment == "" {
				lines[len(lines)-1].comment = c.text
			} else {
				lines = append(lines, line{indent: inner, blank: c.newlines > 1 && !afterOpen, comment: c.text})
			}
			afterOpen = false
		}
		if t.Kind == token.EOF {
			break
		}

		newLine := t.newlines > 0 || len(lines) == 0
		if newLine {
			lines = append(lines, line{indent: outer, blank: t.newlines > 1 && !afterOpen && !closes})
			startDepth = len(open)
		}
		cur := &lines[len(lines)-1]

		unary := (t.Kind == token.SUB || t.Kind == token.NOT || t.Kind == token.CHAN_OP) && !endsOperand(prev.Kind)
		if !newLine && spaced(prev, t, prevUnary, unary, startsDecl(toks, i-1), tight) {
			cur.code += " "
		}
		if t.Kind == token.FATARROW && cur.arrow == 0 && len(open) == startDepth {
			cur.arrow = len(cur.code)
		}
		cur.code += t.text

		switch {
		case isOpener(t.Kind):
			open = append(open, bracket{len(lines) - 1, prev.Kind == token.SELECT})
		case closes && len(open) > 0:
			open = open[:len(open)-1]
		}
		prev, prevUnary = t, unary
	}
	return lines
}

func isOpener(k token.Kind) bool {
	return k == token.LPAREN || k == token.LBRACK || k == token.LBRACE
}

func isCloser(k token.Kind) bool {
	return k == token.RPAREN || k == token.RBRACK || k == token.RBRACE
}

// continues reports whether a line ending in k goes on in the next one.
func continues(k token.Kind) bool {
	return k.IsOperator() && k != token.INC && k != token.DEC
}

// endsOperand reports whether an operator after k is binary.
func endsOperand(k token.Kind) bool {
	switch k {
	case token.IDENT, token.INT, token.FLOAT, token.IMAG, token.STRING,
		token.TRUE, token.FALSE, token.NIL, token.RPAREN, token.RBRACK, token.RBRACE:
		return true
	}
	return false
}

// startsDecl reports whether toks[i] is the `func` of a declaration, so that a
// receiver after it is set apart: `func (p: P)`, but `func(int) -> int`.
func startsDecl(toks []tok, i int) bool {
	return i >= 0 && toks[i].Kind == token.FUNC &&
		(toks[i].newlines > 0 || i == 0 || toks[i-1].Kind == token.EXPORT || toks[i-1].Kind == token.SEMI)
}

// spaced reports whether a space goes between two tokens on one line.
func spaced(a, b tok, aUnary, bUnary, aDecl bool, tight map[int]bool) bool {
	switch a.Kind {
	case token.LPAREN, token.LBRACK, token.PERIOD, token.QUESTION:
		return false
	case token.LBRACE:
		return b.Kind != token.RBRACE && !tight[a.Pos.Offset]
	}
	if aUnary {
		return false
	}
	switch b.Kind {
	case token.RPAREN, token.RBRACK, token.COMMA, token.PERIOD, token.COLON, token.INC, token.DEC:
		return false
	case token.SEMI:
		return a.Kind == token.FOR || a.Kind == token.SEMI
	case token.RBRACE:
		return !tight[b.Pos.Offset]
	case token.LBRACE:
		// `Point{`, but `x := {` and `[{`.
		return !tight[b.Pos.Offset] || !endsOperand(a.Kind)
	case token.LPAREN:
		switch a.Kind {
		case token.FUNC:
			return aDecl
		case token.DISCARD, token.MEASURE, token.QUBIT, token.RESET:
			return false // these are called like functions
		}
		return !endsOperand(a.Kind)
	case token.LBRACK:
		return !endsOperand(a.Kind)
	}
	return true
}

// render writes the lines out, aligning the arrows of neighbouring match arms
// and the comments that follow neighbouring lines of code.
func render(lines []line) string {
	align(lines, func(l line) int { return l.arrow }, func(l *line, pad string) {
		l.code = l.code[:l.arrow] + pad + l.code[l.arrow:]
	})
	align(lines, func(l line) int {
		if l.comment == "" {
			return 0
		}
		return len(l.code)
	}, func(l *line, pad string) { l.code += pad + "  " })

	var b strings.Builder
	for _, l := range lines {
		if l.blank {
			b.WriteByte('\n')
		}
		b.WriteString(strings.Repeat("    ", l.indent))
		b.WriteString(l.code)
		b.WriteString(l.comment)
		b.WriteByte('\n')
	}
	return b.String()
}

// align pads each run of neighbouring lines at one indentation to a common
// column. at gives the byte offset in a line's code to pad, or 0 for none.
func align(lines []line, at func(line) int, pad func(*line, string)) {
	width := func(l line) int { return utf8.RuneCountInString(l.code[:at(l)]) }
	for i := 0; i < len(lines); {
		if at(lines[i]) == 0 {
			i++
			continue
		}
		end, most := i, 0
		for end < len(lines) && at(lines[end]) > 0 && lines[end].indent == lines[i].indent &&
			(end == i || !lines[end].blank) {
			most = max(most, width(lines[end]))
			end++
		}
		for ; i < end; i++ {
			pad(&lines[i], strings.Repeat(" ", most-width(lines[i])))
		}
	}
}
