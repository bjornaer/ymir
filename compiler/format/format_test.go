package format_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bjornaer/ymir/compiler/format"
	"github.com/bjornaer/ymir/compiler/parser"
)

func formatted(t *testing.T, name, src string) string {
	t.Helper()
	out, errs, err := format.Source(name, src)
	if err != nil {
		t.Fatal(err)
	}
	if !errs.Empty() {
		t.Fatalf("%s", errs.Render())
	}
	return out
}

// TestLayout is the standard layout, one thing at a time.
func TestLayout(t *testing.T) {
	const messy = `

# header


module   t
import stdlib.math   as m
export   struct P{x:int,y : ?int ,}
func(p:mut P)move( f:func( int )->int )->(int,?error){

  return f( -p.x+1 ),nil ;
}
func main( ) {
x:=[ 1,2 ][0] ; y := -x   # why
longer := {"a" : 1}# and why
p := P {x:1,y:nil}
    if !( x==-3 )&&p.x>0 { print( P{x:2,y:3}.x ) }
    match  s {
      Circle(r) => print(r),
         Origin=> {
   x ++
      },
    # last
    }
 select{
 case v:=<-ch:
 print(v)

 case default : print( "a  b" )
 }
 for i:=0;i<3;i++ { }
 total := x +
 y
 call(1, func() {
 ch<-1
 })
 call(
 [
 1,
 ],
 )
 t := (1,)

}
`
	const want = `# header

module t
import stdlib.math as m
export struct P { x: int, y: ?int, }
func (p: mut P) move(f: func(int) -> int) -> (int, ?error) {
    return f(-p.x + 1), nil
}
func main() {
    x := [1, 2][0]; y := -x  # why
    longer := {"a": 1}       # and why
    p := P{x: 1, y: nil}
    if !(x == -3) && p.x > 0 { print(P{x: 2, y: 3}.x) }
    match s {
        Circle(r) => print(r),
        Origin    => {
            x++
        },
        # last
    }
    select {
        case v := <-ch:
            print(v)

        case default: print("a  b")
    }
    for i := 0; i < 3; i++ {}
    total := x +
        y
    call(1, func() {
        ch <- 1
    })
    call(
        [
            1,
        ],
    )
    t := (1,)
}
`
	if got := formatted(t, "t.ymr", messy); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

// TestIdempotent formats every source file in the repository twice. Source
// itself refuses a result whose tokens or comments differ.
func TestIdempotent(t *testing.T) {
	n := 0
	err := filepath.WalkDir(filepath.Join("..", ".."), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".ymr") {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if _, errs := parser.ParseFile(path, string(b)); !errs.Empty() {
			return nil // a case about a syntax error
		}
		n++
		once := formatted(t, path, string(b))
		if twice := formatted(t, path, once); twice != once {
			t.Errorf("%s changes when formatted again:\n%s\nthen:\n%s", path, once, twice)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n < 300 {
		t.Fatalf("only %d files found", n)
	}
}
