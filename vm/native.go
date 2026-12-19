package vm

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// The part of the standard library that Ymir cannot express. Each entry is the
// body of a function whose declaration, and so whose types, are in
// stdlib/*.ymr (see bytecode.OpNative). An error returned here is a panic.
//
// None builds a struct or an enum: those belong to the Ymir side, which turns
// the plain values returned here into them.
var natives = map[string]func(v *VM, a []Value) ([]Value, error){
	"stdlib.math.sqrt":  onFloat(math.Sqrt),
	"stdlib.math.sin":   onFloat(math.Sin),
	"stdlib.math.cos":   onFloat(math.Cos),
	"stdlib.math.tan":   onFloat(math.Tan),
	"stdlib.math.asin":  onFloat(math.Asin),
	"stdlib.math.acos":  onFloat(math.Acos),
	"stdlib.math.atan":  onFloat(math.Atan),
	"stdlib.math.exp":   onFloat(math.Exp),
	"stdlib.math.log":   onFloat(math.Log),
	"stdlib.math.log2":  onFloat(math.Log2),
	"stdlib.math.log10": onFloat(math.Log10),
	"stdlib.math.floor": onFloat(math.Floor),
	"stdlib.math.ceil":  onFloat(math.Ceil),
	"stdlib.math.round": onFloat(math.Round),
	"stdlib.math.abs":   onFloat(math.Abs),
	"stdlib.math.min":   onFloats(math.Min),
	"stdlib.math.max":   onFloats(math.Max),
	"stdlib.math.atan2": onFloats(math.Atan2),

	"stdlib.strings.split": func(_ *VM, a []Value) ([]Value, error) {
		return one(stringArray(strings.Split(a[0].String(), a[1].String())))
	},
	"stdlib.strings.fields": func(_ *VM, a []Value) ([]Value, error) {
		return one(stringArray(strings.Fields(a[0].String())))
	},
	"stdlib.strings.join": func(_ *VM, a []Value) ([]Value, error) {
		return one(Str(strings.Join(goStrings(a[0]), a[1].String())))
	},
	"stdlib.strings.sorted": func(_ *VM, a []Value) ([]Value, error) {
		xs := goStrings(a[0])
		slices.Sort(xs)
		return one(stringArray(xs))
	},
	"stdlib.strings.trim":  onString(strings.TrimSpace),
	"stdlib.strings.upper": onString(strings.ToUpper),
	"stdlib.strings.lower": onString(strings.ToLower),
	"stdlib.strings.find": func(_ *VM, a []Value) ([]Value, error) {
		return one(Int(int64(strings.Index(a[0].String(), a[1].String()))))
	},
	"stdlib.strings.replace": func(_ *VM, a []Value) ([]Value, error) {
		return one(Str(strings.ReplaceAll(a[0].String(), a[1].String(), a[2].String())))
	},
	"stdlib.strings.repeat": func(_ *VM, a []Value) ([]Value, error) {
		s, n := a[0].String(), a[1].N
		if n < 0 || (len(s) > 0 && n > math.MaxInt32/int64(len(s))) {
			return nil, fmt.Errorf("repeat count out of range: %d", n)
		}
		return one(Str(strings.Repeat(s, int(n))))
	},
	"stdlib.strings.slice": func(_ *VM, a []Value) ([]Value, error) {
		s, from, to := a[0].String(), a[1].N, a[2].N
		n := int64(len(s))
		if from < 0 || to < from || to > n {
			return nil, fmt.Errorf("slice out of range [%d:%d] with length %d", from, to, n)
		}
		// A string is valid UTF-8 (chapter 02 §string), so no cut may land
		// inside a character.
		for _, at := range []int64{from, to} {
			if at < n && !utf8.RuneStart(s[at]) {
				return nil, fmt.Errorf("slice [%d:%d] splits the character at byte %d", from, to, at)
			}
		}
		return one(Str(s[from:to]))
	},
	"stdlib.strings.from_chars": func(_ *VM, a []Value) ([]Value, error) {
		var b strings.Builder
		for _, c := range a[0].AsArray().Elems {
			if c.N < 0 || c.N > utf8.MaxRune || !utf8.ValidRune(rune(c.N)) {
				return nil, fmt.Errorf("%d is not a Unicode scalar value", c.N)
			}
			b.WriteRune(rune(c.N))
		}
		return one(Str(b.String()))
	},
	"stdlib.strings.format_float": func(_ *VM, a []Value) ([]Value, error) {
		if a[1].N < 0 || a[1].N > 1000 {
			return nil, fmt.Errorf("decimals out of range: %d", a[1].N)
		}
		return one(Str(strconv.FormatFloat(a[0].F, 'f', int(a[1].N), 64)))
	},
	"stdlib.strings.scan_int": func(_ *VM, a []Value) ([]Value, error) {
		n, err := strconv.ParseInt(a[0].String(), 10, 64)
		return []Value{Int(n), scanCode(err)}, nil
	},
	"stdlib.strings.scan_float": func(_ *VM, a []Value) ([]Value, error) {
		f, err := strconv.ParseFloat(a[0].String(), 64)
		return []Value{Float(f), scanCode(err)}, nil
	},

	"stdlib.io.read": func(_ *VM, a []Value) ([]Value, error) {
		b, err := os.ReadFile(a[0].String())
		return text(b, err)
	},
	"stdlib.io.read_stdin": func(*VM, []Value) ([]Value, error) {
		stdin.Lock()
		defer stdin.Unlock()
		b, err := io.ReadAll(stdin.r)
		return text(b, err)
	},
	"stdlib.io.next_line": func(*VM, []Value) ([]Value, error) {
		stdin.Lock()
		defer stdin.Unlock()
		s, err := stdin.r.ReadString('\n')
		if errors.Is(err, io.EOF) {
			if s == "" {
				return []Value{Str(""), Int(ioEOF), Str("")}, nil
			}
			err = nil // the last line, with no newline after it
		}
		return text([]byte(strings.TrimSuffix(strings.TrimSuffix(s, "\n"), "\r")), err)
	},
	"stdlib.io.store": func(_ *VM, a []Value) ([]Value, error) {
		flags := os.O_WRONLY | os.O_CREATE | os.O_TRUNC
		if a[2].IsTrue() {
			flags = os.O_WRONLY | os.O_CREATE | os.O_APPEND
		}
		f, err := os.OpenFile(a[0].String(), flags, 0o666)
		if err == nil {
			_, err = f.WriteString(a[1].String())
			// A full disk may be reported only now.
			err = errors.Join(err, f.Close())
		}
		return []Value{ioCode(err), ioMessage(err)}, nil
	},
	"stdlib.io.write": func(v *VM, a []Value) ([]Value, error) {
		_, err := io.WriteString(v.out, a[0].String())
		return nil, err
	},
	"stdlib.io.write_error": func(_ *VM, a []Value) ([]Value, error) {
		_, err := io.WriteString(os.Stderr, a[0].String())
		return nil, err
	},

	"stdlib.os.args": func(v *VM, _ []Value) ([]Value, error) {
		return one(stringArray(v.Args))
	},
	"stdlib.os.lookup": func(_ *VM, a []Value) ([]Value, error) {
		s, ok := os.LookupEnv(a[0].String())
		return []Value{Str(strings.ToValidUTF8(s, "\uFFFD")), Bool(ok)}, nil
	},
	"stdlib.os.exit": func(_ *VM, a []Value) ([]Value, error) {
		// The system keeps only the low byte, so 256 would report success.
		if a[0].N < 0 || a[0].N > 255 {
			return nil, fmt.Errorf("exit status out of range: %d", a[0].N)
		}
		return nil, &Exit{Code: int(a[0].N)}
	},

	"stdlib.time.now": func(*VM, []Value) ([]Value, error) {
		return one(Float(float64(time.Now().UnixNano()) / 1e9))
	},
	"stdlib.time.clock": func(*VM, []Value) ([]Value, error) {
		return one(Float(time.Since(started).Seconds()))
	},
	"stdlib.time.sleep": func(_ *VM, a []Value) ([]Value, error) {
		ns := a[0].F * 1e9
		switch {
		case math.IsNaN(ns):
			return nil, errors.New("cannot sleep for NaN seconds")
		case ns >= math.MaxInt64:
			time.Sleep(math.MaxInt64)
		default:
			time.Sleep(time.Duration(ns))
		}
		return nil, nil
	},
}

