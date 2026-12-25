package trak

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The conformance vectors in ../conformance are written by this test:
//
//	go test -run TestVectors -update
//
// valid/NAME.trak has NAME.json: the tree at some versions, removed items left
// out, and the removed items. invalid/NAME.trak has NAME.txt: what check must say
// about it, with "open: " first if opening it must fail, and NAME.json: what the Go
// reader makes of it, at every version, which the JS reader must make of it too.

var update = flag.Bool("update", false, "rewrite the conformance vectors")

const vectorDir = "../conformance"

type vector struct {
	name   string
	schema string
	every  int // appends between index lines
	steps  func(app func(list string, v any), w *Writer)
	tail   string                // bytes after the end: a torn append
	torn   bool                  // valid, with a torn end that patch makes
	reason string                // invalid: what check says
	patch  func(b []byte) []byte // invalid: changes made after writing
	open   bool                  // invalid: Open must fail too
}

const leafSchema = `# Lists of values.
root leaves {
  words: list(str),
  notes: list(text) = "none
yet",
  counts: list(num) = -1.5,
  states: list(enum(a, b, c)) = b,
  links: list(path),
}
`

const deepSchema = `# A file description.
# Two lines.

# The root.
root deep {
  a: list(a),
}

object a {
  x: num = 7,
  b: list({ y: opt(num), meta: opt({ why: text, when: str = "now" }), in: { c: list(enum(on, off)) } }),
}
`

