package trak

import (
	"fmt"
	"testing"
)

// TestAfter checks List.After against reading every item's version, in the
// latest view and in past ones, with removals and index lines in between.
func TestAfter(t *testing.T) {
	name := temp(t)
	w := create(t, name, "root r {\n  a: list(str),\n  b: list(str),\n}\n", 37)
	for i := 0; i < 400; i++ {
		l := []string{"a", "b", "a"}[i%3]
		x := app(t, w, l, fmt.Sprint(i))
		if i%7 == 3 {
			if _, err := w.Remove(x.Path); err != nil {
				t.Fatal(err)
			}
		}
	}
	last := w.Latest().Version()
	for _, at := range []uint64{last, last / 2, 100} {
		v, err := w.At(at)
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{"a", "b"} {
			l, err := v.List(path)
			if err != nil {
				t.Fatal(err)
			}
			var versions []uint64 // of each row
			if err := l.Range(0, l.Len(), func(_ uint64, x any) error {
				a, err := x.(Leaf).Created()
				versions = append(versions, a.Version)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			for ver := uint64(0); ver <= at+2; ver++ {
				want := uint64(0)
				for want < uint64(len(versions)) && versions[want] <= ver {
					want++
				}
				got, err := l.After(ver)
				if err != nil || got != want {
					t.Fatalf("at %d, %s.After(%d) = %d, %v; want %d", at, path, ver, got, err, want)
				}
			}
		}
	}
}
