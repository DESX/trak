package trak

import (
	"bytes"
	"fmt"
	"os"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const countSchema = "root r {\n  a: list(num),\n  t: list(text),\n}\n"

// refused requires that no writer opens the file at name, that its bytes stay as
// they are, and that a reader says it is damaged.
func refused(t *testing.T, name string) {
	t.Helper()
	was, _ := os.ReadFile(name)
	start := time.Now()
	if w, err := OpenWriter(name, "", nil); err == nil {
		w.Close()
		t.Error("the writer took a damaged file")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("refusing it took %v", d)
	}
	if b, _ := os.ReadFile(name); !bytes.Equal(b, was) {
		t.Errorf("the writer cut %d bytes to %d", len(was), len(b))
	}
	f, err := Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if f.Damage() == nil {
		t.Errorf("the reader shows version %d and says nothing is wrong", f.Version())
	}
}

// One byte changed in a record's line must not cost the good records after it.
func TestDamageKeepsLaterRecords(t *testing.T) {
	name := temp(t)
	w := create(t, name, countSchema, 1<<30)
	for i := 0; i < 3000; i++ {
		app(t, w, "a", i)
	}
	w.Close()
	whole, _ := os.ReadFile(name)
	line := bytes.Index(whole, []byte("==[ a.100 101 "))
	last := bytes.LastIndex(whole, []byte("==[ "))
	for what, at := range map[string]int{
		"mark": line, "path": line + 4, "version": line + 11, "time": line + 16,
		"end": bytes.IndexByte(whole[line:], '\n') + line,
		// The last record's line: a whole line isn't torn.
		"last": last + bytes.IndexByte(whole[last:], ']'),
	} {
		t.Run(what, func(t *testing.T) {
			b := bytes.Clone(whole)
			b[at] = '~'
			os.WriteFile(name, b, 0o644)
			refused(t, name)
		})
	}
}

func TestDamagedIndexKeepsLaterRecords(t *testing.T) {
	name := temp(t)
	w := create(t, name, countSchema, 400)
	for i := 0; i < 700; i++ {
		app(t, w, "a", i)
	}
	w.Close()
	b, _ := os.ReadFile(name)
	b[bytes.LastIndex(b, []byte("##[ index"))+5] = '~'
	os.WriteFile(name, b, 0o644)
	refused(t, name)
}

// A schema after the damage counts too, with nothing after it.
func TestDamageBeforeSchema(t *testing.T) {
	name := temp(t)
	w := create(t, name, countSchema, 1000)
	app(t, w, "a", 1)
	app(t, w, "a", 2)
	w.Close()
	create(t, name, strings.Replace(countSchema, "  t:", "  b: list(str),\n  t:", 1), 1000).Close()
	b, _ := os.ReadFile(name)
	b[bytes.Index(b, []byte("==[ a.1 "))] = '~'
	os.WriteFile(name, b, 0o644)
	refused(t, name)
}

// With two new schemas after the damage, the second links to the first, which may be
// the damaged one.
func TestDamageBeforeTwoSchemas(t *testing.T) {
	name := temp(t)
	w := create(t, name, countSchema, 1000)
	app(t, w, "a", 1)
	w.Close()
	next := func(field string) string {
		return strings.Replace(countSchema, "  t:", "  "+field+": list(str),\n  t:", 1)
	}
	b := func() []byte { b, _ := os.ReadFile(name); return b }
	mark := []byte("##[ schema ]##")
	create(t, name, next("b"), 1000).Close()
	one := b()
	line := bytes.LastIndex(one, mark)
	lf := len(one) - 1
	create(t, name, strings.Replace(next("b"), "  t:", "  c: list(str),\n  t:", 1), 1000).Close()
	two := b()
	for at := line; at <= lf; at++ {
		c := bytes.Clone(two)
		c[at] = '~'
		os.WriteFile(name, c, 0o644)
		refused(t, name)
	}

	// With its LF damaged, the first schema's line takes in the removal after it, which
	// has no body. More may follow: a schema, or a torn append.
	os.WriteFile(name, one, 0o644)
	w = create(t, name, "", 1000)
	if _, err := w.Remove("a.0"); err != nil {
		t.Fatal(err)
	}
	w.Close()
	removed := b()
	create(t, name, strings.Replace(next("b"), "  t:", "  c: list(str),\n  t:", 1), 1000).Close()
	for what, c := range map[string][]byte{"schema": b(), "torn": append(removed, "a: 1"...), "end": removed} {
		t.Run(what, func(t *testing.T) {
			c[lf] = '~'
			os.WriteFile(name, c, 0o644)
			refused(t, name)
		})
	}
}

// A torn append whose text holds lines copied from the file is still torn.
func TestTornTextLikeRecords(t *testing.T) {
	name := temp(t)
	w := create(t, name, countSchema, 1000)
	for i := 0; i < 5; i++ {
		app(t, w, "a", i)
	}
	w.Close()
	whole, _ := os.ReadFile(name)
	i := bytes.Index(whole, []byte("a: 0\n"))
	torn := fmt.Sprintf("%s--[ t ]--\nthe file so far:\n%s==[ not a record\nand th", whole, whole[i:])
	os.WriteFile(name, []byte(torn), 0o644)
	f, err := Open(name)
	if err != nil || f.Damage() != nil || f.Version() != 5 {
		t.Fatal(err, f.Damage(), f.Version())
	}
	f.Close()
	w, err = OpenWriter(name, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if w.Close(); w.Size() != int64(len(whole)) {
		t.Fatalf("%d bytes, want %d", w.Size(), len(whole))
	}
}

// Items that read as a field's default keep it when a later schema drops it.
func TestDroppedDefault(t *testing.T) {
	name := temp(t)
	w := create(t, name, "root r { xs: list({ s: str, o: opt(num) }) }\n", 1000)
	app(t, w, "xs", map[string]any{"s": "old"})
	w.Close()
	w = create(t, name, "root r { xs: list({ s: str, o: opt(num), lvl: num = 1 }) }\n", 1000)
	w.Close()
	w = create(t, name, "root r { xs: list({ s: str, o: opt(num), lvl: num }) }\n", 1000)
	app(t, w, "xs", map[string]any{"s": "new", "lvl": 3})
	if _, err := w.Append("xs", map[string]any{"s": "bad"}); err == nil {
		t.Error("lvl is required now, and was left out")
	}
	v := w.Latest()
	for path, want := range map[string]string{"xs.0.lvl": "1", "xs.1.lvl": "3", "xs.0.o": ""} {
		if got := text(t, v, path); got != want {
			t.Errorf("%s is %q, want %q", path, got, want)
		}
	}
	if l, _ := v.Get("xs.0.o"); l.(Leaf).Present {
		t.Error("an opt that never had a default is there")
	}
}

// An opt object newer than an item is absent from it, defaults and all.
func TestNewOptObject(t *testing.T) {
	name := temp(t)
	w := create(t, name, "root r { xs: list({ s: str }) }\n", 1000)
	app(t, w, "xs", map[string]any{"s": "old"})
	w.Close()
	w = create(t, name, "root r { xs: list({ s: str, ctx: opt({ n: num = 5, s: str, in: { m: num = 6 } }) }) }\n", 1000)
	app(t, w, "xs", map[string]any{"s": "new"})
	app(t, w, "xs", map[string]any{"s": "with", "ctx": map[string]any{"s": "x"}})
	for i, want := range []map[string]string{
		{"s": "old"}, {"s": "new"},
		{"s": "with", "ctx.n": "5", "ctx.s": "x", "ctx.in.m": "6"},
	} {
		o, err := w.Latest().Object(fmt.Sprintf("xs.%d", i))
		if err != nil {
			t.Fatal(err)
		}
		if got, err := o.Values(); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("item %d: %v, want %v (%v)", i, got, want, err)
		}
		var x struct {
			Ctx *struct {
				N  int
				In *struct{ M int }
			}
		}
		if err := o.Decode(&x); err != nil || (x.Ctx != nil) != (i == 2) {
			t.Errorf("item %d decodes to %+v (%v)", i, x, err)
		}
	}
}

// Damage looks at the file while Refresh moves on past what it is looking at.
func TestDamageDuringRefresh(t *testing.T) {
	name := temp(t)
	w := create(t, name, countSchema, 50)
	for i := 0; i < 300; i++ {
		app(t, w, "t", strings.Repeat("x", 200))
	}
	w.Close()
	whole, _ := os.ReadFile(name)
	fh, err := os.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	fh.Write(whole[:len(whole)/50])
	f, err := Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	done := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-done:
					return
				default:
				}
				if err := f.Damage(); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	for at := len(whole) / 50; at < len(whole); {
		n := min(at+37, len(whole))
		fh.Write(whole[at:n])
		at = n
		if _, err := f.Refresh(); err != nil {
			t.Fatal(err)
		}
	}
	close(done)
	wg.Wait()
	if f.Version() != 300 || f.Damage() != nil {
		t.Fatal(f.Version(), f.Damage())
	}
}

