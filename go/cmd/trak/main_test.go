package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func vectorPath(dir, name string) string {
	return filepath.Join("..", "..", "..", "conformance", dir, name+".trak")
}

func runCLI(args ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	code := run(args, &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestCLI(t *testing.T) {
	ok := vectorPath("valid", "004-deep")
	cases := []struct {
		args []string
		code int
		out  string
	}{
		{[]string{"check", ok}, 0, "ok, 24 versions"},
		{[]string{"check", vectorPath("invalid", "011-wrong-index")}, 1, ""},
		{[]string{"stat", ok}, 0, "footer bytes"},
		{[]string{"schema", ok}, 0, "root deep {"},
		{[]string{"get", ok, "a.1.b.1.meta.why"}, 0, "because\nof this\n"},
		{[]string{"get", ok, "a.1.b.1"}, 0, "a.1.b.1.meta.when: now"},
		{[]string{"get", ok, "a.0.b.1.in.c"}, 0, "2 items"},
		{[]string{"get", ok, "a", "--at", "2"}, 0, "a: 1 items"},
		{[]string{"get", ok, "a", "--at", "2026-11-13T09:00:09Z"}, 0, "a: 2 items"},
		{[]string{"get", ok, "."}, 0, "a: 4 items"},
		{[]string{"get", ok, "a.0.b.0.meta"}, 0, ""},
		{[]string{"get", ok, "a.9"}, 1, ""},
		{[]string{"get", ok, "a", "--at", "x"}, 2, ""},
		{[]string{"get", vectorPath("valid", "008-removal"), "builds"}, 0, "removed"},
		{[]string{"search", ok, "BECAUSE"}, 0, "a.2.b.1.meta.why: because of this"},
		{[]string{"convert", filepath.Join("..", "..", "internal", "convert", "testdata", "001-ci.trak"), filepath.Join(t.TempDir(), "new.trak")}, 0, "appends"},
		{[]string{"get", ok}, 2, ""},
		{[]string{"nope"}, 2, ""},
		{nil, 2, ""},
	}
	for _, c := range cases {
		code, out, errOut := runCLI(c.args...)
		if code != c.code || !strings.Contains(out, c.out) {
			t.Errorf("trak %v: exit %d, out %q, err %q", c.args, code, out, errOut)
		}
	}
	code, _, errOut := runCLI("check", vectorPath("invalid", "004-body-framing"))
	if code != 1 || !strings.Contains(errOut, "body: expected user:") {
		t.Errorf("check invalid: %d %q", code, errOut)
	}
}

func TestServeArgs(t *testing.T) {
	if code, _, _ := runCLI("serve"); code != 2 {
		t.Errorf("no dir: exit %d", code)
	}
	if code, _, _ := runCLI("serve", t.TempDir(), "--prefix", "x"); code != 2 {
		t.Errorf("bad prefix: exit %d", code)
	}
	f := filepath.Join(t.TempDir(), "f")
	_ = os.WriteFile(f, nil, 0o644)
	if code, _, _ := runCLI("serve", f); code != 1 {
		t.Errorf("not a dir: exit %d", code)
	}
}
