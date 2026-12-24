package trak

import (
	"os"
	"strings"
	"testing"
	"time"
)

// A finished group with a damaged last line, and whole records after it: the
// writer must refuse the file, not cut them off.
func TestDamagedGroupIsRefused(t *testing.T) {
	name := temp(t)
	w := create(t, name, ciSchema, 1000)
	app(t, w, "builds", build(0))
	if err := w.Together(func(g *Group) error {
		g.Append("builds.0.status", "ok")
		_, err := g.Append("builds.0.status", "failed")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	app(t, w, "builds", build(1))
	w.Close()
	b, _ := os.ReadFile(name)
	s := strings.Replace(string(b), "==[ builds.0.status.1 3 ", "==[ builds.0.status.1 9 ", 1)
	if s == string(b) {
		t.Fatal("the patch changed nothing")
	}
	os.WriteFile(name, []byte(s), 0o644)
	if w, err := OpenWriter(name, "", nil); err == nil {
		w.Close()
		st, _ := os.Stat(name)
		t.Fatalf("the writer took a damaged file and left %d of %d bytes", st.Size(), len(s))
	}
}

// A panic in fn leaves the writer as it was.
func TestTogetherPanics(t *testing.T) {
	name := temp(t)
	w := create(t, name, ciSchema, 1000)
	app(t, w, "builds", build(0))
	size := w.Size()
	func() {
		defer func() { recover() }()
		w.Together(func(g *Group) error {
			g.Append("builds", build(1))
			panic("boom")
		})
	}()
	if w.Size() != size {
		t.Fatalf("size %d, want %d", w.Size(), size)
	}
	app(t, w, "builds", build(2))
	w.Close()
	if err := Check(name, nil); err != nil {
		t.Fatal(err)
	}
}

// A panic in fn ends a Bulk like a return: what it appended is on disk, and so is
// every append after it.
func TestBulkPanics(t *testing.T) {
	name := temp(t)
	w, err := OpenWriter(name, "root r {\n  a: list(num),\n}\n", &Options{Sync: true})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	onDisk := func(want uint64) {
		t.Helper()
		f, err := Open(name)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if f.Version() != want {
			t.Fatalf("%d appends on disk, want %d", f.Version(), want)
		}
	}
	func() {
		defer func() {
			if recover() != "boom" {
				t.Error("the panic was lost")
			}
		}()
		w.Bulk(func() error {
			app(t, w, "a", 0)
			panic("boom")
		})
	}()
	onDisk(1)
	app(t, w, "a", 1)
	onDisk(2)
	if err := w.Bulk(func() error { app(t, w, "a", 2); return nil }); err != nil {
		t.Fatal(err)
	}
	onDisk(3)
}

type Base struct{ User string }

type embedRow struct {
	*Base
	Log  string
	Host struct{ Name string }
}

func TestStructEdges(t *testing.T) {
	w := create(t, temp(t), "root r { xs: list({ user: opt(str), log: str, host: { name: str } }), ns: list({ i: opt(num), f: opt(num) }) }\n", 1000)
	if _, err := w.Append("xs", embedRow{Log: "x", Host: struct{ Name string }{"h"}}); err != nil {
		t.Fatal(err)
	}
	var got embedRow
	o, _ := w.Latest().Object("xs.0")
	if err := o.Decode(&got); err != nil || got.Log != "x" || got.Base == nil || got.User != "" {
		t.Fatalf("%v %+v", err, got)
	}
	w.Append("ns", map[string]any{"i": "9223372036854775808", "f": float32(0.1)})
	var n struct {
		I int64
		F string
	}
	o, _ = w.Latest().Object("ns.0")
	if err := o.Decode(&n); err == nil {
		t.Fatalf("2^63 went into an int64 as %d", n.I)
	}
	var f struct{ F string }
	o.Decode(&f)
	if f.F != "0.1" {
		t.Fatalf("a float32 0.1 was written as %s", f.F)
	}
	if _, err := w.Append("ns", map[string]any{"i": true}); err == nil {
		t.Fatal("a bool went into a num")
	}
}

// A first append from before 1970 keeps its time.
func TestBefore1970(t *testing.T) {
	name := temp(t)
	w := create(t, name, "root r { a: list(num) }\n", 2)
	times := []time.Time{
		time.Date(1965, 3, 1, 12, 30, 0, 5e6, time.UTC),
		time.Date(1965, 3, 1, 12, 30, 0, 6e6, time.UTC),
		time.Date(1969, 12, 31, 23, 59, 59, 999e6, time.UTC),
		time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	for i, at := range times {
		if a, err := w.AppendAt("a", i, at); err != nil || !a.Time.Equal(at) {
			t.Fatalf("%v was written as %v (%v)", at, a.Time, err)
		}
	}
	w.Close()
	if err := Check(name, nil); err != nil {
		t.Fatal(err)
	}
	f, err := Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for i, at := range times {
		if v, err := f.AsOf(at); err != nil || v.Version() != uint64(i+1) || !v.Time().Equal(at) {
			t.Errorf("as of %v: version %d at %v (%v)", at, v.Version(), v.Time(), err)
		}
	}
	if v, err := f.AsOf(times[0].Add(-time.Second)); err != nil || v.Version() != 0 {
		t.Errorf("before the first append: version %d (%v)", v.Version(), err)
	}
}
