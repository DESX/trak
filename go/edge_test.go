package trak

import (
	"os"
	"strings"
	"testing"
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
