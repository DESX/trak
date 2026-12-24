package trak

import (
	"bytes"
	"fmt"
	"os"
	"reflect"
	"strings"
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
