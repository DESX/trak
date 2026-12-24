package trak

import (
	"bytes"
	"strconv"
	"strings"
	"time"
)

// Magic is the file's first line.
const Magic = "trak 2.0\n"

// Op says what an append did to its item.
type Op uint8

const (
	Added    Op = iota // a new item
	Removed            // the item left the current state
	Restored           // a removed item came back
)

func (o Op) String() string { return [...]string{"added", "removed", "restored"}[o] }

// Append describes one append.
type Append struct {
	Version uint64
	Path    string // the item
	Op      Op
	Time    time.Time
	Start   int64 // where its body starts
	Footer  int64 // where its footer line starts
	End     int64 // after its footer line
	More    bool  // another append of the same group follows (Writer.Together); set on every one a Group returns
}

// A file is records, each a body and then a line that ends it. Reading goes
// backward: a line gives its body's length, so it gives where the record
// before it ends.

type recKind uint8

const (
	recAppend recKind = iota // ==[ path version time ]==, or =&[ … ]== inside a group
	recIndex                 // ##[ index version time ]##
	recSchema                // ##[ schema ]##
)

type record struct {
	kind    recKind
	Append           // an index has Version, Time and the positions; a schema only the positions
	vals    []uint64 // the line's VLQs after the body length
	letters []byte   // an index line's VLQs, as written, in the buffer it was read from
	off     int64    // where they start, for errors

	// Filled in by layout, for appends.
	list   string // the item's list
	m      uint64 // the item's number
	item   *Field
	leaves []leafPos
	gone   []string // absent opt objects, each with a trailing dot
}

// leafPos is where one leaf of an item sits in its body.
type leafPos struct {
	field   *Field
	rel     string // path relative to the item
	present bool
	off     int64 // from the body start
	n       int64
}

// parseLine parses a record's line, which ends at end. floor is where the
// first record may start.
func parseLine(line []byte, end, floor int64) (*record, error) {
	start := end - int64(len(line))
	bad := func(format string, args ...any) (*record, error) { return nil, formatErr(start, format, args...) }
	if len(line) < 8 || line[len(line)-1] != '\n' {
		return bad("no record ends here")
	}
	r := &record{}
	r.Footer, r.End = start, end
	var head string
	var rest []byte
	switch {
	case bytes.HasPrefix(line, []byte("==[ ")), bytes.HasPrefix(line, []byte("=&[ ")):
		i := bytes.Index(line, []byte(" ]=="))
		if i < 4 {
			return bad("the footer has no ]==")
		}
		head, rest = string(line[4:i]), line[i+4:len(line)-1]
		r.More = line[1] == '&'
	case bytes.HasPrefix(line, []byte("##[ ")):
		i := bytes.Index(line, []byte(" ]##"))
		if i < 4 {
			return bad("the line has no ]##")
		}
		head, rest = string(line[4:i]), line[i+4:len(line)-1]
		r.kind = recIndex
		if head == "schema" {
			r.kind = recSchema
		}
	default:
		return bad("no record ends here")
	}
	r.off = end - 1 - int64(len(rest))
	limit := -1
	if r.kind == recIndex {
		// parseIndex reads them from the letters.
		r.letters, limit = rest, 0
	}
	vals, err := decodeVLQs(rest, r.off, limit)
	if err != nil {
		return nil, err
	}
	if r.kind != recSchema {
		parts := strings.Split(head, " ")
		if len(parts) != 3 {
			return bad("the line must hold a path, a version and a time")
		}
		if r.Version, err = strconv.ParseUint(parts[1], 10, 63); err != nil || r.Version == 0 || parts[1][0] == '0' || parts[1][0] == '+' {
			return bad("bad version %q", parts[1])
		}
		if r.Time, err = ParseTimestamp(parts[2]); err != nil {
			return bad("%v", err)
		}
		if r.kind == recIndex {
			if parts[0] != "index" {
				return bad("unknown line %q", parts[0])
			}
			r.Start, r.vals = start, vals
			return r, nil
		}
		r.Path = parts[0]
		switch r.Path[:min(1, len(r.Path))] {
		case "-":
			r.Op, r.Path = Removed, r.Path[1:]
		case "+":
			r.Op, r.Path = Restored, r.Path[1:]
		}
	}
	if len(vals) == 0 || vals[0] > uint64(start-floor) {
		return bad("the body length is missing or too long")
	}
	r.Start, r.vals = start-int64(vals[0]), vals[1:]
	return r, nil
}