// Exit ends the program with a status, whatever its tasks are doing. Run
// returns it as its error.
type Exit struct{ Code int }

func (e *Exit) Error() string { return "exit status " + strconv.Itoa(e.Code) }

// native runs a native over its parameters and pushes its results.
func (v *VM) native(name string, args []Value) error {
	f, ok := natives[name]
	if !ok {
		return v.panicf("internal: no native %s", name)
	}
	results, err := f(v, args)
	var exit *Exit
	if errors.As(err, &exit) {
		return exit
	}
	if err != nil {
		return v.newPanic(err.Error())
	}
	v.stack = append(v.stack, results...)
	return nil
}

var started = time.Now()

// stdin is shared by every task, and buffered across reads.
var stdin = struct {
	sync.Mutex
	r *bufio.Reader
}{r: bufio.NewReader(os.Stdin)}

// What an io native reports, matched by `failure` in stdlib/io.ymr.
const (
	ioOK = iota
	ioNotFound
	ioDenied
	ioNotText
	ioOther
	ioEOF
)

func ioCode(err error) Value {
	switch {
	case err == nil:
		return Int(ioOK)
	case errors.Is(err, fs.ErrNotExist):
		return Int(ioNotFound)
	case errors.Is(err, fs.ErrPermission):
		return Int(ioDenied)
	}
	return Int(ioOther)
}

