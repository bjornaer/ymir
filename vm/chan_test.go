package vm

import "testing"

// TestConcurrencyStress exercises every channel operation from many tasks at
// once. It earns its keep under `go test -race`, which CI runs: the checker's
// claim is that two tasks never share mutable storage, and this is where a hole
// in that claim, or in the VM's own sharing, would show.
func TestConcurrencyStress(t *testing.T) {
	const src = `module t

struct Job { id: int, name: string, at: Point, }
struct Point { x: int, y: int, }
enum Event { Done(Point), Failed(string), }

func (p: Point) sum() -> int { return p.x + p.y }

func worker(jobs: chan[Job], events: chan[Event], done: chan[bool]) {
    twice := func(n: int) -> int { return n * 2 }
    for j in jobs {
        j.at.x += twice(j.id)
        seen := [j.id]
        append(seen, j.at.sum())
        if j.id % 50 == 0 {
            events <- Failed(j.name)
        } else {
            events <- Done(j.at)
        }
    }
    done <- true
}

func main() {
    jobs := make_chan[Job]()
    events := make_chan[Event](3)
    done := make_chan[bool]()
    for w in range(0, 16) {
        spawn worker(jobs, events, done)
    }
    tag := "job"
    origin := Point{x: 0, y: 1}
    spawn func() {
        for i in range(1, 2001) {
            jobs <- Job{id: i, name: tag, at: origin}
        }
        close(jobs)
    }()

    total := 0
    failed := 0
    running := 16
    while running > 0 || total + failed < 0 {
        select {
            case e := <-events:
                match e {
                    Done(p) => { total += p.sum() },
                    Failed(_) => { failed += 1 },
                }
            case <-done:
                running -= 1
        }
    }
    for i in range(0, 3) {
        select {
            case e := <-events:
                match e {
                    Done(p) => { total += p.sum() },
                    Failed(_) => { failed += 1 },
                }
            case default:
        }
    }
    print(total, failed)
}
`
	// Each job yields 2*id + 1; multiples of 50 fail instead.
	want := 0
	for i := 1; i <= 2000; i++ {
		if i%50 != 0 {
			want += 2*i + 1
		}
	}
	for i := 0; i < 5; i++ {
		if got := runSrc(t, src); got != Int(int64(want)).Display()+" 40\n" {
			t.Fatalf("run %d: got %q, want %d 40", i, got, want)
		}
	}
}

// TestSelectIsFair: "one is chosen pseudo-randomly — this is normative".
func TestSelectIsFair(t *testing.T) {
	out := runSrc(t, `module t

func main() {
    a := make_chan[int](200)
    b := make_chan[int](200)
    for i in range(0, 200) {
        a <- i
        b <- i
    }
    x := 0
    y := 0
    for i in range(0, 200) {
        select {
            case <-a: x += 1
            case <-b: y += 1
        }
    }
    print(x > 0 && y > 0)
}
`)
	if out != "true\n" {
		t.Errorf("200 selects over two ready channels never chose one of them")
	}
}
