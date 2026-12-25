//go:build linux

// Command crash tests what a trak file holds after a crash, using only the public
// package. docs/CRASH.md says what each part shows and how to run it (run.sh).
package main

import (
	"bytes"
	"fmt"
	"math/rand"
	"os"
	"strconv"
	"strings"

	trak "github.com/desx/trak/go"
)

const schema = "root r {\n  t: list(turn),\n}\nobject turn {\n  kind: enum(user, tool) = user,\n  text: text,\n  note: opt(str),\n}\n"

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		fatal("work, replay, kill, torn, full, eio, lock, follow, copy, bulkloss, stale")
	}
	cmds := map[string]func([]string){"work": work, "replay": replay, "kill": kill, "torn": torn,
		"full": full, "eio": eio, "lock": lock, "follow": follow, "copy": copying, "bulkloss": bulkloss, "stale": stale}
	f := cmds[args[0]]
	if f == nil {
		fatal("no such test: " + args[0])
	}
	f(args[1:])
}

func fatal(a ...any) { fmt.Fprintln(os.Stderr, a...); os.Exit(1) }

func must(err error) {
	if err != nil {
		panic(err)
	}
}

func atoi(s string) int { n, err := strconv.Atoi(s); must(err); return n }

// text is what the append of a version holds: which versions its group has, and
// filler that depends on nothing else, so that anyone can tell if it is right.
func text(v, first, last uint64, size int) string {
	r := rand.New(rand.NewSource(int64(v)))
	var b strings.Builder
	fmt.Fprintf(&b, "v%d g%d-%d n%d ", v, first, last, size)
	for b.Len() < size {
		b.WriteString(strconv.FormatUint(r.Uint64(), 36))
		b.WriteByte(" \n"[r.Intn(2)])
	}
	return b.String()
}

func turn(v, first, last uint64, size int) map[string]any {
	return map[string]any{"kind": "tool", "text": text(v, first, last, size), "note": "n"}
}

func read(f *trak.File, v uint64) (string, error) {
	a, err := f.Record(v)
	if err != nil {
		return "", err
	}
	view, err := f.At(v)
	if err != nil {
		return "", err
	}
	x, err := view.Get(a.Path + ".text")
	if err != nil {
		return "", err
	}
	l, ok := x.(trak.Leaf)
	if !ok {
		return "", fmt.Errorf("%s.text is a %T", a.Path, x)
	}
	b, err := l.Bytes()
	return string(b), err
}

// verify reads every version back and says what is wrong with the first bad one.
func verify(f *trak.File) error {
	n := f.Version()
	for v := uint64(1); v <= n; v++ {
		s, err := read(f, v)
		if err != nil {
			return fmt.Errorf("version %d: %w", v, err)
		}
		var got, first, last uint64
		var size int
		if _, err := fmt.Sscanf(s, "v%d g%d-%d n%d ", &got, &first, &last, &size); err != nil {
			return fmt.Errorf("version %d holds other text: %.40q", v, s)
		}
		if got != v || s != text(v, first, last, size) {
			return fmt.Errorf("version %d holds other text: %.40q", v, s)
		}
		if last > n {
			return fmt.Errorf("version %d is of the group %d-%d, but the file ends at %d", v, first, last, n)
		}
	}
	return nil
}

// sizes picks how long a text is: mostly short, sometimes over several pages.
func pick(r *rand.Rand, big int) int {
	if r.Intn(4) == 0 {
		return big/2 + r.Intn(big)
	}
	return 40 + r.Intn(400)
}

// step makes one append, group or bulk, and returns the version it reached.
func step(w *trak.Writer, r *rand.Rand, mode string, big int) error {
	if mode == "mix" {
		mode = []string{"one", "one", "one", "group", "bulk"}[r.Intn(5)]
	}
	v := w.Version()
	switch mode {
	case "one":
		_, err := w.Append("t", turn(v+1, v+1, v+1, pick(r, big)))
		return err
	case "group":
		n := uint64(2 + r.Intn(3))
		return w.Together(func(g *trak.Group) error {
			for i := v + 1; i <= v+n; i++ {
				if _, err := g.Append("t", turn(i, v+1, v+n, pick(r, big))); err != nil {
					return err
				}
			}
			return nil
		})
	case "biggroup": // over the 1 MiB that is held, so the last mark is changed in the file
		return w.Together(func(g *trak.Group) error {
			g.Append("t", turn(v+1, v+1, v+2, 100))
			_, err := g.Append("t", turn(v+2, v+1, v+2, 1<<20))
			return err
		})
	case "bulk":
		n := uint64(2 + r.Intn(6))
		return w.Bulk(func() error {
			for i := v + 1; i <= v+n; i++ {
				if _, err := w.Append("t", turn(i, i, i, pick(r, big))); err != nil {
					return err
				}
			}
			return nil
		})
	}
	panic(mode)
}

func open(name string, sync bool) (*trak.Writer, error) {
	return trak.OpenWriter(name, schema, &trak.Options{Sync: sync})
}

// work FILE sync|nosync MODE N BIG SEED: append, and write "ack VERSION SIZE" to
// stdout after each step returns. N 0 goes on until killed.
func work(a []string) {
	w, err := open(a[0], a[1] == "sync")
	if err != nil {
		fmt.Println("open:", err)
		os.Exit(3)
	}
	fmt.Printf("ack %d %d\n", w.Version(), w.Size())
	n, big, r := atoi(a[3]), atoi(a[4]), rand.New(rand.NewSource(int64(atoi(a[5]))))
	for i := 0; n == 0 || i < n; i++ {
		if err := step(w, r, a[2], big); err != nil {
			fmt.Println("error:", err)
			os.Exit(4)
		}
		// The size may take in an index line, which is not part of what is promised.
		rec, err := w.Record(w.Version())
		must(err)
		fmt.Printf("ack %d %d\n", w.Version(), rec.End)
	}
	must(w.Close())
}

func reopen(name string) error {
	w, err := open(name, false)
	if err != nil {
		return err
	}
	defer w.Close()
	if err := verify(w.File); err != nil {
		return err
	}
	v := w.Version()
	if _, err := w.Append("t", turn(v+1, v+1, v+1, 50)); err != nil {
		return err
	}
	return trak.Check(name, nil)
}

func equal(a, b []byte) bool { return bytes.Equal(a, b) }
