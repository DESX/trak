package trak

// Tests for faults that the mutation audit of December 2026 planted and no test
// noticed (tools/mutation). Each names the faults it catches.

import (
	"bytes"
	"errors"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
)

// withFailingSync points the writer's file at /dev/zero, which takes every write
// and refuses fsync, as a failing disk may. undo puts the real file back.
func withFailingSync(t *testing.T, w *Writer) (undo func()) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("needs /dev/zero refusing fsync")
	}
	zero, err := os.OpenFile("/dev/zero", os.O_RDWR, 0)
	if err != nil {
		t.Skip(err)
	}
	if zero.Sync() == nil {
		zero.Close()
		t.Skip("fsync on /dev/zero works here")
	}
	real := w.out.fh
	w.out.fh = zero
	return func() { w.out.fh = real; zero.Close() }
}

// w3 (Sync does nothing) and w24 (a group's fsync error is dropped): with Sync,
// an append or a group whose fsync fails is reported, and the writer stops.
func TestSyncFailureIsReported(t *testing.T) {
	for _, how := range []string{"append", "group"} {
		t.Run(how, func(t *testing.T) {
			w, err := OpenWriter(temp(t), countSchema, &Options{Sync: true})
			if err != nil {
				t.Fatal(err)
			}
			defer w.Close()
			undo := withFailingSync(t, w)
			if how == "append" {
				_, err = w.Append("a", 1)
			} else {
				err = w.Together(func(g *Group) error {
					if _, err := g.Append("a", 1); err != nil {
						return err
					}
					_, err := g.Append("a", 2)
					return err
				})
			}
			undo()
			if err == nil {
				t.Fatal("a write whose fsync failed was reported durable")
			}
			if _, err := w.Append("a", 3); err == nil {
				t.Error("the writer went on after a failed fsync")
			}
		})
	}
}

// w15: in a Bulk, an index line that can't be written stays held, half known; the
// writer must stop rather than write appends after it.
func TestBulkIndexWriteFailureStopsTheWriter(t *testing.T) {
	name := temp(t)
	w := create(t, name, "root r {\n  t: list(str),\n}\n", 1<<30)
	// What is on disk before the Bulk must be larger than one append in it, so that
	// the 1 MB that makes an index line due is reached before the 1 MB that flushes;
	// the index line then makes the flush, which fails.
	app(t, w, "t", strings.Repeat("y", 400))
	ro, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	real := w.out.fh
	defer func() { w.out.fh = real }()
	val := strings.Repeat("x", 300)
	hit := false
	err = w.Bulk(func() error {
		w.out.fh = ro // writes fail, reads work
		for i := 0; i < 10000 && !hit; i++ {
			if _, err := w.Append("t", val); err != nil {
				return err
			}
			hit = len(w.out.held) >= 1<<20 // a flush failed
		}
		w.out.fh = real
		if !hit {
			return errors.New("no flush failed")
		}
		if _, err := w.Append("t", "after"); err == nil {
			t.Error("the writer went on after an index line it could not write")
		}
		return nil
	})
	if !hit {
		t.Fatalf("the test didn't make an index line fail: %v", err)
	}
	if b, _ := os.ReadFile(name); bytes.Contains(b, []byte("t: after\n")) {
		t.Error("an append that was refused is in the file")
	}
	if err := Check(name, nil); err != nil {
		t.Errorf("the file it leaves: %v", err)
	}
}

