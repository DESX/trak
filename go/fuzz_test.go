package trak

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// FuzzRead feeds mutated files to the reader and check: they may fail, but must
// not panic or hang, and what check accepts must read back.
func FuzzRead(f *testing.F) {
	names, _ := filepath.Glob(filepath.Join(vectorDir, "*", "*.trak"))
	for _, n := range names {
		b, _ := os.ReadFile(n)
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, b []byte) { tryRead(t, b) })
}

func tryRead(t *testing.T, b []byte) {
	r, err := NewFile(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		return
	}
	_, err = r.check(nil)
	d, derr := Dump(r.Latest().Root())
	if err == nil && (derr != nil || d == nil) {
		t.Fatalf("a checked file doesn't read back: %v", derr)
	}
}

// TestDamage reads files with a byte changed or the end cut off.
func TestDamage(t *testing.T) {
	names, _ := filepath.Glob(filepath.Join(vectorDir, "valid", "*.trak"))
	if len(names) < 8 {
		t.Fatalf("only %d vectors", len(names))
	}
	for _, n := range names {
		b, _ := os.ReadFile(n)
		for i := 0; i < len(b); i += 1 + len(b)/12 {
			tryRead(t, b[:i])
			c := append([]byte(nil), b...)
			c[i] ^= 1 + byte(i%31)
			tryRead(t, c)
		}
	}
}
