package convert

import (
	"encoding/json"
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
		n, err := File(filepath.Join("testdata", name+".trak"), out)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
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
		if !strings.Contains(string(b), want) || n == 0 {
			t.Errorf("%s: %d appends, %s lacks %s", name, n, b, want)
		}
	}
}