// splitItem splits an item's path into its list and number.
func splitItem(path string) (list string, m uint64, ok bool) {
	i := strings.LastIndexByte(path, '.')
	if i <= 0 {
		return "", 0, false
	}
	if m, ok = itemNumber(path[i+1:]); !ok {
		return "", 0, false
	}
	return path[:i], m, true
}

// itemNumber parses one segment of a path as an item number.
func itemNumber(seg string) (uint64, bool) {
	if !isIndex(seg) {
		return 0, false
	}
	m, err := strconv.ParseUint(seg, 10, 63)
	return m, err == nil
}

// isIndex reports whether s is an item number: decimal, no leading zero.
func isIndex(s string) bool {
	if s == "" || len(s) > 18 || s[0] == '0' && len(s) > 1 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// layout finds an append's leaves in its body. s is the schema in force there.
func (r *record) layout(s *Schema) error {
	var ok bool
	if r.list, r.m, ok = splitItem(r.Path); !ok {
		return formatErr(r.Footer, "%q is not an item's path", r.Path)
	}
	lf := s.Field(r.list)
	if lf == nil || lf.Kind != KindList || strings.ContainsAny(r.list, "*-") {
		return formatErr(r.Footer, "%s is not a list", r.list)
	}
	r.item = lf.Item
	if r.Op != Added {
		if r.Start != r.Footer || len(r.vals) > 0 {
			return formatErr(r.Footer, "a removal has no body")
		}
		return nil
	}
	pos, off := 0, int64(0)
	next := func() uint64 {
		pos++
		if pos > len(r.vals) {
			return 0
		}
		return r.vals[pos-1]
	}
	leaf := func(f *Field, rel string) {
		n, present := next(), true
		if f.Optional || f.HasDefault {
			if present = n > 0; present {
				n--
			}
		}
		p := leafPos{field: f, rel: rel, present: present, n: int64(n)}
		if present && n < 1<<48 {
			open, close := frame(f, len(rel))
			p.off = off + open
			off += open + p.n + close
		} else if present {
			off = -1 << 62
		}
		r.leaves = append(r.leaves, p)
	}
	var walk func(t *Type, prefix string)
	walk = func(t *Type, prefix string) {
		for _, f := range t.Fields {
			rel := prefix + f.Name
			switch {
			case f.IsLeaf():
				leaf(f, rel)
			case f.Kind == KindObject:
				if f.Optional && next() == 0 {
					r.gone = append(r.gone, rel+".")
					continue
				}
				walk(f.Type, rel+".")
			}
		}
	}
	if r.item.Kind == KindObject {
		walk(r.item.Type, "")
	} else {
		leaf(r.item, r.item.Name)
	}
	if pos != len(r.vals) {
		return formatErr(r.off, "%d lengths, the item has %d", len(r.vals), pos)
	}
	if off != r.Footer-r.Start {
		return formatErr(r.off, "the lengths give a body of %d bytes, not %d", off, r.Footer-r.Start)
	}
	return nil
}

// frame returns how many bytes surround a value: "rel: " and LF, or a text's
// "--[ rel ]--" lines.
func frame(f *Field, rel int) (open, close int64) {
	if f.Kind == KindText {
		return int64(rel) + 9, int64(rel) + 11
	}
	return int64(rel) + 2, 1
}

// appendLeaf appends a framed value to a body.
func appendLeaf(b []byte, f *Field, rel string, val []byte) []byte {
	if f.Kind == KindText {
		b = append(append(append(b, "--[ "...), rel...), " ]--\n"...)
		b = append(b, val...)
		return append(append(append(b, "\n--[ /"...), rel...), " ]--\n"...)
	}
	b = append(append(append(b, rel...), ": "...), val...)
	return append(b, '\n')
}

// checkBody checks the framing around every value.
func (r *record) checkBody(body []byte) error {
	var want []byte
	for _, p := range r.leaves {
		if !p.present {
			continue
		}
		open, close := frame(p.field, len(p.rel))
		want = appendLeaf(want[:0], p.field, p.rel, nil)
		at := p.off - open
		if !bytes.Equal(body[at:p.off], want[:open]) {
			return formatErr(r.Start+at, "body: expected %s", strings.TrimSpace(string(want[:open])))
		}
		if at = p.off + p.n; !bytes.Equal(body[at:at+close], want[open:]) {
			return formatErr(r.Start+at, "body: expected the end of %s", p.rel)
		}
	}
	return nil
}

// isLineStart reports whether a line starts like a record's line.
func isLineStart(l []byte) bool {
	return len(l) >= 4 && l[2] == '[' && l[3] == ' ' && (l[0] == '=' && (l[1] == '=' || l[1] == '&') || l[0] == '#' && l[1] == '#')
}
