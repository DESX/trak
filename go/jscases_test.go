package trak

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
)

// jsCase is a spoiled file, and what the Go reader makes of it: when opened whole,
// and when opened at cut bytes and refreshed after the rest is written.
type jsCase struct {
	Name  string   `json:"name"`
	Did   string   `json:"did"`
	Cut   int      `json:"cut"`
	Whole jsState  `json:"whole"`
	Grown *jsState `json:"grown"` // nil if the cut file doesn't open
}

type jsState struct {
	Error   bool                `json:"error"` // it doesn't open
	Version uint64              `json:"version"`
	Size    int64               `json:"size"` // after the last record read
	Damaged bool                `json:"damaged"`
	Dumps   map[string]any      `json:"dumps"`   // a version → the root then, or "error"
	Removed map[string][]string `json:"removed"` // a version → its removed items
}

// TestWriteJSCases writes spoiled files and the Go reader's view of them, for
// js/test/random.mjs to compare with the JS reader's. TRAK_JS_CASES names the folder,
// TRAK_DAMAGE how many files, TRAK_SEED the seed.
func TestWriteJSCases(t *testing.T) {
	dir := os.Getenv("TRAK_JS_CASES")
	if dir == "" {
		t.Skip("TRAK_JS_CASES is not set")
	}
	n, seed := 100, uint64(1)
	if v, err := strconv.Atoi(os.Getenv("TRAK_DAMAGE")); err == nil {
		n = v
	}
	if v, err := strconv.ParseUint(os.Getenv("TRAK_SEED"), 10, 64); err == nil {
		seed = v
	}
	out, err := os.Create(filepath.Join(dir, "cases.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	enc := json.NewEncoder(out)
	tmp := t.TempDir()
	for i := range n {
		rng := rand.New(rand.NewPCG(seed, uint64(i)))
		whole, units, _ := randomFile(t, rng, filepath.Join(tmp, "whole"))
		b, did := whole, "nothing"
		switch k := rng.IntN(8); {
		case k == 0:
		case k == 1: // a torn end
			b = whole[:rng.IntN(len(whole)+1)]
			did = fmt.Sprintf("cut to %d", len(b))
		case k == 2: // a record's line that still looks like one
			b, did = retype(rng, whole, units)
		default:
			b, _, did = spoil(rng, whole, units)
		}
		c := jsCase{Name: fmt.Sprintf("c%05d.trak", i), Did: did, Cut: rng.IntN(len(b) + 1)}
		name := filepath.Join(dir, c.Name)
		if err := os.WriteFile(name, b, 0o644); err != nil {
			t.Fatal(err)
		}
		c.Whole = goState(t, name, rng)
		c.Grown = grownState(t, filepath.Join(tmp, "grows"), b, c.Cut, rng)
		if err := enc.Encode(c); err != nil {
			t.Fatal(err)
		}
	}
}

// retype changes characters in a record's line for others of their kind, a digit
// for a digit, a letter for a letter of its case, or puts in a space or a capital:
// damage that the checks of a line's head, its lengths and an index line's nodes
// meet first, where other damage fails sooner.
func retype(rng *rand.Rand, whole []byte, units []unit) ([]byte, string) {
	b := bytes.Clone(whole)
	did := ""
	for range 1 + rng.IntN(2) {
		u := units[rng.IntN(len(units))]
		end := u.end - 1 // its LF
		start := bytes.LastIndexByte(b[:end], '\n') + 1
		if end-start < 2 {
			continue
		}
		at := start + rng.IntN(end-start)
		c := b[at]
		switch {
		case rng.IntN(8) == 0:
			in := " A"[rng.IntN(2)]
			b = slices.Insert(b, at, in)
			did += fmt.Sprintf("%q put in at %d; ", in, at)
			continue
		case c >= '0' && c <= '9':
			c = '0' + byte(rng.IntN(10))
		case c >= 'A' && c <= 'Z':
			c = 'A' + byte(rng.IntN(26))
		case c >= 'a' && c <= 'z':
			c = 'a' + byte(rng.IntN(26))
		default:
			continue
		}
		did += fmt.Sprintf("byte %d %q to %q; ", at, b[at], c)
		b[at] = c
	}
	if did == "" {
		did = "nothing"
	}
	return b, did
}

func goState(t *testing.T, name string, rng *rand.Rand) jsState {
	f, err := Open(name)
	if err != nil {
		return jsState{Error: true}
	}
	defer f.Close()
	return stateOf(f, rng)
}

// grownState opens the first cut bytes of b, then writes the rest and refreshes.
func grownState(t *testing.T, name string, b []byte, cut int, rng *rand.Rand) *jsState {
	if err := os.WriteFile(name, b[:cut], 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := Open(name)
	if err != nil {
		return nil
	}
	defer f.Close()
	fh, err := os.OpenFile(name, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	fh.Write(b[cut:])
	fh.Close()
	if _, err := f.Refresh(); err != nil {
		return &jsState{Error: true}
	}
	s := stateOf(f, rng)
	return &s
}

// stateOf is the Go reader's view of f at a few versions, or with no rng at all.
func stateOf(f *File, rng *rand.Rand) jsState {
	s := jsState{Version: f.Version(), Size: f.Size(), Damaged: f.Damage() != nil, Dumps: map[string]any{}, Removed: map[string][]string{}}
	vs := []uint64{0, s.Version, s.Version / 2}
	switch {
	case rng == nil:
		vs = vs[:0]
		for v := range s.Version + 1 {
			vs = append(vs, v)
		}
	case s.Version > 0:
		vs = append(vs, 1+rng.Uint64N(s.Version))
	}
	for _, v := range vs {
		k := strconv.FormatUint(v, 10)
		view, err := f.At(v)
		if err != nil {
			s.Dumps[k] = "error"
			continue
		}
		root := view.Root()
		d, err := Dump(root)
		if err != nil {
			s.Dumps[k] = "error"
			continue
		}
		s.Dumps[k] = d
		gone := []string{}
		for _, l := range root.Type().Lists() {
			x, err := root.List(l.Rel)
			if err != nil {
				continue
			}
			for m := range x.Count() {
				if x.Removed(m) {
					gone = append(gone, fmt.Sprintf("%s.%d", l.Rel, m))
				}
			}
		}
		s.Removed[k] = gone
	}
	return s
}
