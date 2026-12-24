package trak

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const ciSchema = `# A CI server.
root ci {
  name: list(str) = "ci",
  builds: list(build),
  config: {                    # settings
    retries: list(num) = 2,
    motto: list(text) = "Build it.
Then \"test\" it.",
  },
}

# One build.
object build {
  user: str,                   # who started it
  status: list(enum(running, ok, failed)) = running,
  log: text,
  host: { name: str, cores: opt(num), os: enum(linux, windows) = linux },
  parent: opt(path),
  steps: list({ what: str, notes: { log: list(str) } }),
}
`

var t0 = time.Date(2026, 11, 13, 9, 0, 0, 0, time.UTC)

func at(i int) time.Time { return t0.Add(time.Duration(i) * time.Second) }

// create makes a file whose clock ticks a second for each append.
func create(t testing.TB, name, schema string, every int) *Writer {
	t.Helper()
	var n atomic.Int64
	w, err := OpenWriter(name, schema, &Options{Now: func() time.Time { return at(int(n.Add(1))) }})
	if err != nil {
		t.Fatal(err)
	}
	w.indexEvery = every
	t.Cleanup(func() { w.Close() })
	return w
}

func temp(t testing.TB) string { return filepath.Join(t.TempDir(), "x.trak") }

func app(t testing.TB, w *Writer, list string, v any) Append {
	t.Helper()
	a, err := w.Append(list, v)
	if err != nil {
		t.Fatalf("append %s: %v", list, err)
	}
	return a
}

func build(i int) map[string]any {
	return map[string]any{"user": fmt.Sprintf("u%d", i), "log": fmt.Sprintf("line 1\n--[ log ]--\nbuild %d", i),
		"host": map[string]any{"name": "h", "cores": i}}
}

func text(t testing.TB, v *View, path string) string {
	t.Helper()
	s, err := v.Text(path)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return s
}

func dumpOf(t testing.TB, v *View) any {
	t.Helper()
	d, err := Dump(v.Root())
	if err != nil {
		t.Fatalf("dump at %d: %v", v.Version(), err)
	}
	return d
}

// TestEveryMoment writes a random history next to a plain copy of it in memory, and
// requires every version, read in every way, to match.
func TestEveryMoment(t *testing.T) {
	for _, every := range []int{1, 7, 40, 5000} {
		t.Run(fmt.Sprint(every), func(t *testing.T) {
			name := temp(t)
			w := create(t, name, ciSchema, every)
			r := rand.New(rand.NewPCG(5, uint64(every)))
			type step struct {
				what string
				log  []string
			}
			type bld struct {
				user, log string
				status    []string
				steps     []*step
				gone      bool
			}
			var builds []*bld
			var retries []string
			dump := func() any {
				bs := []any{}
				for i, b := range builds {
					if b.gone {
						continue
					}
					st, steps := []any{}, []any{}
					for _, s := range b.status {
						st = append(st, s)
					}
					for _, s := range b.steps {
						log := []any{}
						for _, l := range s.log {
							log = append(log, l)
						}
						steps = append(steps, map[string]any{"what": s.what, "notes": map[string]any{"log": log}})
					}
					bs = append(bs, map[string]any{"user": b.user, "log": b.log, "parent": nil, "status": st, "steps": steps,
						"host": map[string]any{"name": "h", "cores": fmt.Sprint(i), "os": "linux"}})
				}
				rs := []any{}
				for _, x := range retries {
					rs = append(rs, x)
				}
				return map[string]any{"name": []any{}, "builds": bs, "config": map[string]any{"retries": rs, "motto": []any{}}}
			}
			want := []any{dump()}
			for len(want) < 400 {
				i := 0
				if len(builds) > 0 {
					i = r.IntN(len(builds))
				}
				switch x := r.IntN(12); {
				case len(builds) == 0 || x < 4:
					i = len(builds)
					b := build(i)
					builds = append(builds, &bld{user: b["user"].(string), log: b["log"].(string)})
					app(t, w, "builds", b)
				case x < 6:
					s := []string{"ok", "failed"}[r.IntN(2)]
					builds[i].status = append(builds[i].status, s)
					app(t, w, fmt.Sprintf("builds.%d.status", i), s)
				case x < 8:
					builds[i].steps = append(builds[i].steps, &step{what: "make"})
					app(t, w, fmt.Sprintf("builds.%d.steps", i), map[string]any{"what": "make"})
				case x < 9 && len(builds[i].steps) > 0:
					j := r.IntN(len(builds[i].steps))
					s := builds[i].steps[j]
					s.log = append(s.log, fmt.Sprint(len(want)))
					app(t, w, fmt.Sprintf("builds.%d.steps.%d.notes.log", i, j), fmt.Sprint(len(want)))
				case x < 11:
					b := builds[i]
					b.gone = !b.gone
					op := w.Restore
					if b.gone {
						op = w.Remove
					}
					if _, err := op(fmt.Sprintf("builds.%d", i)); err != nil {
						t.Fatal(err)
					}
				default:
					retries = append(retries, fmt.Sprint(x))
					app(t, w, "config.retries", x)
				}
				want = append(want, dump())
			}
			compare := func(f *File, how string) {
				t.Helper()
				for v := len(want) - 1; v >= 0; v -= 1 + r.IntN(3) {
					view, err := f.At(uint64(v))
					if err != nil {
						t.Fatal(err)
					}
					if got := dumpOf(t, view); !reflect.DeepEqual(got, want[v]) {
						t.Fatalf("%s: version %d:\n got %v\nwant %v", how, v, got, want[v])
					}
					byTime, err := f.AsOf(at(v).Add(time.Millisecond))
					if err != nil || byTime.Version() != uint64(v) {
						t.Fatalf("%s: as of version %d's time: %v %v", how, v, byTime, err)
					}
				}
			}
			compare(w.File, "writer")
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			if err := Check(name, nil); err != nil {
				t.Fatal(err)
			}
			f, err := Open(name)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			compare(f, "reader")
			n := 0
			if err := f.Changes(10, 300, "builds", func(a Append) error { n++; return nil }); err != nil || n == 0 || n > 290 {
				t.Errorf("changes: %d %v", n, err)
			}
		})
	}
}

