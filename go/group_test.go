package trak

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestTogether(t *testing.T) {
	for _, bulk := range []bool{false, true} {
		name := temp(t)
		w := create(t, name, ciSchema, 2)
		app(t, w, "builds", build(0))
		group := func(g *Group) error {
			a, err := g.Append("builds", map[string]any{"user": "g", "log": "", "host": map[string]any{"name": "h"}, "parent": "builds.0"})
			if err != nil {
				return err
			}
			if w.Latest().Version() != 1 {
				t.Error("the group shows before it ends")
			}
			if _, err := g.Append("builds.1.status", "ok"); err != nil {
				return err
			}
			if _, err := g.Remove("builds.0"); err != nil {
				return err
			}
			if s, _ := g.View().Text("builds.1.status"); s != "ok" || !a.More {
				t.Errorf("in the group: %q, more %v", s, a.More)
			}
			_, err = g.Append("config.retries", 5)
			return err
		}
		var err error
		if bulk {
			err = w.Bulk(func() error { return w.Together(group) })
		} else {
			err = w.Together(group)
		}
		if err != nil {
			t.Fatal(err)
		}
		v := w.Latest()
		if v.Version() != 5 || text(t, v, "builds.1.status") != "ok" || text(t, v, "config.retries") != "5" {
			t.Fatalf("after: version %d", v.Version())
		}
		b, _ := os.ReadFile(name)
		if n := bytes.Count(b, []byte("=&[ ")); n != 3 {
			t.Fatalf("%d open lines, want 3:\n%s", n, b)
		}
		// The rest of the file follows on.
		app(t, w, "builds.1.status", "failed")
		if err := Check(name, nil); err != nil {
			t.Fatal(err)
		}
		f, err := Open(name)
		if err != nil {
			t.Fatal(err)
		}
		var mores []bool
		f.Changes(0, f.Version(), "", func(a Append) error { mores = append(mores, a.More); return nil })
		f.Close()
		if want := []bool{false, true, true, true, false, false}; !equalBools(mores, want) {
			t.Fatalf("more: %v, want %v", mores, want)
		}
	}
}

func equalBools(a, b []bool) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestTogetherFails(t *testing.T) {
	name := temp(t)
	w := create(t, name, ciSchema, 1000)
	app(t, w, "builds", build(0))
	size := w.Size()
	boom := errors.New("boom")
	err := w.Together(func(g *Group) error {
		g.Append("builds", build(1))
		g.Append("builds.1.status", "ok")
		return boom
	})
	if err != boom || w.Size() != size || w.Version() != 1 {
		t.Fatalf("err %v, size %d (was %d), version %d", err, w.Size(), size, w.Version())
	}
	if st, _ := os.Stat(name); st.Size() != size {
		t.Fatalf("the file has %d bytes, want %d", st.Size(), size)
	}
	// The same item number is used again, with what is written now.
	b := build(9)
	app(t, w, "builds", b)
	if text(t, w.Latest(), "builds.1.user") != "u9" {
		t.Fatal("a cached record from the dropped group")
	}
	// A failed append inside: the others still go, if fn says so.
	err = w.Together(func(g *Group) error {
		g.Append("builds.1.status", "ok")
		if _, err := g.Append("builds.1.status", "nope"); err == nil {
			t.Error("a bad value was taken")
		}
		return nil
	})
	if err != nil || text(t, w.Latest(), "builds.1.status") != "ok" {
		t.Fatal(err)
	}
	if err := w.Together(func(*Group) error { return nil }); err != nil || w.Version() != 3 {
		t.Fatal("an empty group")
	}
	if err := Check(name, nil); err != nil {
		t.Fatal(err)
	}
}

