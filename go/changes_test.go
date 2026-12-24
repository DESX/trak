package trak

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Changes under a path skips through the index, and must give what a scan gives.
func TestChangesSkip(t *testing.T) {
	for _, name := range []string{"001-ci", "004-deep", "005-growth", "007-index-each", "008-removal", "009-schema-change", "011-group"} {
		f, err := Open(filepath.Join(vectorDir, "valid", name+".trak"))
		if err != nil {
			t.Fatal(err)
		}
		var all []Append
		f.Changes(0, f.Version(), "", func(a Append) error { all = append(all, a); return nil })
		unders := map[string]bool{"config": true, "a.1": true, "a.1.b.0.in": true, "builds.1.steps": true, "nothere.0": true, "words": true}
		for _, a := range all {
			for p := a.Path; p != ""; p = p[:max(0, strings.LastIndexByte(p, '.'))] {
				unders[p] = true
			}
		}
		n := f.Version()
		for under := range unders {
			var want []uint64
			for _, a := range all {
				if isUnder(a.Path, under) {
					want = append(want, a.Version)
				}
			}
			for after := uint64(0); after <= n; after += 1 + n/25 {
				for _, upTo := range []uint64{n, after + n/3} {
					var got []uint64
					if err := f.Changes(after, upTo, under, func(a Append) error { got = append(got, a.Version); return nil }); err != nil {
						t.Fatal(err)
					}
					var w []uint64
					for _, v := range want {
						if v > after && v <= min(upTo, n) {
							w = append(w, v)
						}
					}
					if !slices.Equal(got, w) {
						t.Fatalf("%s: under %s after %d up to %d: %v, want %v", name, under, after, upTo, got, w)
					}
				}
			}
		}
		f.Close()
	}
}