func TestRowsAndRemoval(t *testing.T) {
	w := create(t, temp(t), ciSchema, 50)
	for i := 0; i < 300; i++ {
		app(t, w, "builds", build(i))
	}
	before := w.Latest()
	gone := map[uint64]bool{}
	for _, m := range []uint64{0, 1, 5, 17, 18, 19, 255, 256, 299} {
		if _, err := w.Remove(fmt.Sprintf("builds.%d", m)); err != nil {
			t.Fatal(err)
		}
		gone[m] = true
	}
	l, err := w.Latest().List("builds")
	if err != nil {
		t.Fatal(err)
	}
	if l.Len() != 291 || l.Count() != 300 || !l.Removed(17) || l.Removed(16) {
		t.Fatalf("len %d, count %d", l.Len(), l.Count())
	}
	var live []uint64
	for m := uint64(0); m < 300; m++ {
		if !gone[m] {
			live = append(live, m)
		}
	}
	for row, m := range live {
		if l.Number(uint64(row)) != m {
			t.Fatalf("row %d is item %d, not %d", row, l.Number(uint64(row)), m)
		}
	}
	for _, c := range [][2]uint64{{0, 291}, {3, 20}, {240, 260}, {290, 500}} {
		var got []uint64
		l.Range(c[0], c[1], func(m uint64, item any) error {
			got = append(got, m)
			if p := item.(*Object).Path(); p != fmt.Sprintf("builds.%d", m) {
				t.Errorf("item %d has path %s", m, p)
			}
			return nil
		})
		if !reflect.DeepEqual(got, live[c[0]:min(c[1], 291)]) {
			t.Errorf("rows %v: %v", c, got)
		}
	}
	if s := text(t, w.Latest(), "builds.-1.user"); s != "u298" {
		t.Errorf("last item: %s", s)
	}
	if o, err := w.Latest().Object("builds.17"); err != nil || !o.Removed() {
		t.Errorf("a removed item: %v", err)
	}
	if l, _ := before.List("builds"); l.Len() != 300 {
		t.Errorf("an old view changed: %d", l.Len())
	}
	if _, err := w.Remove("builds.17"); err == nil {
		t.Error("removed twice")
	}
	if _, err := w.Restore("builds.16"); err == nil {
		t.Error("restored an item that is there")
	}
	if _, err := w.Remove("builds.300"); !errors.Is(err, ErrNotFound) {
		t.Errorf("removed a missing item: %v", err)
	}
}