// A write that fails in the middle of a group, as on a full disk, drops the whole
// group, even if fn passes over the error.
func TestTogetherWriteFails(t *testing.T) {
	for _, bulk := range []bool{false, true} {
		name := temp(t)
		w := create(t, name, "root r {\n  a: list(text),\n}\n", 1000)
		app(t, w, "a", "before")
		full, err := os.Open(name) // read only, so writes fail
		if err != nil {
			t.Fatal(err)
		}
		defer full.Close()
		group := func() error {
			return w.Together(func(g *Group) error {
				g.Append("a", "one")
				disk := w.out.fh
				w.out.fh = full
				_, err := g.Append("a", strings.Repeat("x", 1<<20)) // held bytes are written at 1 MiB
				w.out.fh = disk
				if err == nil {
					t.Error("the write didn't fail")
				}
				if _, err := g.Append("a", "three"); err == nil {
					t.Error("the group went on")
				}
				return nil
			})
		}
		if bulk {
			err = w.Bulk(func() error {
				app(t, w, "a", "in the bulk")
				if group() == nil {
					t.Error("a group with a failed write was kept")
				}
				return nil
			})
			if err != nil {
				t.Error(err)
			}
		} else if group() == nil {
			t.Error("a group with a failed write was kept")
		}
		v := w.Version()
		app(t, w, "a", "after")
		if want := map[bool]uint64{false: 1, true: 2}[bulk]; v != want {
			t.Errorf("version %d after the group, want %d", v, want)
		}
		w.Close()
		if err := Check(name, nil); err != nil {
			t.Error(err)
		}
	}
}

func TestUnfinishedGroup(t *testing.T) {
	name := temp(t)
	w := create(t, name, ciSchema, 1000)
	app(t, w, "builds", build(0))
	keep := w.Size()
	if err := w.Together(func(g *Group) error {
		g.Append("builds", build(1))
		g.Append("builds.1.status", "ok")
		_, err := g.Append("builds.0.status", "failed")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	w.Close()
	b, _ := os.ReadFile(name)
	// A crash before the last line: two whole appends of the group are there.
	cut := bytes.LastIndex(b[:len(b)-1], []byte("\n")) + 1
	os.WriteFile(name, b[:cut], 0o644)
	f, err := Open(name)
	if err != nil {
		t.Fatal(err)
	}
	if f.Version() != 1 || f.Size() != keep {
		t.Fatalf("version %d, size %d", f.Version(), f.Size())
	}
	f.Close()
	if err := Check(name, nil); err == nil {
		t.Fatal("check passed a file with an unfinished group")
	}
	w, err = OpenWriter(name, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if w.Size() != keep {
		t.Fatalf("the writer kept %d bytes", w.Size())
	}
	app(t, w, "builds", build(2))
	w.Close()
	if err := Check(name, nil); err != nil {
		t.Fatal(err)
	}
}

// Readers never see half a group, while other goroutines append around it.
func TestTogetherConcurrent(t *testing.T) {
	name := temp(t)
	w := create(t, name, ciSchema, 7)
	done := make(chan struct{})
	errs := make(chan error, 3)
	go func() { // a reader: builds and their status come in pairs
		for {
			select {
			case <-done:
				errs <- nil
				return
			default:
			}
			v := w.Latest()
			l, _ := v.List("builds")
			if n := l.Count(); n > 0 {
				s, _ := v.List(fmt.Sprintf("builds.%d.status", n-1))
				if s.Count() != 1 {
					errs <- fmt.Errorf("version %d: build %d without its status", v.Version(), n-1)
					return
				}
			}
		}
	}()
	go func() { // another writer
		for i := 0; i < 200; i++ {
			if _, err := w.Append("config.retries", i); err != nil {
				errs <- err
				return
			}
		}
		errs <- nil
	}()
	for i := 0; i < 200; i++ {
		err := w.Together(func(g *Group) error {
			a, err := g.Append("builds", build(i))
			if err != nil {
				return err
			}
			_, err = g.Append(a.Path+".status", "ok")
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := <-errs; err != nil {
		t.Fatal(err)
	}
	close(done)
	if err := <-errs; err != nil {
		t.Fatal(err)
	}
	w.Close()
	if err := Check(name, nil); err != nil {
		t.Fatal(err)
	}
}

// TestSync writes with fsync on through each path that flushes.
func TestSync(t *testing.T) {
	name := temp(t)
	w, err := OpenWriter(name, "root r {\n  a: list(str),\n}\n", &Options{Sync: true})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	app(t, w, "a", "one")
	if err := w.Together(func(g *Group) error { _, err := g.Append("a", "two"); return err }); err != nil {
		t.Fatal(err)
	}
	if err := w.Bulk(func() error { _, err := w.Append("a", "three"); return err }); err != nil {
		t.Fatal(err)
	}
	f, err := Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if l, err := f.Latest().List("a"); err != nil || l.Len() != 3 {
		t.Fatal(l, err)
	}
}