func vectors() []vector {
	ci := func(app func(string, any), w *Writer) {
		for i := 0; i < 4; i++ {
			app("builds", build(i))
			app(fmt.Sprintf("builds.%d.status", i), "running")
		}
		app("builds.1.status", "ok")
		app("config.retries", 3)
		app("builds", map[string]any{"user": "x", "log": "", "host": map[string]any{"name": "h", "os": "windows"}, "parent": "builds.1"})
		app("builds.3.status", "failed")
	}
	growth := func(app func(string, any), w *Writer) {
		for i := 0; i < 600; i++ {
			app("counts", i)
			if i%37 == 0 {
				app("words", fmt.Sprintf("w%d", i))
			}
		}
	}
	group := func(app func(string, any), w *Writer) {
		ci(app, w)
		err := w.Together(func(g *Group) error {
			g.Append("builds", build(5))
			g.Append("builds.5.status", "ok")
			g.Remove("builds.2")
			_, err := g.Append("config.motto", "Together.")
			return err
		})
		if err != nil {
			panic(err)
		}
	}
	replace := func(old, new string) func(b []byte) []byte {
		return func(b []byte) []byte { return bytes.Replace(b, []byte(old), []byte(new), 1) }
	}
	return []vector{
		{name: "valid/001-ci", schema: ciSchema, every: 5, steps: ci},
		{name: "valid/002-empty", schema: ciSchema, steps: func(func(string, any), *Writer) {}},
		{name: "valid/003-values", schema: leafSchema, steps: func(app func(string, any), w *Writer) {
			app("words", "hello")
			app("words", "")
			app("notes", "line one\nline two\n")
			app("notes", "--[ notes ]--\n==[ fake.0 9 20261113T090000.000Z ]==A\n--[ /notes ]--")
			app("counts", "-1.5e-3")
			app("states", "c")
			app("links", "words.1")
			app("links", "notes")
			app("words", "日本語 🎉\r")
		}},
		{name: "valid/004-deep", schema: deepSchema, every: 4, steps: func(app func(string, any), w *Writer) {
			for i := 0; i < 3; i++ {
				app("a", map[string]any{"x": i})
				for j := 0; j < 3; j++ {
					v := map[string]any{"y": j}
					if j == 1 {
						v = map[string]any{"meta": map[string]any{"why": "because\nof this"}}
					}
					app(fmt.Sprintf("a.%d.b", i), v)
					app(fmt.Sprintf("a.%d.b.%d.in.c", i, j), "on")
				}
			}
			app("a", nil)
			app("a.0.b.1.in.c", "off")
			app("a.2.b.0.in.c", "off")
		}},
		{name: "valid/005-growth", schema: leafSchema, every: 50, steps: growth},
		{name: "valid/006-growth-no-index", schema: leafSchema, every: 5000, steps: growth},
		{name: "valid/007-index-each", schema: ciSchema, every: 1, steps: ci},
		{name: "valid/008-removal", schema: ciSchema, every: 9, steps: func(app func(string, any), w *Writer) {
			for i := 0; i < 40; i++ {
				app("builds", build(i))
				if i%3 == 0 {
					w.Remove(fmt.Sprintf("builds.%d", i/2))
				}
				if i%9 == 8 {
					w.Restore(fmt.Sprintf("builds.%d", (i-2)/2))
				}
			}
			app("builds.0.status", "ok")
			app("config.retries", 4)
			w.Remove("config.retries.0")
		}},
		{name: "valid/009-schema-change", schema: ciSchema, every: 3, steps: func(app func(string, any), w *Writer) {
			ci(app, w)
			later := strings.Replace(ciSchema, "  user: str,", "  tags: list(str),\n  cost: num = 7,\n  user: str,", 1)
			next(w, strings.Replace(later, "retries: list(num) = 2", "retries: list(num) = 3", 1))
			app("builds.0.tags", "old")
			app("builds.0.status", "ok")
			b := build(5)
			b["cost"] = 1
			app("builds", b)
			app("builds.5.tags", "new")
			app("builds.5.steps", map[string]any{"what": "make"})
		}},
		{name: "valid/010-torn-tail", schema: ciSchema, every: 5, steps: ci, tail: "user: someone\n--[ log ]--\nhalf a"},
		{name: "valid/013-bool", schema: boolSchema, steps: func(app func(string, any), w *Writer) {
			app("on", true)
			app("jobs", map[string]any{"name": "a", "done": false, "quiet": true})
			app("jobs", map[string]any{"name": "b", "done": true, "kept": false})
			app("on", false)
		}},
		{name: "valid/014-default-dropped", schema: "root r {\n  a: list({ s: str, o: opt(num) }),\n}\n", every: 2, steps: func(app func(string, any), w *Writer) {
			for i, s := range []string{
				"",
				"root r {\n  a: list({ s: str, o: num = 5, lvl: num = 1, in: { x: str = \"x\" } }),\n}\n",
				"root r {\n  a: list({ s: str, o: opt(num), lvl: num, in: { x: opt(str) } }),\n}\n",
				"root r {\n  a: list({ s: str, o: opt(num), lvl: num, in: { x: opt(str), y: opt(str) } }),\n}\n",
			} {
				if s != "" {
					next(w, s)
				}
				v := map[string]any{"s": fmt.Sprint(i)}
				if i > 1 {
					v["lvl"] = 7
				}
				app("a", v)
			}
		}},
		{name: "valid/015-new-opt-object", schema: "root r {\n  a: list({ s: str, was: { z: str } }),\n}\n", steps: func(app func(string, any), w *Writer) {
			app("a", map[string]any{"s": "0", "was": map[string]any{"z": "z"}})
			next(w, `root r {
  a: list({ s: str, was: { z: str, opt_: opt({ n: num = 1 }) }, in: { x: num = 2, y: opt({ n: num = 3 }) }, ctx: opt({ n: num = 5, s: str, deep: { m: num = 6 } }) }),
}
`)
			app("a", map[string]any{"s": "1", "was": map[string]any{"z": "z"}})
			app("a", map[string]any{"s": "2", "was": map[string]any{"z": "z", "opt_": map[string]any{}}, "ctx": map[string]any{"s": "s"}})
			next(w, `root r {
  a: list({ s: str, was: opt({ z: str, opt_: opt({ n: num = 1 }) }), in: opt({ x: num = 2, y: opt({ n: num = 3 }) }), ctx: opt({ n: num = 5, s: str, deep: { m: num = 6 } }) }),
}
`)
			app("a", map[string]any{"s": "3"})
		}},
		{name: "valid/011-group", schema: ciSchema, every: 3, steps: group},
		{name: "valid/012-unfinished-group", schema: ciSchema, every: 3, steps: group, torn: true, patch: func(b []byte) []byte {
			// The group's last line and the index line after it.
			return b[:bytes.LastIndex(b, []byte("\n==[ "))+1]
		}},

		{name: "invalid/001-major-3", schema: ciSchema, steps: ci, open: true, reason: "unsupported", patch: replace("trak 2.0", "trak 3.0")},
		{name: "invalid/002-old-1-2", schema: ciSchema, steps: ci, open: true, reason: "unsupported", patch: replace("trak 2.0", "trak 1.2")},
		{name: "invalid/003-schema-syntax", schema: ciSchema, steps: ci, open: true, reason: "expected", patch: replace("builds: list(build)", "builds: list build ")},
		{name: "invalid/004-body-framing", schema: ciSchema, steps: ci, reason: "body: expected user:", patch: replace("user: u1\n", "usr:  u1\n")},
		{name: "invalid/005-bad-num", schema: ciSchema, steps: ci, reason: "not a num", patch: replace("retries: 3\n", "retries: x\n")},
		{name: "invalid/006-bad-enum", schema: ciSchema, steps: ci, reason: "not one of", patch: replace("status: failed\n", "status: faied!\n")},
		{name: "invalid/007-missing-path", schema: ciSchema, steps: ci, reason: "item 7", patch: replace("parent: builds.1\n", "parent: builds.7\n")},
		{name: "invalid/008-time-backwards", schema: ciSchema, every: 8, steps: ci, reason: "before", patch: replace(" 5 20261113T090005.000Z ]==", " 5 20261113T080005.000Z ]==")},
		{name: "invalid/009-version-gap", schema: ciSchema, every: 8, steps: ci, reason: "follows version", patch: replace(" 5 20261113T090005.000Z ]==", " 6 20261113T090005.000Z ]==")},
		{name: "invalid/010-wrong-item", schema: ciSchema, every: 8, steps: ci, reason: "the next item", patch: replace("==[ builds.3 ", "==[ builds.2 ")},
		{name: "invalid/011-wrong-index", schema: ciSchema, every: 5, steps: ci, reason: "index line isn't", patch: func(b []byte) []byte {
			i := bytes.Index(b, []byte("##[ index"))
			i += bytes.IndexByte(b[i:], '\n') - 1
			return append(append(append([]byte(nil), b[:i]...), 'Z'), b[i+1:]...)
		}},
		{name: "invalid/012-torn-tail", schema: ciSchema, steps: ci, reason: "after the last valid append", patch: func(b []byte) []byte { return append(b, "user: x\n"...) }},
		{name: "invalid/014-index-in-group", schema: ciSchema, every: 5, steps: ci, reason: "index line inside a group", patch: func(b []byte) []byte {
			i := bytes.LastIndex(b[:bytes.Index(b, []byte("##[ index"))], []byte("\n==[ "))
			b = append([]byte(nil), b...)
			b[i+2] = '&'
			return b
		}},
		{name: "invalid/013-removed-twice", schema: ciSchema, steps: func(app func(string, any), w *Writer) {
			ci(app, w)
			w.Remove("builds.1")
			w.Remove("builds.2")
			app("config.retries", 1)
		}, reason: "already removed", patch: replace("-builds.2", "-builds.1")},
		// Checks that the random tests rarely reach alone: a planted fault in the JS
		// reader's check went unseen until these (js/test/mutants).
		{name: "invalid/015-head-of-four", schema: ciSchema, steps: ci, reason: "the file is damaged here", patch: replace("==[ builds.1 3 ", "==[ builds.1 3 x ")},
		{name: "invalid/016-version-zero-first", schema: ciSchema, steps: ci, reason: "the file is damaged here", patch: replace(" 3 20261113T090003.000Z ]==", " 03 20261113T090003.000Z ]==")},
		{name: "invalid/017-second-60", schema: ciSchema, steps: ci, reason: "the file is damaged here", patch: replace(" 3 20261113T090003.000Z ]==", " 3 20261113T090060.000Z ]==")},
		{name: "invalid/018-body-too-long", schema: ciSchema, steps: ci, reason: "the file is damaged here", patch: replace(" 1 20261113T090001.000Z ]==dK", " 1 20261113T090001.000Z ]==zzzK")},
		{name: "invalid/019-length-too-many", schema: ciSchema, steps: ci, reason: "lengths, the item has", patch: replace(" 3 20261113T090003.000Z ]==dKCbABCAA\n", " 3 20261113T090003.000Z ]==dKCbABCAAA\n")},
		{name: "invalid/020-closing-frame", schema: ciSchema, steps: ci, reason: "expected the end of log", patch: replace("build 1\n--[ /log ]--", "build 1\n--[ /lag ]--")},
		{name: "invalid/021-removal-with-length", schema: ciSchema, steps: func(app func(string, any), w *Writer) {
			ci(app, w)
			w.Remove("builds.1")
			app("config.retries", 1)
		}, reason: "a removal has no body", patch: func(b []byte) []byte {
			i := bytes.Index(b, []byte("==[ -builds.1 "))
			i += bytes.IndexByte(b[i:], '\n')
			return slices.Insert(bytes.Clone(b), i, 'A')
		}},
		{name: "invalid/022-schema-in-group", schema: ciSchema, steps: func(app func(string, any), w *Writer) {
			group(app, w)
			next(w, ciSchema+"# Again.\n")
			app("config.retries", 1)
		}, reason: "a schema inside a group", patch: func(b []byte) []byte {
			i := bytes.LastIndex(b[:bytes.LastIndex(b, []byte("##[ schema"))], []byte("\n==[ "))
			b = bytes.Clone(b)
			b[i+2] = '&'
			return b
		}},
		{name: "invalid/023-remove-after-last", schema: ciSchema, steps: func(app func(string, any), w *Writer) {
			ci(app, w)
			w.Remove("builds.1")
			app("config.retries", 1)
		}, reason: "builds has no item 5", patch: replace("==[ -builds.1 ", "==[ -builds.5 ")},
		{name: "invalid/024-versions-swapped", schema: ciSchema, every: 5, steps: ci, reason: "follows version", patch: func(b []byte) []byte {
			b = bytes.Replace(b, []byte(" 2 20261113T090002.000Z ]=="), []byte(" # 20261113T090002.000Z ]=="), 1)
			b = bytes.Replace(b, []byte(" 3 20261113T090003.000Z ]=="), []byte(" 2 20261113T090003.000Z ]=="), 1)
			return bytes.Replace(b, []byte(" # 20261113T090002.000Z ]=="), []byte(" 3 20261113T090002.000Z ]=="), 1)
		}},
	}
}