// A torn append that a writer cut off since is no damage.
func TestDamageAfterCut(t *testing.T) {
	name := temp(t)
	w := create(t, name, countSchema, 50)
	app(t, w, "a", 1)
	w.Close()
	b, _ := os.ReadFile(name)
	os.WriteFile(name, append(b, "a: 22222222"...), 0o644)
	f, err := Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	create(t, name, "", 50).Close()
	if err := f.Damage(); err != nil {
		t.Error("before the refresh:", err)
	}
	if _, err := f.Refresh(); err != nil || f.Damage() != nil {
		t.Error("after it:", err, f.Damage())
	}
}

// Damage to the line that ends a group must not cost the whole group: without that
// line it looks unfinished.
func TestDamagedGroupEnd(t *testing.T) {
	name := temp(t)
	w := create(t, name, countSchema, 1000)
	app(t, w, "a", 1)
	if err := w.Together(func(g *Group) error {
		g.Append("a", 2)
		g.Append("t", "two")
		_, err := g.Append("a", 3)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	w.Close()
	whole, _ := os.ReadFile(name)
	line := bytes.LastIndex(whole, []byte("==[ "))
	for at := line; at < len(whole); at++ {
		for _, torn := range []string{"", "a: 1", "--[ t ]--\nsome\ntext"} {
			put := func(what string, b []byte) {
				t.Run(fmt.Sprintf("%s/%s/%d", what, whole[at:at+1], len(torn)), func(t *testing.T) {
					os.WriteFile(name, append(b, torn...), 0o644)
					refused(t, name)
				})
			}
			c := bytes.Clone(whole)
			c[at] = '~'
			put("changed", c)
			if at < len(whole)-1 { // after the letters it changes nothing
				put("LF put in", slices.Insert(bytes.Clone(whole), at, '\n'))
			}
			// Without its LF alone, the line is as a crash leaves it.
			if at < len(whole)-1 || torn != "" {
				put("dropped", slices.Delete(bytes.Clone(whole), at, at+1))
			}
		}
	}
}

// A crash in the middle of a group cuts all of it, wherever it stops.
func TestTornGroupAnywhere(t *testing.T) {
	name := temp(t)
	w := create(t, name, countSchema, 1000)
	app(t, w, "a", 1)
	keep := w.Size()
	if err := w.Together(func(g *Group) error {
		g.Append("t", "two\nlines")
		g.Remove("a.0")
		_, err := g.Append("a", 3)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	w.Close()
	whole, _ := os.ReadFile(name)
	for n := int(keep); n < len(whole); n++ {
		os.WriteFile(name, whole[:n], 0o644)
		w, err := OpenWriter(name, "", nil)
		if err != nil {
			t.Fatalf("cut after %q: %v", whole[keep:n], err)
		}
		if w.Close(); w.Size() != keep {
			t.Fatalf("cut after %q: %d bytes kept, want %d", whole[keep:n], w.Size(), keep)
		}
	}
}

// A file whose only schema is damaged is not one that was never finished.
func TestDamagedFirstSchema(t *testing.T) {
	name := temp(t)
	create(t, name, countSchema, 1000).Close()
	whole, _ := os.ReadFile(name)
	for at := bytes.Index(whole, []byte("##[ ")); at < len(whole)-1; at++ {
		b := bytes.Clone(whole)
		b[at] = '~'
		os.WriteFile(name, b, 0o644)
		if w, err := OpenWriter(name, countSchema, nil); err == nil {
			w.Close()
			t.Errorf("the writer took a file with byte %d of %q damaged", at, whole)
		}
		if got, _ := os.ReadFile(name); !bytes.Equal(got, b) {
			t.Error("the writer changed it")
		}
	}
	for n := range whole[:len(whole)-1] {
		os.WriteFile(name, whole[:n], 0o644)
		w, err := OpenWriter(name, countSchema, nil)
		if err != nil {
			t.Fatalf("a file cut to %d bytes while it was made: %v", n, err)
		}
		w.Close()
	}
}

// Text that is all lines like records costs one walk, not one for each line.
func TestTornTextOfManyRecords(t *testing.T) {
	name := temp(t)
	w := create(t, name, countSchema, 1000)
	for i := 0; i < 10; i++ {
		app(t, w, "a", i)
	}
	w.Close()
	whole, _ := os.ReadFile(name)
	for what, line := range map[string]string{
		"nothing before": "==[ a.1 2 20261113T090002.000Z ]==PG\n",
		"far back":       "==[ a.1 2 20261113T090002.000Z ]==bAAAG\n",
	} {
		t.Run(what, func(t *testing.T) {
			b := append(bytes.Clone(whole), "--[ t ]--\n"...)
			b = append(b, strings.Repeat(line, 100_000)...)
			os.WriteFile(name, append(b, "and th"...), 0o644)
			start := time.Now()
			f, err := Open(name)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if d := time.Since(start); d > 2*time.Second {
				t.Errorf("opening it took %v", d)
			}
			if f.Version() != 10 || f.Damage() != nil {
				t.Error(f.Version(), f.Damage())
			}
		})
	}
}

// A schema that can't follow the file's is refused before a torn append is cut off.
func TestRefusedSchemaChangesNothing(t *testing.T) {
	name := temp(t)
	create(t, name, countSchema, 1000).Close()
	b, _ := os.ReadFile(name)
	b = append(b, "a: 2"...)
	os.WriteFile(name, b, 0o644)
	if w, err := OpenWriter(name, "root r {\n  t: list(text),\n}\n", nil); err == nil {
		w.Close()
		t.Fatal("a schema that drops a list was taken")
	}
	if got, _ := os.ReadFile(name); !bytes.Equal(got, b) {
		t.Errorf("the file has %d bytes, it had %d", len(got), len(b))
	}
}

// Telling a damaged file from a torn one holds a bounded part of the tail at once:
// one of many MB without LF, as a disk can leave after a crash, costs no more than
// a short one.
func TestLongTailInPieces(t *testing.T) {
	name := temp(t)
	w := create(t, name, countSchema, 1<<30)
	for i := 0; i < 100; i++ {
		app(t, w, "a", i)
	}
	w.Close()
	b, _ := os.ReadFile(name)
	junk := bytes.Repeat([]byte{0}, 80<<20)
	os.WriteFile(name, append(b, junk...), 0o644)
	f, err := Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if f.Version() != 100 {
		t.Fatalf("version %d", f.Version())
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	if err := f.Damage(); err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&after)
	if n := after.TotalAlloc - before.TotalAlloc; n > 40<<20 {
		t.Errorf("after 80 MB of zeros, Damage allocated %d MB", n>>20)
	}
}

// A finished record whose LF and the more than 8 MiB after it were zeroed is lost if
// the file is cut there: what is left of it must count as damage, however long the
// line it now ends.
func TestZeroedAfterRecord(t *testing.T) {
	name := temp(t)
	w := create(t, name, countSchema, 1<<30)
	big := strings.Repeat("all work and no play\n", 1<<10) // 21 KB a value
	for i := 0; i < 600; i++ {
		app(t, w, "t", big)
	}
	w.Close()
	b, _ := os.ReadFile(name)
	// The LF of a record's line about 10 MB before the end.
	at := bytes.LastIndex(b[:len(b)-10<<20], []byte("\n==[ t."))
	lf := at + 1 + bytes.IndexByte(b[at+1:], '\n')
	clear(b[lf:])
	os.WriteFile(name, b, 0o644)
	f, err := Open(name)
	if err != nil {
		t.Fatal(err)
	}
	if f.Damage() == nil {
		t.Errorf("the record ending at %d, of %d bytes, is lost and Damage says nothing", lf, len(b))
	}
	f.Close()
	refused(t, name)
}

// A file that ends in a whole line is not torn, however long that line is: here the
// last record's line keeps its first bytes, then 9 MiB of zeros, then an LF.
func TestLongWholeLastLine(t *testing.T) {
	name := temp(t)
	w := create(t, name, countSchema, 1<<30)
	for i := 0; i < 50; i++ {
		app(t, w, "t", strings.Repeat("some text\n", 20))
	}
	w.Close()
	b, _ := os.ReadFile(name)
	at := bytes.LastIndex(b, []byte("\n==[ t.49 50 2")) + 1
	if at == 0 {
		t.Fatal("no line of version 50")
	}
	keep := len("==[ t.49 50 2026")
	b = append(b[:at+keep:at+keep], make([]byte, 9<<20)...)
	b = append(b, "AB\n"...)
	os.WriteFile(name, b, 0o644)
	f, err := Open(name)
	if err != nil {
		t.Fatal(err)
	}
	if f.Damage() == nil {
		t.Errorf("a file of %d bytes that ends in a whole line counts as torn", len(b))
	}
	f.Close()
	refused(t, name)
}
