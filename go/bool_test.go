package trak

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

const boolSchema = `root flags {
  on: list(bool) = false,
  jobs: list({ name: str, done: bool, quiet: opt(bool), kept: bool = true }),
}
`

func TestBool(t *testing.T) {
	s, err := ParseSchema(boolSchema)
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Field("jobs").Item.Type.Field("quiet").TypeString(); got != "opt(bool)" {
		t.Fatalf("type %q", got)
	}
	if _, err := ParseSchema("root r { a: bool = yes }\n"); err == nil {
		t.Fatal("bool = yes was taken")
	}
	w := create(t, temp(t), boolSchema, 1000)
	if b, err := w.Latest().Value("on"); err != nil || mustBool(t, b) {
		t.Fatal("the default isn't false")
	}
	app(t, w, "on", true)
	app(t, w, "jobs", map[string]any{"name": "a", "done": false, "quiet": true})
	app(t, w, "jobs", map[string]any{"name": "b", "done": "true", "kept": false})
	if _, err := w.Append("jobs", map[string]any{"name": "c", "done": "yes"}); err == nil {
		t.Fatal("yes was taken for a bool")
	}
	if _, err := w.Append("jobs", map[string]any{"name": true, "done": true}); err == nil {
		t.Fatal("a Go bool was taken for a str")
	}
	v := w.Latest()
	for path, want := range map[string]bool{"on": true, "jobs.0.done": false, "jobs.0.quiet": true, "jobs.0.kept": true, "jobs.1.done": true, "jobs.1.kept": false} {
		l, err := v.Value(path)
		if err != nil || mustBool(t, l) != want {
			t.Errorf("%s: %v, want %v", path, err, want)
		}
	}
	if l, _ := v.Value("jobs.1.quiet"); l.Present {
		t.Error("an absent opt(bool) is present")
	}
	if l, _ := v.Value("jobs.0.name"); l.Present {
		if _, err := l.Bool(); err == nil {
			t.Error("a str read as a bool")
		}
	}
}

func mustBool(t *testing.T, l Leaf) bool {
	t.Helper()
	b, err := l.Bool()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestDefaultsLeftOut: a field whose value is its default isn't written, and
// reads the same. An item of a list of values always is.
func TestDefaultsLeftOut(t *testing.T) {
	name := temp(t)
	w := create(t, name, `root r {
  states: list(state),
  effort: list(str) = "high",
}
object state {
  busy: bool = false,
  kind: enum(none, job) = none,
  n: num = 0,
  note: str = "x",
}
`, 1000)
	app(t, w, "states", map[string]any{"busy": false, "kind": "job", "n": 0, "note": "x"})
	app(t, w, "effort", "high")
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	body := string(b[bytes.Index(b, []byte("##[ schema ]##")):])
	if strings.Contains(body, "busy:") || strings.Contains(body, "n:") || strings.Contains(body, "note:") || !strings.Contains(body, "kind: job") {
		t.Fatalf("defaults written, or kind left out:\n%s", body)
	}
	v := w.Latest()
	for path, want := range map[string]string{"states.0.busy": "false", "states.0.kind": "job", "states.0.n": "0", "states.0.note": "x", "effort": "high"} {
		if got, err := v.Text(path); err != nil || got != want {
			t.Errorf("%s = %q, %v; want %q", path, got, err, want)
		}
	}
	if l, _ := v.List("effort"); l.Len() != 1 {
		t.Errorf("the effort item equal to the default was not written: %d items", l.Len())
	}
	var s struct {
		Busy bool
		Kind string
		N    int
		Note string
	}
	o, _ := v.Object("states.0")
	if err := o.Decode(&s); err != nil || s.Busy || s.Kind != "job" || s.N != 0 || s.Note != "x" {
		t.Errorf("decoded %+v, %v", s, err)
	}
	if err := Check(name, nil); err != nil {
		t.Error(err)
	}
}
