package trak_test

// The Go recipes of docs/COOKBOOK.md. Each ```go block there is a run of lines
// of this file (TestCookbookGo checks that), and each example's output is
// checked by go test.

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	trak "github.com/desx/trak/go"
)

// clock gives one second more on each call, from 2026-11-13 09:00:00 UTC, so the
// examples' times are always the same.
func clock() func() time.Time {
	now := time.Date(2026, 11, 13, 9, 0, 0, 0, time.UTC)
	return func() time.Time { now = now.Add(time.Second); return now }
}

func tempFile(name string) (string, func()) {
	dir, err := os.MkdirTemp("", "cookbook")
	if err != nil {
		log.Fatal(err)
	}
	return filepath.Join(dir, name), func() { os.RemoveAll(dir) }
}

// ciFile writes the file the later recipes start from: two builds, the first failed.
func ciFile() (string, func()) {
	name, done := tempFile("ci.trak")
	w, err := trak.OpenWriter(name, schema, &trak.Options{Now: clock()})
	if err != nil {
		log.Fatal(err)
	}
	b0, _ := w.Append("builds", map[string]any{"user": "ann", "log": "Compiling core...\nld: undefined symbol main"})
	w.Append(b0.Path+".status", "failed")
	w.Append("builds", map[string]any{"user": "bob", "log": "Compiling core...\nok"})
	w.Close()
	return name, done
}

func Example_cookbookCreate() {
	name, done := tempFile("ci.trak")
	defer done()

	// The schema is the one in "What a file looks like" in the README.
	w, err := trak.OpenWriter(name, schema, &trak.Options{Now: clock()}) // leave out Options for the real clock
	if err != nil {
		log.Fatal(err)
	}
	defer w.Close()

	b, err := w.Append("builds", map[string]any{"user": "ann", "log": "Compiling core..."})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(b.Path, b.Version, b.Time.Format(time.RFC3339))

	v := w.Latest()
	status, _ := v.Value(b.Path + ".status") // a list(...) with a default is a setting
	fmt.Println(status, status.Default)

	w.Append(b.Path+".status", "failed") // change it: append to its list
	w.Append("name", "nightly")
	v = w.Latest()
	status, _ = v.Value(b.Path + ".status")
	name, _ := v.Text("name")
	fmt.Println(status, status.Default, name)

	_, err = w.Append(b.Path+".status", "broken")
	var ve *trak.ValueError
	fmt.Println(errors.As(err, &ve), err)
	// Output:
	// builds.0 1 2026-11-13T09:00:01Z
	// running true
	// failed false nightly
	// true builds.0.status: "broken" is not one of running, ok, failed
}

func Example_cookbookTogether() {
	name, done := ciFile()
	defer done()
	w, err := trak.OpenWriter(name, "", nil) // "" keeps the file's schema
	if err != nil {
		log.Fatal(err)
	}
	defer w.Close()

	// Both appends, or after a crash neither.
	err = w.Together(func(g *trak.Group) error {
		if _, err := g.Append("builds.1.status", "ok"); err != nil {
			return err
		}
		_, err := g.Remove("builds.0")
		return err
	})
	fmt.Println(err, w.Version())

	// An error from fn keeps nothing.
	err = w.Together(func(g *trak.Group) error {
		g.Append("builds.1.status", "failed")
		return errors.New("changed my mind")
	})
	s, _ := w.Latest().Text("builds.1.status")
	fmt.Println(err, w.Version(), s)
	// Output:
	// <nil> 5
	// changed my mind 5 ok
}

func Example_cookbookHistory() {
	name, done := ciFile() // versions 1 to 3, at 09:00:01 to 09:00:03 UTC
	defer done()
	f, err := trak.Open(name) // read only; works while another process writes
	if err != nil {
		log.Fatal(err)
	}
	defer f.Close()

	then, _ := f.At(1) // right after version 1
	s, _ := then.Text("builds.0.status")
	fmt.Println(then.Version(), s)

	then, _ = f.AsOf(time.Date(2026, 11, 13, 9, 0, 2, 500e6, time.UTC)) // the last version at or before
	s, _ = then.Text("builds.0.status")
	fmt.Println(then.Version(), s)

	// Every append after version 1, under one path ("" for all).
	f.Changes(1, f.Version(), "builds", func(a trak.Append) error {
		fmt.Println(a.Version, a.Op, a.Path, a.Time.Format("15:04:05"))
		return nil
	})

	// The rows of a list, each with the append that made it.
	builds, _ := f.Latest().List("builds")
	builds.Range(0, builds.Len(), func(m uint64, item any) error {
		b := item.(*trak.Object)
		c, _ := b.Created()
		user, _ := b.Text("user")
		fmt.Println(m, user, c.Version)
		return nil
	})
	fmt.Println(builds.After(2)) // the first row appended after version 2
	// Output:
	// 1 running
	// 2 failed
	// 2 added builds.0.status.0 09:00:02
	// 3 added builds.1 09:00:03
	// 0 ann 1
	// 1 bob 3
	// 1 <nil>
}

