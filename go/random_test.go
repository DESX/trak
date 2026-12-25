package trak

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// unit is a stretch of a file that is kept or lost as one: a schema, an index line,
// an append, or a whole group.
type unit struct{ start, end int }

// randomFile writes a file of several schemas, groups, removals and index lines, and
// returns its bytes, its units and its last schema.
func randomFile(t *testing.T, rng *rand.Rand, name string) ([]byte, []unit, string) {
	schema := func(n int) string {
		s := "root r {\n  a: list(num) = 1,\n  t: list(text),\n  o: list({ s: str, n: num = 7, in: opt({ k: num }), l: list(str) }),\n"
		for i := range n {
			s += fmt.Sprintf("  f%d: list(str),\n", i)
		}
		return s + "}\n"
	}
	os.Remove(name)
	schemas, last := rng.IntN(5), ""
	for n := 0; n <= schemas; n++ {
		last = schema(n)
		w := create(t, name, last, 1+rng.IntN(12))
		type adder interface {
			Append(string, any) (Append, error)
			Remove(string) (Append, error)
			Restore(string) (Append, error)
		}
		one := func(to adder) {
			var err error
			switch k := rng.IntN(9); k {
			case 0, 1:
				_, err = to.Append("a", rng.IntN(1000))
			case 2:
				_, err = to.Append("t", strings.Repeat("some text\n", rng.IntN(20)))
			case 3: // text that looks like the file it is in
				b, _ := os.ReadFile(name)
				i := rng.IntN(len(b))
				_, err = to.Append("t", b[i:min(len(b), i+rng.IntN(300))])
			case 4:
				v := map[string]any{"s": "x", "n": 6 + rng.IntN(2)}
				if rng.IntN(2) == 0 {
					v["in"] = map[string]any{"k": 1}
				}
				_, err = to.Append("o", v)
			case 5:
				_, err = to.Append(fmt.Sprintf("o.%d.l", rng.IntN(3)), "deep")
			case 6:
				if n > 0 {
					_, err = to.Append(fmt.Sprintf("f%d", rng.IntN(n)), "new")
				}
			default:
				item := fmt.Sprintf("a.%d", rng.IntN(3))
				if _, err = to.Remove(item); err != nil {
					_, err = to.Restore(item)
				}
			}
			if err != nil && !errors.Is(err, ErrNotFound) {
				var v *ValueError
				if !errors.As(err, &v) {
					t.Fatal(err)
				}
			}
		}
		for range rng.IntN(12) {
			if rng.IntN(3) > 0 {
				one(w)
				continue
			}
			if err := w.Together(func(g *Group) error {
				for range 1 + rng.IntN(4) {
					one(g)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}
		w.Close()
	}
	b, _ := os.ReadFile(name)
	f, err := NewFile(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	var units []unit
	for e := int64(len(b)); e > firstRecord; {
		r, err := f.rawRecord(e)
		if err != nil {
			t.Fatal(err)
		}
		if r.More {
			units[len(units)-1].start = int(r.Start)
		} else {
			units = append(units, unit{int(r.Start), int(r.End)})
		}
		e = r.Start
	}
	return b, units, last
}

// spoil changes, drops or puts in bytes at a few places. It returns the new bytes,
// where the last unit that is whole ends in them, and what it did.
func spoil(rng *rand.Rand, whole []byte, units []unit) (b []byte, keep int, did string) {
	b = bytes.Clone(whole)
	from := make([]int, len(b)) // where each byte came from
	for i := range from {
		from[i] = i
	}
	for range 1 + rng.IntN(3) {
		if len(b) == 0 {
			break
		}
		at := rng.IntN(len(b))
		if rng.IntN(2) == 0 { // near a record's line, or in it
			u := units[rng.IntN(len(units))]
			if i := slices.Index(from, u.end-1); i >= 0 {
				at = max(0, i-rng.IntN(60))
			}
		}
		n := 1
		if rng.IntN(3) == 0 {
			n = 1 + rng.IntN(100)
		}
		switch rng.IntN(3) {
		case 0:
			c := "~\n=&#[]- .AZaz019"[rng.IntN(17)]
			if rng.IntN(2) == 0 {
				c = b[at] ^ 1<<rng.IntN(8)
			}
			did += fmt.Sprintf("byte %d %q to %q; ", at, b[at], c)
			if c != b[at] {
				b[at], from[at] = c, -1
			}
		case 1:
			n = min(n, len(b)-at)
			did += fmt.Sprintf("%d dropped at %d; ", n, at)
			b, from = slices.Delete(b, at, at+n), slices.Delete(from, at, at+n)
		case 2:
			var in []byte
			if rng.IntN(2) == 0 { // bytes of the file itself
				i := rng.IntN(len(whole))
				in = whole[i:min(len(whole), i+n)]
			} else {
				for range n {
					in = append(in, "~\n=&#[]- .AZaz019"[rng.IntN(17)])
				}
			}
			did += fmt.Sprintf("%q put in at %d; ", in, at)
			b = slices.Insert(b, at, in...)
			for range in {
				from = slices.Insert(from, at, -1)
			}
		}
	}
	where := map[int]int{}
	for i, o := range from {
		if o >= 0 {
			where[o] = i
		}
	}
	for _, u := range units {
		s, ok := where[u.start]
		if !ok {
			continue
		}
		for i := u.start; ok && i < u.end; i++ {
			var p int
			p, ok = where[i]
			ok = ok && p == s+i-u.start
		}
		if ok {
			keep = max(keep, s+u.end-u.start)
		}
	}
	return b, keep, did
}

// TestRandomDamage spoils files anywhere. A writer must then refuse the file, or
// keep every record that is whole; and no reader may panic, also while the file
// grows under it. TRAK_DAMAGE sets how many files each part spoils, and TRAK_SEED a
// seed, so that a run on another seed finds what the default one doesn't; a failure
// names its seed.
func TestRandomDamage(t *testing.T) {
	rounds := 60
	if n, err := strconv.Atoi(os.Getenv("TRAK_DAMAGE")); err == nil {
		rounds = n
	}
	var seed uint64
	if v, err := strconv.ParseUint(os.Getenv("TRAK_SEED"), 10, 64); err == nil {
		seed = v
	}
	for part := range 8 {
		t.Run(strconv.Itoa(part), func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			took := 0
			for i := range rounds {
				rng := rand.New(rand.NewPCG(seed<<8|uint64(part), uint64(i)))
				whole, units, schema := randomFile(t, rng, filepath.Join(dir, "whole"))
				for j := range 8 {
					b, keep, did := spoil(rng, whole, units)
					what := fmt.Sprintf("TRAK_SEED=%d, part %d, file %d.%d: %s", seed, part, i, j, did)
					if spoiled(t, what, filepath.Join(dir, "x"), b, keep, []string{"", schema}[j%2]) {
						took++
					}
					if j == 0 {
						readGrowing(t, what, filepath.Join(dir, "grows"), b, rng.IntN(len(b)+1))
					}
					if t.Failed() {
						os.WriteFile(filepath.Join(os.TempDir(), "trak-spoiled.trak"), b, 0o644)
						return
					}
				}
			}
			if took == 0 || took == rounds*8 {
				t.Errorf("writers took %d of %d files: the test shows nothing", took, rounds*8)
			}
		})
	}
}

// spoiled opens a spoiled file for reading, then for writing, and reports whether
// the writer took it.
func spoiled(t *testing.T, what, name string, b []byte, keep int, schema string) bool {
	defer reportPanic(t, what)
	os.WriteFile(name, b, 0o644)
	tryRead(t, b)
	f, rerr := Open(name)
	var damage error
	if rerr == nil {
		damage = f.Damage()
		if small := f.damageIn(5); (small == nil) != (damage == nil) && !errors.Is(small, io.ErrUnexpectedEOF) {
			t.Errorf("%s: read whole, damage is %v; in pieces, %v", what, damage, small)
		}
		f.Close()
	}
	w, err := OpenWriter(name, schema, nil)
	if err == nil {
		w.Close()
	}
	got, _ := os.ReadFile(name)
	switch {
	case err != nil && !bytes.Equal(got, b):
		t.Errorf("%s: the writer refused the file and changed it", what)
	case err == nil && (len(got) < keep || !bytes.Equal(got[:keep], b[:keep])):
		t.Errorf("%s: the writer lost whole records: they end at %d of %d", what, keep, len(b))
	case rerr == nil && err == nil && damage != nil:
		t.Errorf("%s: the writer took a file the reader calls damaged: %v", what, damage)
	}
	return err == nil
}

// readGrowing reads a file from many goroutines while it grows to b from its first
// n bytes.
func readGrowing(t *testing.T, what, name string, b []byte, n int) {
	fh, err := os.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	fh.Write(b[:n])
	f, err := Open(name)
	if err != nil {
		return
	}
	defer f.Close()
	done := make(chan struct{})
	var wg sync.WaitGroup
	for _, read := range []func(){
		func() { f.Refresh() },
		func() { f.Damage() },
		func() { Dump(f.Latest().Root()) },
		func() { f.Changes(0, f.Version(), "", func(a Append) error { return nil }) },
	} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer reportPanic(t, what)
			for {
				read()
				select {
				case <-done:
					return
				default:
				}
			}
		}()
	}
	for n < len(b) {
		m := min(len(b), n+1+len(b)/8)
		fh.Write(b[n:m])
		n = m
		f.Refresh()
	}
	close(done)
	wg.Wait()
}

func reportPanic(t *testing.T, what string) {
	if p := recover(); p != nil {
		t.Errorf("%s: panic: %v\n%s", what, p, debug.Stack())
	}
}
