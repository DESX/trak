package main

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestMain lets the test binary stand in for the trak command, so that the
// cookbook's shell blocks run without a build.
func TestMain(m *testing.M) {
	if os.Getenv("TRAK_TEST_AS_CLI") == "1" {
		os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}

// TestCookbookShell runs every ```console block of docs/COOKBOOK.md with sh, in a
// directory that holds what the repository's root does for them, and compares
// what each command prints, stderr included. A "$ " line is a command; the lines
// up to the next one are its output. An expected line that ends in " ..." matches
// any line that starts with what comes before it.
func TestCookbookShell(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the cookbook's shell is sh")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, ".bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(exe, filepath.Join(bin, "trak")); err != nil {
		t.Fatal(err)
	}
	sample := filepath.Join("conformance", "valid", "011-group.trak")
	b, err := os.ReadFile(filepath.Join("..", "..", "..", sample))
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(dir, "conformance", "valid"), 0o755)
	if err := os.WriteFile(filepath.Join(dir, sample), b, 0o644); err != nil {
		t.Fatal(err)
	}

	blocks := consoleBlocks(t, filepath.Join("..", "..", "..", "docs", "COOKBOOK.md"))
	if len(blocks) < 2 {
		t.Fatalf("only %d console blocks", len(blocks))
	}
	for _, c := range blocks {
		cmd := exec.Command(sh, "-c", c.cmd)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "TRAK_TEST_AS_CLI=1", "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		out, _ := cmd.CombinedOutput()
		got := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
		if len(out) == 0 {
			got = nil
		}
		if !matches(got, c.want) {
			t.Errorf("COOKBOOK.md line %d: $ %s\ngot:\n%s\nwant:\n%s", c.line, c.cmd, strings.Join(got, "\n"), strings.Join(c.want, "\n"))
		}
	}
}

type console struct {
	line int
	cmd  string
	want []string
}

func consoleBlocks(t *testing.T, name string) []console {
	fh, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	var out []console
	in := false
	sc := bufio.NewScanner(fh)
	for n := 1; sc.Scan(); n++ {
		l := sc.Text()
		switch {
		case !in && l == "```console":
			in = true
		case in && l == "```":
			in = false
		case in && strings.HasPrefix(l, "$ "):
			out = append(out, console{line: n, cmd: l[2:]})
		case in && len(out) > 0:
			out[len(out)-1].want = append(out[len(out)-1].want, l)
		case in:
			t.Fatalf("%s:%d: output before any command", name, n)
		}
	}
	return out
}

func matches(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i, w := range want {
		if p, ok := strings.CutSuffix(w, " ..."); ok {
			if !strings.HasPrefix(got[i], p) {
				return false
			}
		} else if got[i] != w {
			return false
		}
	}
	return true
}
