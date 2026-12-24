package convert

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	trak "github.com/desx/trak/go"
)

// The files in testdata are the 1.2 conformance vectors.
func TestConvert(t *testing.T) {
	for name, want := range map[string]string{
		"001-ci":         `"name":["ci-1"]`,
		"008-ci-delta":   `"log":"line 1\n--[ log ]--\nbuild 3"`,
		"010-torn-tail":  `"parent":"builds.1"`,
		"003-leaf-lists": `"links":["words.1","notes","title"]`,
		"004-nested":     `"extra":{"why":"because\nof this"}`,
	} {
		out := filepath.Join(t.TempDir(), "new.trak")
		res, err := File(filepath.Join("testdata", name+".trak"), out)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if (res.Torn > 0) != (name == "010-torn-tail") {
			t.Errorf("%s: %d torn bytes", name, res.Torn)
		}
		if err := trak.Check(out, nil); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		f, err := trak.Open(out)
		if err != nil {
			t.Fatal(err)
		}
		d, err := trak.Dump(f.Latest().Root())
		if err != nil {
			t.Fatal(err)
		}
		f.Close()
		b, _ := json.Marshal(d)
		if !strings.Contains(string(b), want) || res.Appends == 0 {
			t.Errorf("%s: %d appends, %s lacks %s", name, res.Appends, b, want)
		}
	}
}

// One byte changed in an append's line must not drop the appends after it.
func TestConvertDamaged(t *testing.T) {
	whole, err := os.ReadFile(filepath.Join("testdata", "001-ci.trak"))
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.Count(whole, []byte("\n==[ "))
	at := 0
	for i := 1; i <= lines; i++ {
		at += bytes.Index(whole[at:], []byte("\n==[ ")) + 1
		mark := at + bytes.Index(whole[at:], []byte(" ]=="))
		for _, k := range []int{at, mark + 1, mark + 4} {
			b := bytes.Clone(whole)
			b[k] = '~'
			if i == lines && k == at {
				continue // the last line doesn't look like one any more: as good as torn
			}
			dir := t.TempDir()
			old, out := filepath.Join(dir, "old.trak"), filepath.Join(dir, "new.trak")
			os.WriteFile(old, b, 0o644)
			if res, err := File(old, out); err == nil {
				t.Errorf("append %d of %d, byte %d damaged: converted %d appends and said nothing", i, lines, k, res.Appends)
			}
			if _, err := os.Stat(out); err == nil {
				t.Error("a refused file left a new one behind")
			}
		}
	}
}

func TestBlocks(t *testing.T) {
	data := make([]byte, 3*blockSize+77)
	for i := range data {
		data[i] = byte(i * 31 >> 3)
	}
	c := &blocks{in: bytes.NewReader(data), size: int64(len(data))}
	for _, r := range [][2]int{{3*blockSize + 70, 7}, {3*blockSize - 5, 10}, {blockSize - 1, blockSize}, {0, 3}, {10, 2 * blockSize}, {0, 0}} {
		p := make([]byte, r[1])
		if n, err := c.ReadAt(p, int64(r[0])); n != r[1] || err != nil || !bytes.Equal(p, data[r[0]:r[0]+r[1]]) {
			t.Errorf("read of %d at %d: %d, %v", r[1], r[0], n, err)
		}
	}
	if n, err := c.ReadAt(make([]byte, 10), int64(len(data)-4)); n != 4 || err != io.EOF {
		t.Errorf("read past the end: %d, %v", n, err)
	}
}