// w27: a group can't be used after Together returns.
func TestGroupIsOverAfterTogether(t *testing.T) {
	w := create(t, temp(t), countSchema, 1<<30)
	var kept *Group
	if err := w.Together(func(g *Group) error {
		kept = g
		_, err := g.Append("a", 1)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := kept.Append("a", 2); err == nil {
		t.Error("an ended group took an append")
	}
	if v := w.Version(); v != 1 {
		t.Errorf("version %d after one append", v)
	}
}

// w9: a time readers refuse is not written.
func TestYear10000IsNotWritten(t *testing.T) {
	name := temp(t)
	w := create(t, name, countSchema, 1<<30)
	app(t, w, "a", 0)
	was, _ := os.ReadFile(name)
	var v *ValueError
	if _, err := w.AppendAt("a", 1, time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)); !errors.As(err, &v) {
		t.Errorf("an append in the year 10000: %v, want a ValueError", err)
	}
	if b, _ := os.ReadFile(name); !bytes.Equal(b, was) {
		t.Errorf("it wrote %q", b[len(was):])
	}
	app(t, w, "a", 2) // the writer goes on
}

// w33: num has no leading zeros (SPEC §2).
func TestValidNumLeadingZero(t *testing.T) {
	for s, want := range map[string]bool{"0": true, "0.5": true, "-0.25": true, "10": true,
		"01": false, "00": false, "-01": false, "007.5": false} {
		if got := ValidNum([]byte(s)); got != want {
			t.Errorf("ValidNum(%q) = %v", s, got)
		}
	}
}

// ts1 and ts3: a timestamp has a '.' before its milliseconds, and a year from 1.
func TestTimestampSyntax(t *testing.T) {
	for _, s := range []string{"20261113T090001,000Z", "20261113T090001:000Z", "00001113T090001.000Z"} {
		if _, err := ParseTimestamp(s); err == nil {
			t.Errorf("ParseTimestamp(%q) took it", s)
		}
	}
	if _, err := ParseTimestamp("00011113T090001.000Z"); err != nil {
		t.Errorf("year 1: %v", err)
	}
}

// d2 and d4: a num goes into an integer field only if it is one, and into an
// unsigned one only if it isn't negative.
func TestDecodeNumbersThatDontFit(t *testing.T) {
	w := create(t, temp(t), "root r {\n  o: list({ n: num }),\n}\n", 1<<30)
	for _, n := range []string{"1.5", "-3", "7"} {
		app(t, w, "o", map[string]any{"n": n})
	}
	l, err := w.Latest().List("o")
	if err != nil {
		t.Fatal(err)
	}
	type signed struct{ N int }
	type unsigned struct{ N uint }
	if v, err := Items[signed](l, 0, 1); err == nil {
		t.Errorf("1.5 decoded into an int as %d", v[0].N)
	}
	if v, err := Items[unsigned](l, 1, 2); err == nil {
		t.Errorf("-3 decoded into a uint as %d", v[0].N)
	}
	if v, err := Items[signed](l, 2, 3); err != nil || v[0].N != 7 {
		t.Errorf("7 into an int: %v %v", v, err)
	}
	if v, err := Items[unsigned](l, 2, 3); err != nil || v[0].N != 7 {
		t.Errorf("7 into a uint: %v %v", v, err)
	}
}

// v6: a list has no item at its count.
func TestItemPastTheEnd(t *testing.T) {
	w := create(t, temp(t), countSchema, 1<<30)
	for i := range 3 {
		app(t, w, "a", i)
	}
	l, err := w.Latest().List("a")
	if err != nil {
		t.Fatal(err)
	}
	if v, err := l.Item(3); !errors.Is(err, ErrNotFound) {
		t.Errorf("item 3 of 3: %v, %v", v, err)
	}
}

// f24: the read cache keeps at most two generations of max.
func TestCacheEvicts(t *testing.T) {
	c := newCache[int, int](4, nil)
	for i := range 100 {
		c.put(i, i)
	}
	if n := len(c.cur) + len(c.old); n > 8 {
		t.Errorf("the cache holds %d of 100, max 4", n)
	}
	if _, ok := c.cur[99]; !ok {
		t.Error("the newest value is gone")
	}
}

// Damaged lines, checked where they are parsed.

const stamp = "20261113T090001.000Z"

// fmt1, fmt3 and fmt6: a line ends in LF, has a version from 1, and a body that
// starts after the first record's start.
func TestParseLineRefuses(t *testing.T) {
	line := func(s string) []byte { return []byte(s) }
	for what, c := range map[string]struct {
		line []byte
		end  int64
	}{
		"no LF":     {line("==[ a.0 1 " + stamp + " ]==FB"), 100},
		"version 0": {line("==[ a.0 0 " + stamp + " ]==FB\n"), 100},
		"index 0":   {line("##[ index 0 " + stamp + " ]##BAAB\n"), 100},
		"body before the first record": {line("==[ a.0 1 " + stamp + " ]==FB\n"),
			firstRecord + int64(len("==[ a.0 1 "+stamp+" ]==FB\n")) + 2},
	} {
		if r, err := parseLine(c.line, c.end, firstRecord); err == nil {
			t.Errorf("%s: took %+v", what, r.Append)
		}
	}
	if _, err := parseLine(line("==[ a.0 1 "+stamp+" ]==FB\n"), 100, firstRecord); err != nil {
		t.Errorf("a good line: %v", err)
	}
}

// fmt8 and fmt11: a removal has no body, and an append has as many lengths as
// its item has leaves.
func TestLayoutRefuses(t *testing.T) {
	s, err := ParseSchema(countSchema)
	if err != nil {
		t.Fatal(err)
	}
	for what, l := range map[string]string{
		"a removal with a body": "==[ -a.0 2 " + stamp + " ]==F\n",
		"an extra length":       "==[ a.0 1 " + stamp + " ]==FBB\n",
	} {
		r, err := parseLine([]byte(l), 100, firstRecord)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if err := r.layout(s); err == nil {
			t.Errorf("%s: taken", what)
		}
	}
	r, _ := parseLine([]byte("==[ a.0 1 "+stamp+" ]==FB\n"), 100, firstRecord)
	if err := r.layout(s); err != nil {
		t.Errorf("a good append: %v", err)
	}
}

// f9: a record must start where the state ends. A reader finds records back
// from where the next one starts, so no file gives it a gap today; this is
// the check that keeps it so.
func TestGapBeforeARecord(t *testing.T) {
	name := temp(t)
	w := create(t, name, countSchema, 1<<30)
	app(t, w, "a", 0)
	app(t, w, "a", 1)
	w.Close()
	f, err := Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	f.mu.Lock()
	defer f.mu.Unlock()
	st := f.st.fork()
	line := []byte("==[ -a.0 3 20261113T090009.000Z ]==A\n")
	for gap := int64(0); gap < 2; gap++ {
		r, err := parseLine(line, st.size+gap+int64(len(line)), firstRecord)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.apply(st.fork(), r); (err == nil) != (gap == 0) {
			t.Errorf("a removal %d bytes after the last record: %v", gap, err)
		}
	}
}

// Damaged files.

// edited writes a file of appends a.0 to a.n-1 with an index line every 3, then
// applies edit to its bytes.
func edited(t *testing.T, n int, edit func(b []byte) []byte) string {
	t.Helper()
	name := temp(t)
	w := create(t, name, countSchema, 3)
	for i := range n {
		app(t, w, "a", i)
	}
	w.Close()
	b, _ := os.ReadFile(name)
	os.WriteFile(name, edit(b), 0o644)
	return name
}

// replace replaces the one old in b.
func replace(t *testing.T, b []byte, old, new string) []byte {
	t.Helper()
	if n := bytes.Count(b, []byte(old)); n != 1 {
		t.Fatalf("%q is in the file %d times", old, n)
	}
	return bytes.Replace(b, []byte(old), []byte(new), 1)
}

// relink sets one of the four header fields of the k-th index line (k, prev,
// jump, schema; SPEC §5) to v; for a link, v is the end of the line it links to.
func relink(t *testing.T, b []byte, k, field int, v int64) []byte {
	t.Helper()
	at := 0
	for range k {
		i := bytes.Index(b[at:], []byte("##[ index "))
		if i < 0 {
			t.Fatalf("no index line %d", k)
		}
		at += i + 1
	}
	start := at - 1
	end := start + bytes.IndexByte(b[start:], '\n') + 1
	from := start + bytes.Index(b[start:], []byte(" ]##")) + 4
	vals, err := DecodeVLQs(b[from:end-1], int64(from))
	if err != nil {
		t.Fatal(err)
	}
	old := 0
	for _, x := range vals[:4] {
		old += len(AppendVLQ(nil, x))
	}
	if v != 0 && field > 0 {
		v = int64(start) - v + 1
	}
	vals[field] = uint64(v)
	var head []byte
	for _, x := range vals[:4] {
		head = AppendVLQ(head, x)
	}
	return bytes.Join([][]byte{b[:from], head, b[from+old:]}, nil)
}

// indexEnd returns where the k-th index line ends.
func indexEnd(t *testing.T, b []byte, k int) int64 {
	t.Helper()
	at := 0
	for range k {
		at += bytes.Index(b[at:], []byte("##[ index ")) + 1
	}
	return int64(at - 1 + bytes.IndexByte(b[at-1:], '\n') + 1)
}

// f12: time doesn't go back from version 1 to 2.
func TestTimeBackAtVersion2(t *testing.T) {
	refused(t, edited(t, 2, func(b []byte) []byte {
		return replace(t, b, "a.1 2 20261113T090002.000Z", "a.1 2 20261113T090000.000Z")
	}))
}

// f15: a removal of the item a list would have next is damage.
func TestRemovalPastTheEnd(t *testing.T) {
	name := temp(t)
	w := create(t, name, countSchema, 1<<30)
	for i := range 5 {
		app(t, w, "a", i)
	}
	if _, err := w.Remove("a.1"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Remove("a.5"); err == nil {
		t.Error("the writer removed a.5 of 5")
	}
	w.Close()
	b, _ := os.ReadFile(name)
	os.WriteFile(name, replace(t, b, "-a.1 6", "-a.5 6"), 0o644)
	refused(t, name)
}

// f33: an index line can't follow a line that leaves a group open.
func TestIndexInsideAGroup(t *testing.T) {
	refused(t, edited(t, 5, func(b []byte) []byte { return replace(t, b, "==[ a.2 ", "=&[ a.2 ") }))
}

// i1: an index line's jump link is there exactly when J(k) isn't 0.
func TestIndexWithoutItsJump(t *testing.T) {
	refused(t, edited(t, 7, func(b []byte) []byte { return relink(t, b, 2, 2, 0) }))
}

// f30: an index line whose prev link passes over another one.
func TestIndexSkipsOne(t *testing.T) {
	name := edited(t, 10, func(b []byte) []byte { return relink(t, b, 3, 1, indexEnd(t, b, 1)) })
	f, err := Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if a, err := f.Record(5); err == nil {
		t.Errorf("version 5 read as %s through an index line that skips one", a.Path)
	}
}

// f21: an index line that names a version before the one it follows leaves the
// versions between out of every stretch; asking for one is an error, not a panic.
func TestIndexNamesAnEarlierVersion(t *testing.T) {
	name := edited(t, 10, func(b []byte) []byte {
		return replace(t, b, "##[ index 3 ", "##[ index 2 ")
	})
	f, err := Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	func() {
		defer func() {
			if p := recover(); p != nil {
				t.Errorf("Record(3) panics: %v", p)
			}
		}()
		if a, err := f.Record(3); err == nil {
			t.Errorf("version 3 read as %s", a.Path)
		}
	}()
	if a, err := f.Record(5); err != nil || a.Path != "a.4" {
		t.Errorf("version 5: %s %v", a.Path, err)
	}
}

