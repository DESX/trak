package trak

import "testing"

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
