package trak

import (
	"strings"
	"testing"
)

type status string

type host struct {
	Name  string
	Cores *int
	OS    status `trak:"os"`
}

type buildRow struct {
	Path    string `trak:",path"`
	Created Append `trak:",created"`
	Gone    bool   `trak:",removed"`
	User    string
	Status  status // a list of values: its current one
	Log     []byte
	Host    host
	Parent  *string
	Steps   *List
	Extra   int // matches nothing
}

func TestStructs(t *testing.T) {
	w := create(t, temp(t), ciSchema, 3)
	four := 4
	a, err := w.Append("builds", buildRow{User: "ann", Log: []byte("ok\n"), Host: host{Name: "h", Cores: &four, OS: "windows"}})
	if err != nil {
		t.Fatal(err)
	}
	parent := a.Path
	if _, err := w.Append("builds", &buildRow{User: "bob", Host: host{Name: "g"}, Parent: &parent}); err != nil {
		t.Fatal(err)
	}
	w.Append("builds.1.status", status("ok"))
	w.Append("builds.1.steps", map[string]any{"what": "make", "notes": struct{ Log []string }{}})
	w.Append("builds", map[string]any{"user": "cy", "log": "", "host": host{Name: "k"}})
	w.Remove("builds.0")
	if _, err := w.Append("builds", buildRow{User: "x", Host: host{Name: "h"}, Steps: &List{}}); err == nil || !strings.Contains(err.Error(), "list") {
		t.Fatalf("a list in a struct: %v", err)
	}
	if _, err := w.Append("builds", struct {
		Who string `trak:"whom"`
	}{"x"}); err == nil {
		t.Fatal("a tag that names nothing was taken")
	}

	l, _ := w.Latest().List("builds")
	rows, err := Items[buildRow](l, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("%d rows", len(rows))
	}
	b := rows[0]
	if b.Path != "builds.1" || b.Created.Version != 2 || b.Gone || b.User != "bob" || b.Status != "ok" || b.Host.Name != "g" || b.Host.OS != "linux" || b.Host.Cores != nil || b.Parent == nil || *b.Parent != "builds.0" || b.Steps.Len() != 1 || b.Log == nil {
		t.Fatalf("row 0: %+v", b)
	}
	if c := rows[1]; c.User != "cy" || c.Status != "running" || c.Parent != nil {
		t.Fatalf("row 1: %+v", c)
	}
	var first buildRow
	o, _ := w.Latest().Object("builds.0")
	if err := o.Decode(&first); err != nil || !first.Gone || string(first.Log) != "ok\n" || *first.Host.Cores != 4 || first.Host.OS != "windows" {
		t.Fatalf("builds.0: %v %+v", err, first)
	}
	var cfg struct {
		Name   string
		Config struct {
			Retries float64
			Motto   string
		}
		Builds *List
	}
	if err := w.Latest().Root().Decode(&cfg); err != nil || cfg.Name != "ci" || cfg.Config.Retries != 2 || !strings.HasPrefix(cfg.Config.Motto, "Build it.") || cfg.Builds.Count() != 3 {
		t.Fatalf("root: %v %+v", err, cfg)
	}
	var bad struct{ Builds []string }
	if err := w.Latest().Root().Decode(&bad); err == nil {
		t.Fatal("a list of objects went into a slice")
	}
	var wrong struct {
		User int
	}
	if err := o.Decode(&wrong); err == nil {
		t.Fatal("a str went into an int")
	}
	names, err := Items[string](mustList(t, w.Latest(), "builds.1.status"), 0, 5)
	if err != nil || len(names) != 1 || names[0] != "ok" {
		t.Fatalf("values: %v %v", names, err)
	}
}

func mustList(t *testing.T, v *View, path string) *List {
	t.Helper()
	l, err := v.List(path)
	if err != nil {
		t.Fatal(err)
	}
	return l
}