func TestDefaults(t *testing.T) {
	name := temp(t)
	w := create(t, name, ciSchema, 1000)
	v0 := w.Latest()
	l, err := v0.Value("config.retries")
	if n, nerr := l.Num(); err != nil || nerr != nil || !l.Default || n != 2 {
		t.Fatalf("retries: %+v %v", l, err)
	}
	if s := text(t, v0, "config.motto"); s != "Build it.\nThen \"test\" it." {
		t.Errorf("motto: %q", s)
	}
	app(t, w, "config.retries", 5)
	app(t, w, "builds", map[string]any{"user": "x", "log": "", "host": map[string]any{"name": "h"}})
	v := w.Latest()
	if text(t, v, "config.retries") != "5" || text(t, v0, "config.retries") != "2" {
		t.Error("a setting changed in an old view, or didn't in a new one")
	}
	o, _ := v.Object("builds.0")
	vals, err := o.Values()
	if want := map[string]string{"user": "x", "log": "", "host.name": "h", "host.os": "linux"}; err != nil || !reflect.DeepEqual(vals, want) {
		t.Errorf("values: %v %v", vals, err)
	}
	if s := text(t, v, "builds.0.status"); s != "running" {
		t.Errorf("status: %q", s)
	}
	w.Remove("config.retries.0")
	if s := text(t, w.Latest(), "config.retries"); s != "2" {
		t.Errorf("retries after undo: %q", s)
	}
}

func TestSchemaChange(t *testing.T) {
	name := temp(t)
	w := create(t, name, ciSchema, 3)
	for i := 0; i < 5; i++ {
		app(t, w, "builds", build(i))
	}
	app(t, w, "builds.4.status", "ok")
	app(t, w, "builds", map[string]any{"user": "x", "log": "", "host": map[string]any{"name": "h"}})
	w.Close()
	bad := []string{
		strings.Replace(ciSchema, "  log: text,\n", "", 1),
		strings.Replace(ciSchema, "  user: str,", "  user: num,", 1),
		strings.Replace(ciSchema, "ok, failed", "ok", 1),
		strings.Replace(ciSchema, "  log: text,", "  log: text,\n  cost: num,", 1),
	}
	for _, s := range bad {
		if _, err := OpenWriter(name, s, nil); !errors.As(err, new(*SchemaError)) {
			t.Errorf("accepted a bad change: %v", err)
		}
	}
	next := ciSchema
	for _, c := range [][2]string{
		{"  name: list(str) = \"ci\",", "  people: list(str),\n  name: list(str) = \"new\","},
		{"  user: str,", "  tags: list(str),\n  cost: num = 7,\n  who: opt(str),\n  user: str,"},
		{"retries: list(num) = 2", "retries: list(num) = 3"},
		{"cores: opt(num)", "cores: num = 8"},
		{"running, ok, failed)", "queued, running, ok, failed)"},
	} {
		if !strings.Contains(next, c[0]) {
			t.Fatal(c[0])
		}
		next = strings.Replace(next, c[0], c[1], 1)
	}
	w = create(t, name, next, 3)
	if s := text(t, w.Latest(), "config.retries"); s != "3" {
		t.Errorf("the new default: %s", s)
	}
	old, err := w.At(3)
	if err != nil || text(t, old, "config.retries") != "2" {
		t.Errorf("the old default: %v", err)
	}
	v := w.Latest()
	if text(t, v, "builds.1.cost") != "7" || text(t, v, "builds.1.who") != "" || text(t, v, "builds.1.user") != "u1" || text(t, v, "builds.4.status") != "ok" || text(t, v, "builds.5.host.cores") != "8" {
		t.Error("old items under the new schema")
	}
	b := build(5)
	b["cost"] = 9
	w.AppendAt("builds", b, t0.Add(time.Hour))
	w.AppendAt("builds.2.tags", "slow", t0) // the clock stepped back
	w.AppendAt("people", "ann", t0)
	w.AppendAt("builds.4.status", "queued", t0)
	want := dumpOf(t, w.Latest())
	w.Close()
	if err := Check(name, nil); err != nil {
		t.Fatal(err)
	}
	f, err := Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if got := dumpOf(t, f.Latest()); !reflect.DeepEqual(got, want) {
		t.Errorf("reopened:\n got %v\nwant %v", got, want)
	}
	if a, _ := f.Record(f.Version()); !a.Time.Equal(t0.Add(time.Hour)) {
		t.Errorf("time went back: %v", a.Time)
	}
	// Opening with the same schema writes nothing.
	size := f.Size()
	w = create(t, name, next, 3)
	if w.Size() != size {
		t.Error("the same schema was written again")
	}
}

