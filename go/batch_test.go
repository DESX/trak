package trak

import (
	"errors"
	"os"
	"testing"
	"time"
)

// An Append from another goroutine waits for a Batch, so that once it returns it is
// on disk; the batch's own appends are all there when Batch returns.
func TestBatchMakesOthersWait(t *testing.T) {
	name := temp(t)
	w := create(t, name, countSchema, 0)
	defer w.Close()
	in, out := make(chan struct{}), make(chan uint64)
	go func() {
		<-in
		x, err := w.Append("a", 7)
		if err != nil {
			t.Error(err)
		}
		out <- x.Version
	}()
	err := w.Batch(func(b *Batch) error {
		close(in)
		for i := range 100 {
			if _, err := b.Append("a", i); err != nil {
				return err
			}
		}
		select {
		case v := <-out:
			t.Errorf("an Append returned version %d during the batch", v)
		case <-time.After(50 * time.Millisecond):
		}
		if b.View().Version() != 100 {
			t.Errorf("the batch sees version %d", b.View().Version())
		}
		return b.Together(func(g *Group) error {
			_, err := g.Append("t", "two")
			if err == nil {
				_, err = g.Append("t", "together")
			}
			return err
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	if v := <-out; v != 103 {
		t.Errorf("the other Append made version %d, not 103", v)
	}
	f, err := Open(name) // what is on disk
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if f.Version() != 103 {
		t.Errorf("the file holds version %d of 103", f.Version())
	}
}

// What a Batch made stays when fn fails or panics, as with Bulk; its handle is over
// when it returns, and a Batch doesn't go inside a Bulk.
func TestBatchEnds(t *testing.T) {
	name := temp(t)
	w := create(t, name, countSchema, 0)
	defer w.Close()
	var kept *Batch
	bad := errors.New("bad")
	if err := w.Batch(func(b *Batch) error { kept = b; b.Append("a", 1); return bad }); err != bad {
		t.Errorf("Batch returned %v", err)
	}
	func() {
		defer func() { recover() }()
		w.Batch(func(b *Batch) error { b.Append("a", 2); panic("fn") })
	}()
	if w.Version() != 2 {
		t.Errorf("version %d of 2", w.Version())
	}
	if _, err := kept.Append("a", 3); err == nil {
		t.Error("an append through a batch that is over")
	}
	if _, err := w.Append("a", 3); err != nil { // the writer isn't held
		t.Error(err)
	}
	err := w.Bulk(func() error { return w.Batch(func(*Batch) error { return nil }) })
	if err == nil {
		t.Error("a Batch inside a Bulk")
	}
	f, _ := Open(name)
	defer f.Close()
	if f.Version() != 3 {
		t.Errorf("the file holds version %d of 3", f.Version())
	}
}

// An append whose fsync fails isn't kept, and isn't left in the file: a caller that
// opens the file again and tries again has it once.
func TestFailedSyncCutsTheAppend(t *testing.T) {
	name := temp(t)
	w, err := OpenWriter(name, countSchema, &Options{Sync: true})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		app(t, w, "a", i)
	}
	before, _ := os.Stat(name)
	eio := errors.New("input/output error")
	fsync = func(*os.File) error { return eio }
	_, err = w.Append("a", 5)
	fsync = (*os.File).Sync
	if !errors.Is(err, eio) {
		t.Fatalf("Append returned %v", err)
	}
	if _, err := w.Append("a", 6); err == nil {
		t.Error("the writer goes on after a failed fsync")
	}
	w.Close()
	if now, _ := os.Stat(name); now.Size() != before.Size() {
		t.Errorf("the file is %d bytes, not %d as before the append", now.Size(), before.Size())
	}
	w, err = OpenWriter(name, "", &Options{Sync: true})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if x := app(t, w, "a", 5); x.Version != 6 {
		t.Errorf("the append tried again is version %d, not 6", x.Version)
	}
}

// A reader whose appends were cut off, and maybe written anew, hears of it.
func TestRefreshCutBack(t *testing.T) {
	name := temp(t)
	w := create(t, name, countSchema, 0)
	var ends []int64
	for i := range 10 {
		ends = append(ends, app(t, w, "a", i).End)
	}
	w.Close()
	f, err := Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	b, _ := os.ReadFile(name)
	os.WriteFile(name, b[:ends[7]], 0o644) // versions 9 and 10 cut off
	if _, err := f.Refresh(); !errors.Is(err, ErrCutBack) {
		t.Errorf("shrunk: Refresh returned %v", err)
	}
	w = create(t, name, "", 0)
	for i := range 5 {
		app(t, w, "a", 100+i) // a new 9 and on, past where 10 ended
	}
	w.Close()
	if _, err := f.Refresh(); !errors.Is(err, ErrCutBack) {
		t.Errorf("written anew: Refresh returned %v", err)
	}
	g, _ := Open(name)
	defer g.Close()
	if _, err := g.Refresh(); err != nil || g.Version() != 13 {
		t.Errorf("a File opened again: version %d, %v", g.Version(), err)
	}
}