func Example_cookbookFollow() {
	name, done := ciFile()
	defer done()
	f, err := trak.Open(name)
	if err != nil {
		log.Fatal(err)
	}
	defer f.Close()

	// Everything under "builds" after the version we have read.
	sub := f.Subscribe("builds", f.Version())

	go func() { // another program, or another goroutine, writes
		w, err := trak.OpenWriter(name, "", nil)
		if err != nil {
			log.Fatal(err)
		}
		defer w.Close()
		w.Append("builds.1.status", "ok")
		w.Append("name", "nightly") // not under "builds"
		w.Append("builds", map[string]any{"user": "cy", "log": ""})
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for seen := 0; seen < 2; {
		appends, err := sub.Next(ctx) // waits; returns everything new since the last call
		if err != nil {
			log.Fatal(err)
		}
		for _, a := range appends {
			fmt.Println(a.Version, a.Path)
			seen++
		}
	}
	// Output:
	// 4 builds.1.status.0
	// 6 builds.2
}

func Example_cookbookTorn() {
	name, done := ciFile()
	defer done()

	// A crash in the middle of an append leaves part of it at the end.
	fh, _ := os.OpenFile(name, os.O_APPEND|os.O_WRONLY, 0)
	fh.WriteString("user: cy\n--[ log ]--\nCompil")
	fh.Close()

	f, _ := trak.Open(name)
	fmt.Println(f.Version(), f.Damage()) // a reader leaves the torn end out; that is no damage
	f.Close()

	w, err := trak.OpenWriter(name, "", nil) // a writer cuts it off
	fmt.Println(err)
	w.Close()
	// Output:
	// 3 <nil>
	// <nil>
}

func Example_cookbookDamage() {
	name, done := ciFile()
	defer done()

	// Damage in the middle: a byte changed, a block of the disk lost.
	b, _ := os.ReadFile(name)
	os.WriteFile(name, []byte(strings.Replace(string(b), "status: failed", "status: fai!ed!", 1)), 0o644)

	// A reader shows what comes before the damage, and says so.
	f, _ := trak.Open(name)
	fmt.Println(f.Version(), f.Damage())
	f.Close()

	// A writer refuses the file and leaves it as it is.
	_, err := trak.OpenWriter(name, "", nil)
	var fe *trak.FormatError
	fmt.Println(errors.As(err, &fe), fe.Offset)

	// To go on writing, keep the damaged file and start a copy of its first part.
	// What follows the damage is in the old file only.
	os.Rename(name, name+".damaged")
	old, _ := os.ReadFile(name + ".damaged")
	os.WriteFile(name, old[:fe.Offset], 0o644)
	w, err := trak.OpenWriter(name, "", nil)
	fmt.Println(err, w.Version())
	w.Close()
	// Output:
	// 1 the file is damaged here: a record follows at byte 331 (at byte 316)
	// true 316
	// <nil> 1
}

// TestCookbookGo checks that every ```go block in docs/COOKBOOK.md is a run of
// lines of this file, read with one tab less, so that it is code the examples run.
func TestCookbookGo(t *testing.T) {
	src, err := os.ReadFile("cookbook_test.go")
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, l := range strings.Split(string(src), "\n") {
		lines = append(lines, strings.TrimPrefix(l, "\t"))
	}
	blocks := codeBlocks(t, filepath.Join("..", "docs", "COOKBOOK.md"), "go")
	if len(blocks) < 5 {
		t.Fatalf("only %d go blocks in COOKBOOK.md", len(blocks))
	}
	for _, b := range blocks {
		if !contains(lines, b.lines) {
			t.Errorf("COOKBOOK.md line %d: this go block isn't in cookbook_test.go:\n%s", b.line, strings.Join(b.lines, "\n"))
		}
	}
}

type block struct {
	line  int // of its first line in the file
	lines []string
}

// codeBlocks returns the fenced blocks of a Markdown file in one language.
func codeBlocks(t *testing.T, name, lang string) []block {
	fh, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	var out []block
	var cur *block
	sc := bufio.NewScanner(fh)
	for n := 1; sc.Scan(); n++ {
		l := sc.Text()
		switch {
		case cur == nil && l == "```"+lang:
			cur = &block{line: n + 1}
		case cur != nil && l == "```":
			out = append(out, *cur)
			cur = nil
		case cur != nil:
			cur.lines = append(cur.lines, l)
		}
	}
	if cur != nil {
		t.Fatalf("%s: block at line %d doesn't end", name, cur.line)
	}
	return out
}

func contains(all, run []string) bool {
	for i := 0; i+len(run) <= len(all); i++ {
		j := 0
		for j < len(run) && all[i+j] == run[j] {
			j++
		}
		if j == len(run) {
			return true
		}
	}
	return false
}