// next gives the file being written a new schema.
func next(w *Writer, schema string) {
	if err := w.writeSchema("", schema, w.st.size); err != nil {
		panic(err)
	}
}

// want is what a reader must find in a valid file.
func want(t *testing.T, f *File) []byte {
	dumps, removed := map[string]any{}, map[string]any{}
	n := f.Version()
	for v := uint64(0); ; v += 1 + n/12 {
		v = min(v, n)
		view, err := f.At(v)
		if err != nil {
			t.Fatal(err)
		}
		dumps[fmt.Sprint(v)] = dumpOf(t, view)
		var gone []string
		for _, ref := range view.Root().Type().Lists() {
			l, err := view.List(ref.Rel)
			if err != nil {
				t.Fatal(err)
			}
			for m := uint64(0); m < l.Count(); m++ {
				if l.Removed(m) {
					gone = append(gone, fmt.Sprintf("%s.%d", ref.Rel, m))
				}
			}
		}
		if gone != nil {
			removed[fmt.Sprint(v)] = gone
		}
		if v == n {
			break
		}
	}
	js, _ := json.MarshalIndent(map[string]any{"version": n, "size": f.Size(), "dumps": dumps, "removed": removed}, "", " ")
	return append(js, '\n')
}

func TestVectors(t *testing.T) {
	seen := map[string]bool{}
	// golden compares a vector file, or rewrites it.
	golden := func(t *testing.T, name string, b []byte) string {
		path := filepath.Join(vectorDir, name)
		seen[path] = true
		if *update {
			os.MkdirAll(filepath.Dir(path), 0o755)
			if err := os.WriteFile(path, b, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, b) {
			t.Fatalf("%s is stale or missing: run go test -run TestVectors -update", path)
		}
		return path
	}
	for _, vec := range vectors() {
		t.Run(vec.name, func(t *testing.T) {
			name := temp(t)
			if vec.every == 0 {
				vec.every = 1000
			}
			w := create(t, name, vec.schema, vec.every)
			vec.steps(func(list string, v any) { app(t, w, list, v) }, w)
			w.Close()
			b, err := os.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			if vec.patch != nil {
				nb := vec.patch(b)
				if bytes.Equal(nb, b) {
					t.Fatal("the patch changed nothing")
				}
				b = nb
			}
			out := golden(t, vec.name+".trak", append(b, vec.tail...))
			f, oerr := Open(out)
			if oerr == nil {
				defer f.Close()
			}
			err = Check(out, nil)
			if vec.reason != "" {
				reason := vec.reason
				if vec.open {
					reason = "open: " + reason
				}
				golden(t, vec.name+".txt", []byte(reason+"\n"))
				st := jsState{Error: true}
				if oerr == nil {
					st = stateOf(f, nil)
				}
				js, _ := json.MarshalIndent(st, "", " ")
				golden(t, vec.name+".json", append(js, '\n'))
				if vec.open != (oerr != nil) {
					t.Fatalf("open: %v", oerr)
				}
				if err == nil || !strings.Contains(err.Error(), vec.reason) {
					t.Fatalf("check: %v, want %q", err, vec.reason)
				}
				return
			}
			if oerr != nil {
				t.Fatal(oerr)
			}
			if (err != nil) != (vec.tail != "" || vec.torn) {
				t.Fatalf("check: %v", err)
			}
			golden(t, vec.name+".json", want(t, f))
		})
	}
	all, _ := filepath.Glob(filepath.Join(vectorDir, "*", "*"))
	for _, p := range all {
		if !seen[p] {
			if *update {
				os.Remove(p)
			} else {
				t.Errorf("stray vector file %s", p)
			}
		}
	}
}