func TestFollow(t *testing.T) {
	name := temp(t)
	w := create(t, name, ciSchema, 10)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r, err := Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var wg sync.WaitGroup
	for _, f := range []*File{w.File, r} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sub := f.Subscribe("builds.1", 0)
			var got []string
			for len(got) < 3 {
				as, err := sub.Next(ctx)
				if err != nil {
					t.Error(err)
					return
				}
				for _, a := range as {
					got = append(got, a.Op.String()+" "+a.Path)
				}
			}
			if want := []string{"added builds.1", "added builds.1.status.0", "removed builds.1"}; !reflect.DeepEqual(got, want) {
				t.Errorf("followed %v", got)
			}
		}()
	}
	for i := 0; i < 30; i++ {
		app(t, w, "builds", build(i))
	}
	app(t, w, "builds.1.status", "ok")
	w.Remove("builds.1")
	wg.Wait()
	short, stop := context.WithTimeout(ctx, 10*time.Millisecond)
	defer stop()
	if _, err := w.Wait(short, w.Version()); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("wait: %v", err)
	}
}

// TestConcurrent reads while writing; run it with -race.
func TestConcurrent(t *testing.T) {
	w := create(t, temp(t), ciSchema, 20)
	var wg sync.WaitGroup
	for g := 0; g < 3; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for w.Version() < 300 {
				v := w.Latest()
				l, err := v.List("builds")
				if err != nil {
					t.Error(err)
					return
				}
				if l.Count() > 0 {
					if _, err := v.Text(fmt.Sprintf("builds.%d.log", l.Count()-1)); err != nil {
						t.Error(err)
						return
					}
				}
			}
		}()
	}
	err := w.Bulk(func() error {
		for i := 0; i < 150; i++ {
			app(t, w, "builds", build(i))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 150; i++ {
		app(t, w, fmt.Sprintf("builds.%d.status", i), "ok")
	}
	wg.Wait()
}

func TestSearch(t *testing.T) {
	w := create(t, temp(t), ciSchema, 20)
	for i := 0; i < 100; i++ {
		app(t, w, "builds", build(i))
		app(t, w, fmt.Sprintf("builds.%d.status", i), "ok")
	}
	find := func(q Query) (out []string) {
		if err := w.Search(context.Background(), q, func(h Hit) bool {
			out = append(out, fmt.Sprintf("%s+%d", h.Leaf, h.Offset))
			return len(out) < 5
		}); err != nil {
			t.Fatal(err)
		}
		return
	}
	if got := find(Query{Text: "BUILD 9", Fold: true}); !reflect.DeepEqual(got, []string{"builds.99.log+19", "builds.98.log+19", "builds.97.log+19", "builds.96.log+19", "builds.95.log+19"}) {
		t.Errorf("found %v", got)
	}
	if got := find(Query{Text: "build 9", Under: "builds.9"}); !reflect.DeepEqual(got, []string{"builds.9.log+19"}) {
		t.Errorf("found %v", got)
	}
	if got := find(Query{Text: "build 9", Before: 100}); !reflect.DeepEqual(got, []string{"builds.9.log+19"}) {
		t.Errorf("found %v", got)
	}
	if got := find(Query{Text: "build 9", Before: 25}); !reflect.DeepEqual(got, []string{"builds.9.log+19"}) {
		t.Errorf("found %v", got) // in a stretch before several index lines
	}
	if got := find(Query{Text: "user: "}); got != nil {
		t.Errorf("found the framing: %v", got)
	}
}

func TestFoldCase(t *testing.T) {
	var b, want []byte
	for i := 0; i < 256*3+5; i++ {
		c := byte(i * 7)
		b = append(b, c)
		if c >= 'A' && c <= 'Z' {
			c += 32
		}
		want = append(want, c)
	}
	if foldCase(b); !bytes.Equal(b, want) {
		t.Errorf("got %q", b)
	}
}

func TestTornTail(t *testing.T) {
	name := temp(t)
	w := create(t, name, ciSchema, 4)
	for i := 0; i < 10; i++ {
		app(t, w, "builds", build(i))
	}
	w.Close()
	whole, _ := os.ReadFile(name)
	for cut := len(whole); cut > len(whole)-700; cut -= 13 {
		os.WriteFile(name, whole[:cut], 0o644)
		f, err := Open(name)
		if err != nil {
			t.Fatalf("cut at %d: %v", cut, err)
		}
		v := f.Version()
		f.Close()
		w := create(t, name, "", 4)
		if w.Version() != v {
			t.Fatalf("cut at %d: the writer sees %d, the reader %d", cut, w.Version(), v)
		}
		app(t, w, "builds", build(int(v)))
		w.Close()
		if err := Check(name, nil); err != nil {
			t.Fatalf("cut at %d: %v", cut, err)
		}
	}
	// A damaged record before the end is no torn append: nothing is cut off.
	broken := []byte(strings.Replace(string(whole), "user: u7\n", "user= u7\n", 1))
	os.WriteFile(name, broken, 0o644)
	if w, err := OpenWriter(name, "", nil); err == nil {
		w.Close()
	}
	if b, _ := os.ReadFile(name); len(b) != len(broken) {
		t.Errorf("the writer cut a damaged file from %d bytes to %d", len(broken), len(b))
	}
	// A crash while the file is being created.
	for _, cut := range []int{0, 5, 9, 60} {
		os.WriteFile(name, whole[:cut], 0o644)
		w := create(t, name, ciSchema, 4)
		app(t, w, "builds", build(0))
		w.Close()
	}
	os.WriteFile(name, []byte("something else\n"), 0o644)
	if _, err := OpenWriter(name, ciSchema, nil); err == nil {
		t.Error("overwrote a file that isn't trak")
	}
}

func TestBulkRemoval(t *testing.T) {
	name := temp(t)
	w := create(t, name, ciSchema, indexAppends)
	err := w.Bulk(func() error {
		for i := 0; i < 20000; i++ {
			a := app(t, w, "config.retries", i)
			if _, err := w.Remove(a.Path); err != nil {
				return err
			}
		}
		return w.Close() // what is held must reach the file
	})
	if err != nil {
		t.Fatal(err)
	}
	f, err := Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	l, err := f.Latest().List("config.retries")
	if err != nil || l.Len() != 0 || l.Count() != 20000 {
		t.Fatalf("%d of %d, %v", l.Len(), l.Count(), err)
	}
}

func TestWriterErrors(t *testing.T) {
	name := temp(t)
	w := create(t, name, ciSchema, 1000)
	app(t, w, "builds", build(0))
	with := func(k string, v any) map[string]any {
		b := build(1)
		b[k] = v
		return b
	}
	for _, c := range []struct {
		list string
		v    any
		msg  string
	}{
		{"nope", "x", "not a list"},
		{"builds.0", "x", "not a list"},
		{"builds.5.status", "ok", "no item 5"},
		{"builds.0.status", "great", "not one of"},
		{"config.retries", "x", "not a num"},
		{"builds", with("parent", "builds.9"), "item 9"},
		{"builds", with("parent", "a b"), "bad path"},
		{"builds", with("status", "ok"), "is a list"},
		{"builds", with("colour", "red"), "no field colour"},
		{"builds", with("user", nil), "user is missing"},
		{"builds", with("user", 5), "not a number"},
		{"builds", "x", "map[string]any"},
	} {
		if _, err := w.Append(c.list, c.v); err == nil || !strings.Contains(err.Error(), c.msg) {
			t.Errorf("append %s %v: %v, want %q", c.list, c.v, err, c.msg)
		}
	}
	if w.Version() != 1 {
		t.Errorf("a refused append was written")
	}
	if _, err := OpenWriter(name, "", nil); !errors.Is(err, ErrLocked) {
		t.Errorf("second writer: %v", err)
	}
	w.Close()
	if _, err := w.Append("name", "x"); !errors.Is(err, ErrClosed) {
		t.Errorf("append after close: %v", err)
	}
}

func TestSchemaErrors(t *testing.T) {
	for src, msg := range map[string]string{
		"root r { a: list(strr) }":                         "unknown type strr",
		"root r { a: list(str), a: list(num) }":            "defined twice",
		"root r { a: str }":                                "holds only lists",
		"root r { a: event str }":                          "expected , or }",
		"root r { a: list(list(str)) }":                    "list can't hold list",
		"root r { a: list(opt(str)) }":                     "list can't hold opt",
		"root r { a: list(num) = x }":                      "not a default",
		"root r { a: list(enum(a, b)) = c }":               "not a default",
		"root r { a: list(path) = \"x\" }":                 "can't have a default",
		"root r { a: list({ b: opt(str) = \"x\" }) }":      "can't be both",
		"root r { a: list(str) = \"x }":                    "no closing quote",
		"root r { a: list({ b: opt({ c: list(str) }) }) }": "can't contain lists",
		"object o { x: list(o) }\nroot r { o: list(o) }":   "contains itself",
		"object o { x: num }":                              "no root",
		"root r { a: list str }":                           "expected \"(\"",
	} {
		_, err := ParseSchema(src)
		if err == nil || !strings.Contains(err.Error(), msg) {
			t.Errorf("%s: %v, want %q", src, err, msg)
		}
	}
	s, err := ParseSchema("root r {\n a: list(str) = " + Quote("say \"hi\"\n\\o/") + ", # desc\n}\n")
	if err != nil {
		t.Fatal(err)
	}
	if f := s.Field("a"); f.Default != "say \"hi\"\n\\o/" || f.Desc != "desc" || f.TypeString() != "list(str)" {
		t.Errorf("%+v", f)
	}
}
