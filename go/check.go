package trak

import (
	"bytes"
	"fmt"
	"os"
	"sort"
)

// Report summarizes a checked file.
type Report struct {
	Versions    uint64
	Size        int64 // bytes of valid records
	Torn        int64 // bytes after the last one
	SchemaBytes int64
	BodyBytes   int64
	FooterBytes int64
	Indexes     int
	IndexBytes  int64
	footers     []int32
}

// FooterStats returns the mean, 99th percentile and largest footer line.
func (r *Report) FooterStats() (mean float64, p99, max int) {
	if len(r.footers) == 0 {
		return 0, 0, 0
	}
	s := append([]int32(nil), r.footers...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	return float64(r.FooterBytes) / float64(len(s)), int(s[len(s)*99/100]), int(s[len(s)-1])
}

// CheckOptions configure Check.
type CheckOptions struct {
	Progress func(done, total uint64) // called every 65536 versions
}

// Check validates every record of the named file (SPEC §8): the lines and the
// framing, each value, each item's number, and each index line, byte for byte. A
// torn append at the end is an error, reported after the rest has been checked.
func Check(name string, opt *CheckOptions) error {
	_, err := CheckReport(name, opt)
	return err
}

// CheckReport is Check, also returning a summary.
func CheckReport(name string, opt *CheckOptions) (*Report, error) {
	f, err := Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := os.Stat(name)
	if err != nil {
		return nil, err
	}
	rep, err := f.check(opt)
	if err != nil {
		return rep, err
	}
	if rep.Torn = st.Size() - f.Size(); rep.Torn > 0 {
		if err := f.damage(st.Size()); err != nil {
			return rep, err
		}
		return rep, formatErr(f.Size(), "%d bytes after the last valid append", rep.Torn)
	}
	return rep, nil
}

func (f *File) check(opt *CheckOptions) (*Report, error) {
	total := f.Version()
	rep := &Report{Versions: total, Size: f.Size()}
	// Where every record ends, from the last back to the first.
	var ends []int64
	for e := rep.Size; e > firstRecord; {
		r, err := f.rawRecord(e)
		if err != nil {
			return rep, err
		}
		ends = append(ends, e)
		e = r.Start
	}
	// Then replay the file from the start, into a state of its own.
	c := newFile(f.r)
	c.writer = true
	c.mu.Lock()
	defer c.mu.Unlock()
	c.st = newState(nil, firstRecord)
	for i := len(ends) - 1; i >= 0; i-- {
		r, err := c.rawRecord(ends[i])
		if err != nil {
			return rep, err
		}
		size := r.End - r.Footer
		switch r.kind {
		case recIndex:
			if err := c.checkIndex(r); err != nil {
				return rep, err
			}
			rep.Indexes++
			rep.IndexBytes += size
			continue
		case recSchema:
			rep.SchemaBytes += r.End - r.Start
			if err := c.apply(c.st, r); err != nil {
				return rep, err
			}
			continue
		}
		if len(c.schemas) == 0 {
			return rep, formatErr(firstRecord, "the file must start with its schema")
		}
		if opt != nil && opt.Progress != nil && r.Version%65536 == 0 {
			opt.Progress(r.Version, total)
		}
		if err := c.checkAppend(r); err != nil {
			return rep, fmt.Errorf("version %d (%s): %w", r.Version, r.Path, err)
		}
		rep.BodyBytes += r.Footer - r.Start
		rep.FooterBytes += size
		rep.footers = append(rep.footers, int32(size))
	}
	return rep, nil
}

// checkAppend checks one append against the state before it, and applies it.
func (f *File) checkAppend(r *record) error {
	s := f.schemas[len(f.schemas)-1].s
	if err := r.layout(s); err != nil {
		return err
	}
	body, err := f.body(r)
	if err != nil {
		return err
	}
	for _, p := range r.leaves {
		if !p.present {
			continue
		}
		var v *View
		if p.field.Kind == KindPath {
			v = &View{f: f, st: f.st, pos: f.st.size, schema: s, defaults: s}
			f.mu.Unlock()
		}
		err := checkValue(p.field, body[p.off:p.off+p.n], v)
		if v != nil {
			f.mu.Lock()
		}
		if err != nil {
			return formatErr(r.Start+p.off, "%s: %v", p.rel, err)
		}
	}
	return f.apply(f.st, r)
}

// checkIndex requires an index line to be exactly the one that belongs there.
func (f *File) checkIndex(r *record) error {
	if f.st.open {
		return formatErr(r.Start, "an index line inside a group of appends")
	}
	if f.st.version() == 0 || r.Version != f.st.version() || len(f.st.recent) == 0 {
		return formatErr(r.Start, "the index line doesn't follow version %d", r.Version)
	}
	want, err := f.buildIndex(f.st)
	if err != nil {
		return err
	}
	got, err := f.read(r.Start, r.End-r.Start)
	if err != nil {
		return err
	}
	if !bytes.Equal(got, want) {
		return formatErr(r.Start, "the index line isn't what the appends before it give")
	}
	x, err := parseIndex(r, firstRecord)
	if err != nil {
		return err
	}
	keep(f, &f.indexes, x.End, x)
	f.st = newState(x, x.End)
	return nil
}