func ioMessage(err error) Value {
	if err == nil {
		return Str("")
	}
	return Str(strings.ToValidUTF8(err.Error(), "\uFFFD"))
}

// text returns what was read, the code and the message.
func text(b []byte, err error) ([]Value, error) {
	if err == nil && !utf8.Valid(b) {
		return []Value{Str(""), Int(ioNotText), Str("")}, nil
	}
	if err != nil {
		b = nil
	}
	return []Value{Str(string(b)), ioCode(err), ioMessage(err)}, nil
}

// scanCode is 0 for a number, 1 for text that is not one, and 2 for one that is
// out of range.
func scanCode(err error) Value {
	switch {
	case err == nil:
		return Int(0)
	case errors.Is(err, strconv.ErrRange):
		return Int(2)
	}
	return Int(1)
}

func one(x Value) ([]Value, error) { return []Value{x}, nil }

func onFloat(f func(float64) float64) func(*VM, []Value) ([]Value, error) {
	return func(_ *VM, a []Value) ([]Value, error) { return one(Float(f(a[0].F))) }
}

func onFloats(f func(x, y float64) float64) func(*VM, []Value) ([]Value, error) {
	return func(_ *VM, a []Value) ([]Value, error) { return one(Float(f(a[0].F, a[1].F))) }
}

func onString(f func(string) string) func(*VM, []Value) ([]Value, error) {
	return func(_ *VM, a []Value) ([]Value, error) { return one(Str(f(a[0].String()))) }
}

func stringArray(xs []string) Value {
	elems := make([]Value, len(xs))
	for i, x := range xs {
		elems[i] = Str(strings.ToValidUTF8(x, "\uFFFD"))
	}
	return MakeArray(elems)
}

func goStrings(v Value) []string {
	elems := v.AsArray().Elems
	xs := make([]string, len(elems))
	for i, e := range elems {
		xs[i] = e.String()
	}
	return xs
}
