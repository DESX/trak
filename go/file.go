package trak

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// firstRecord is where the first record, a schema, starts.
const firstRecord = int64(len(Magic))

// File reads a trak file, at any moment of its history. It is safe for use by
// many goroutines at once.
type File struct {
	r      io.ReaderAt
	fh     *os.File // if Open opened it
	writer bool     // a Writer feeds it, so it never has to look for new appends

	mu      sync.Mutex // guards the fields below, and every state's contents
	st      *state
	schemas []schemaAt
	seen    int64         // the size advance last looked at
	wake    chan struct{} // closed when the version changes
	closed  bool

	refreshing sync.Mutex

	// newest is the last index line read or written. Lookups go to it all the
	// time, since it holds the root, so it stays out of the cache.
	newest atomic.Pointer[index]

	cacheMu  sync.Mutex
	records  cache[int64, *record]
	indexes  cache[int64, *index]
	heads    cache[int64, *index] // index lines without their nodes, for walking over them
	nodes    cache[nref, *inode]  // nodes read from cached lines, which keep only their letters
	segments cache[int64, []Append]
}

// schemaAt is a schema and the record that holds it.
type schemaAt struct {
	start, end int64
	s          *Schema
}

// state is the newest index and everything after it. Views of any moment read
// through it. It only ever grows; a new index line starts a new state, and views
// made before keep the old one.
type state struct {
	tree    *index // nil before the first index line
	size    int64  // the end of the last record
	recent  []Append
	tail    map[string]*tailList
	removed map[string]*removals // per list, kept between lookups
	before  map[string][]uint64  // per list, the items removed in the index
	open    bool                 // the last append is in a group that goes on
}

// tailList is what happened to one list after the index.
type tailList struct {
	base  uint64 // its count in the index
	ends  []int64
	marks []mark
}

type removals struct {
	n     int      // how many marks went into it
	items []uint64 // sorted
}

func newState(tree *index, size int64) *state {
	return &state{tree: tree, size: size, tail: map[string]*tailList{}, removed: map[string]*removals{}, before: map[string][]uint64{}}
}

// fork returns a copy to append to, leaving st as it is.
func (st *state) fork() *state {
	c := newState(st.tree, st.size)
	c.recent = slices.Clip(st.recent)
	for k, t := range st.tail {
		ct := *t
		ct.ends, ct.marks = slices.Clip(t.ends), slices.Clip(t.marks)
		c.tail[k] = &ct
	}
	maps.Copy(c.removed, st.removed)
	maps.Copy(c.before, st.before)
	c.open = st.open
	return c
}

func (st *state) version() uint64 {
	if n := len(st.recent); n > 0 {
		return st.recent[n-1].Version
	}
	if st.tree != nil {
		return st.tree.Version
	}
	return 0
}

func (st *state) ms() int64 {
	if n := len(st.recent); n > 0 {
		return st.recent[n-1].Time.UnixMilli()
	}
	if st.tree != nil {
		return st.tree.Time.UnixMilli()
	}
	return 0
}

// Open opens a trak file for reading. Another process may be writing to it.
func Open(name string) (*File, error) {
	fh, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	size, err := fh.Seek(0, io.SeekEnd)
	if err != nil {
		fh.Close()
		return nil, err
	}
	f, err := NewFile(fh, size)
	if err != nil {
		fh.Close()
		return nil, err
	}
	f.fh = fh
	return f, nil
}

func newFile(r io.ReaderAt) *File {
	return &File{r: r, wake: make(chan struct{}),
		records: newCache[int64, *record](1<<14, nil),
		// A parsed index line takes about five times its length in memory, and
		// in a file of many lists a line can be hundreds of KB.
		indexes:  newCache[int64](32<<20, func(x *index) int { return int(x.End - x.Start) }),
		heads:    newCache[int64, *index](1<<14, nil),
		nodes:    newCache[nref, *inode](1<<14, nil),
		segments: newCache[int64](1<<16, func(run []Append) int { return len(run) })}
}

// NewFile reads a trak file of the given size from r.
func NewFile(r io.ReaderAt, size int64) (*File, error) {
	f := newFile(r)
	if err := f.checkMagic(size); err != nil {
		return nil, err
	}
	if err := f.advance(size); err != nil {
		return nil, err
	}
	if f.st == nil {
		return nil, formatErr(firstRecord, "the file has no schema")
	}
	return f, nil
}

func (f *File) checkMagic(size int64) error {
	head, err := f.read(0, min(size, 64))
	if err != nil {
		return err
	}
	nl := bytes.IndexByte(head, '\n')
	if nl < 0 || !bytes.HasPrefix(head, []byte("trak ")) {
		return formatErr(0, "not a trak file")
	}
	ver := string(head[5:nl])
	major, minor, ok := strings.Cut(ver, ".")
	if _, err := strconv.ParseUint(minor, 10, 32); !ok || err != nil {
		return formatErr(5, "bad version %q", ver)
	}
	if major != "2" || int64(nl+1) != firstRecord {
		return &UnsupportedVersionError{Version: ver}
	}
	return nil
}

// Close closes the file, if Open opened it.
func (f *File) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return ErrClosed
	}
	f.closed = true
	close(f.wake)
	if f.fh != nil {
		return f.fh.Close()
	}
	return nil
}

// Schema returns the file's newest schema.
func (f *File) Schema() *Schema {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.schemas[len(f.schemas)-1].s
}

// Version returns the latest version: the number of appends.
func (f *File) Version() uint64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.st.version()
}

// Size returns the end of the last record. Bytes after it are a torn append.
func (f *File) Size() int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.st.size
}

func (f *File) read(off, n int64) ([]byte, error) {
	b := make([]byte, n)
	if err := f.readInto(b, off); err != nil {
		return nil, err
	}
	return b, nil
}

func (f *File) readInto(b []byte, off int64) error {
	n, err := f.r.ReadAt(b, off)
	if n == len(b) {
		return nil
	}
	if err == nil || err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	return err
}

// Records.

// rawRecord reads and parses the line ending at end.
func (f *File) rawRecord(end int64) (*record, error) { return f.lineAt(end, 1<<10) }

// lineAt is rawRecord with a guess of how long the line is.
func (f *File) lineAt(end, guess int64) (*record, error) {
	if end <= firstRecord {
		return nil, formatErr(end, "no record ends here")
	}
	for n := guess; ; n *= 8 {
		lo := max(end-n, firstRecord)
		data, err := f.read(lo, end-lo)
		if err != nil {
			return nil, err
		}
		if data[len(data)-1] != '\n' {
			return nil, formatErr(end, "no record ends here")
		}
		if r, whole, err := lastLine(data, lo, end); whole {
			return r, err
		}
		if n > 256<<20 {
			return nil, formatErr(end, "the line is too long")
		}
	}
}

// lastLine parses the line that ends b, the bytes of the file from lo to end. It
// reports false if b doesn't hold the whole line.
func lastLine(b []byte, lo, end int64) (r *record, whole bool, err error) {
	if len(b) == 0 {
		return nil, false, nil
	}
	if b[len(b)-1] != '\n' {
		return nil, true, formatErr(end, "no record ends here")
	}
	i := bytes.LastIndexByte(b[:len(b)-1], '\n')
	if i < 0 && lo != firstRecord {
		return nil, false, nil
	}
	r, err = parseLine(b[i+1:], end, firstRecord)
	return r, true, err
}

// window reads lines from the end of the file back in large pieces, for walking
// over many records.
type window struct {
	f    *File
	lo   int64
	b    []byte
	size int64 // how much to read next, if less than windowSize; it grows
}

const windowSize = 256 << 10

// rawRecord is File.rawRecord through the window. It reads a new window when the
// line isn't in this one, and the line alone when it is longer than a window.
func (w *window) rawRecord(end int64) (*record, error) {
	if r, whole, err := w.line(end); whole {
		return r, err
	}
	for n := int64(0); end > firstRecord && n < windowSize; {
		if n = windowSize; w.size > 0 && w.size < n {
			n = w.size
			w.size *= 8
		}
		lo := max(end-n, firstRecord)
		b, err := w.f.read(lo, end-lo)
		if err != nil {
			return nil, err
		}
		w.lo, w.b = lo, b
		if r, whole, err := w.line(end); whole {
			return r, err
		}
	}
	return w.f.rawRecord(end)
}

// line parses the line ending at end if the window holds all of it.
func (w *window) line(end int64) (*record, bool, error) {
	n := end - w.lo
	if n <= 0 || n > int64(len(w.b)) {
		return nil, false, nil
	}
	return lastLine(w.b[:n], w.lo, end)
}

// record returns the append ending at end, with its leaves laid out.
func (f *File) record(end int64) (*record, error) {
	if r, ok := lookup(f, &f.records, end); ok {
		return r, nil
	}
	r, err := f.rawRecord(end)
	if err != nil {
		return nil, err
	}
	if r.kind != recAppend {
		return nil, formatErr(end, "no append ends here")
	}
	if err := r.layout(f.schemaFor(r.Start)); err != nil {
		return nil, err
	}
	keep(f, &f.records, end, r)
	return r, nil
}

func (f *File) index(end int64) (*index, error) {
	if x := f.newest.Load(); x != nil && x.End == end {
		return x, nil
	}
	if x, ok := lookup(f, &f.indexes, end); ok {
		return x, nil
	}
	r, err := f.lineAt(end, 16<<10) // most index lines are 8 to 11 KB
	if err != nil {
		return nil, err
	}
	if r.kind != recIndex {
		return nil, formatErr(end, "no index line ends here")
	}
	x, err := parseIndex(r, firstRecord, false)
	if err != nil {
		return nil, err
	}
	keep(f, &f.indexes, end, x)
	return x, nil
}

// head returns the index line ending at end with no more than its header:
// version, time and links, which is all a walk over the lines looks at. Its
// nodes are nil unless the whole line was at hand.
func (f *File) head(end int64) (*index, error) {
	if x := f.newest.Load(); x != nil && x.End == end {
		return x, nil
	}
	if x, ok := lookup(f, &f.indexes, end); ok {
		return x, nil
	}
	if x, ok := lookup(f, &f.heads, end); ok {
		return x, nil
	}
	r, err := f.lineAt(end, 16<<10)
	if err != nil {
		return nil, err
	}
	if r.kind != recIndex {
		return nil, formatErr(end, "no index line ends here")
	}
	x, err := parseIndex(r, firstRecord, true)
	if err != nil {
		return nil, err
	}
	keep(f, &f.heads, end, x)
	return x, nil
}

// body reads an append's body and checks its framing.
func (f *File) body(r *record) ([]byte, error) {
	b, err := f.read(r.Start, r.Footer-r.Start)
	if err != nil {
		return nil, err
	}
	return b, r.checkBody(b)
}

// Schemas.

// loadSchemas reads the chain of schemas up to the one whose line ends at end.
// Callers hold mu.
func (f *File) loadSchemas(end int64) error {
	var chain []*record
	known := int64(0)
	if n := len(f.schemas); n > 0 {
		known = f.schemas[n-1].end
	}
	for end > known {
		r, err := f.rawRecord(end)
		if err != nil {
			return err
		}
		if r.kind != recSchema || len(r.vals) != 1 || (r.vals[0] == 0) != (r.Start == firstRecord) || r.vals[0] > uint64(r.Start-firstRecord) {
			return formatErr(end, "expected a schema line here")
		}
		chain = append(chain, r)
		if r.vals[0] == 0 {
			end = 0
		} else {
			end = r.Start - int64(r.vals[0]-1)
		}
	}
	if end != known {
		return formatErr(end, "the schemas don't follow each other")
	}
	for i := len(chain) - 1; i >= 0; i-- {
		r := chain[i]
		text, err := f.read(r.Start, r.Footer-r.Start)
		if err != nil {
			return err
		}
		if len(text) == 0 || text[len(text)-1] != '\n' {
			return formatErr(r.Footer, "the schema text must end with LF")
		}
		s, err := ParseSchema(string(text))
		if err != nil {
			return err
		}
		if n := len(f.schemas); n > 0 {
			if err := s.extend(f.schemas[n-1].s); err != nil {
				return err
			}
		}
		f.schemas = append(f.schemas[:len(f.schemas):len(f.schemas)], schemaAt{r.Start, r.End, s})
	}
	return nil
}

// schemaFor returns the schema in force at pos.
func (f *File) schemaFor(pos int64) *Schema {
	f.mu.Lock()
	all := f.schemas
	f.mu.Unlock()
	return schemaIn(all, pos).s
}

func schemaIn(all []schemaAt, pos int64) schemaAt {
	i := len(all) - 1
	for i > 0 && all[i].end > pos {
		i--
	}
	return all[i]
}

// current and schemaEnd are for callers that hold mu.
func (f *File) current() *Type            { return f.schemas[len(f.schemas)-1].s.Root }
func (f *File) schemaEnd(pos int64) int64 { return schemaIn(f.schemas, pos).end }

// Finding the end (SPEC §7).

// advance finds the last valid record at or before size and moves the state up to
// it. It leaves the state alone if there is nothing new.
func (f *File) advance(size int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen = size
	floor := firstRecord
	if f.st != nil {
		floor = f.st.size
	}
	dead := map[int64]bool{}
	chunk := int64(64 << 10)
	var firstErr error
	for end := size; end > floor; {
		lo := max(end-chunk, floor)
		data, err := f.read(lo, end-lo)
		if err != nil {
			return err
		}
		// Try each line that ends in this chunk, last first.
		e := len(data)
		if data[e-1] != '\n' {
			e = bytes.LastIndexByte(data, '\n') + 1
		}
		for e > 0 {
			s := bytes.LastIndexByte(data[:e-1], '\n') + 1
			if s == 0 && lo > floor {
				break // the line may start before this chunk
			}
			if isLineStart(data[s:e]) && !dead[lo+int64(e)] {
				if err = f.moveTo(lo+int64(e), lo, data, dead); err == nil {
					return nil
				}
				if firstErr == nil {
					firstErr = err
				}
			}
			e = s
		}
		if e == len(data) && lo > floor {
			chunk *= 4 // one line fills the chunk
			continue
		}
		end = lo + int64(e)
	}
	if f.st == nil && firstErr != nil {
		return firstErr
	}
	return nil
}

// moveTo makes the record ending at end the last one, if it follows properly from
// the state, or from an index line or the first schema. data is what was already read, from lo
// on. Callers hold mu.
//
// When it fails, it adds to dead the ends of the records that can't be the last one
// for the same reason: those that chain back to what is wrong. Without that, looking
// for the end behind a damaged record would walk back to it from every record after.
func (f *File) moveTo(end, lo int64, data []byte, dead map[int64]bool) (err error) {
	floor := firstRecord
	if f.st != nil {
		floor = f.st.size
	}
	schemas := f.schemas
	var recs []*record
	bad := 0 // on failure, how many of recs, from the last back, are dead
	defer func() {
		if err != nil {
			f.schemas = schemas
			dead[end] = true
			for _, r := range recs[:bad] {
				dead[r.End] = true
			}
		}
	}()
	var tree *index
	// Most ends that are none show it in the first record or two, so start small.
	win := &window{f: f, lo: lo, b: data, size: 4 << 10}
	for e := end; e > floor && tree == nil; {
		if dead[e] {
			return formatErr(e, "the record that ends here doesn't follow from the start")
		}
		r, err := win.rawRecord(e)
		if err != nil {
			dead[e] = true
			return err
		}
		if r.kind == recIndex {
			if tree, err = parseIndex(r, firstRecord, false); err != nil {
				return err
			}
			break
		}
		if r.Start < floor {
			return formatErr(r.Footer, "the record starts inside the one before it")
		}
		if len(recs) == 0 && r.More {
			return formatErr(r.Footer, "the group of appends isn't finished")
		}
		recs = append(recs, r)
		bad = len(recs)
		e = r.Start
	}
	var st *state
	switch {
	case tree != nil:
		if err := f.checkBefore(tree); err != nil {
			return err
		}
		if err := f.loadSchemas(tree.schema); err != nil {
			return err
		}
		f.newest.Store(tree)
		st = newState(tree, tree.End)
	case f.st == nil:
		if recs[len(recs)-1].kind != recSchema {
			return formatErr(firstRecord, "the file must start with its schema")
		}
		st = newState(nil, firstRecord)
	default:
		st = f.st.fork() // so that f.st stays whole if a record fails
	}
	for i := len(recs) - 1; i >= 0; i-- {
		if err := f.apply(st, recs[i]); err != nil {
			bad = i + 1
			return err
		}
	}
	bad = 0
	if len(recs) > 0 && recs[0].kind == recAppend {
		if _, err := f.body(recs[0]); err != nil {
			return err
		}
	}
	f.st = st
	return nil
}

// checkBefore checks that an index line follows the append it names.
func (f *File) checkBefore(x *index) error {
	for e := x.Start; ; {
		r, err := f.rawRecord(e)
		if err != nil {
			return err
		}
		if r.kind == recSchema {
			e = r.Start
			continue
		}
		if r.kind != recAppend || r.More || r.Version != x.Version || !r.Time.Equal(x.Time) {
			return formatErr(x.Start, "the index line doesn't follow version %d", x.Version)
		}
		return nil
	}
}

// apply adds one record to the state. Callers hold mu.
func (f *File) apply(st *state, r *record) error {
	if r.Start != st.size {
		return formatErr(r.Start, "a gap before this record")
	}
	if r.kind == recSchema {
		if st.open {
			return formatErr(r.Start, "a schema inside a group of appends")
		}
		if err := f.loadSchemas(r.End); err != nil {
			return err
		}
		st.size = r.End
		return nil
	}
	if r.Version != st.version()+1 {
		return formatErr(r.Footer, "version %d follows version %d", r.Version, st.version())
	}
	if r.Time.UnixMilli() < st.ms() && st.version() > 0 {
		return formatErr(r.Footer, "its time is before the last append's")
	}
	if r.item == nil {
		if err := r.layout(schemaIn(f.schemas, r.Start).s); err != nil {
			return err
		}
	}
	tl, err := f.tailOf(st, r.list)
	if err != nil {
		return formatErr(r.Footer, "%v", err)
	}
	count := tl.base + uint64(len(tl.ends))
	if r.Op == Added {
		if r.m != count {
			return formatErr(r.Footer, "the next item of %s is %d, not %d", r.list, count, r.m)
		}
		tl.ends = append(tl.ends, r.End)
	} else {
		if r.m >= count {
			return formatErr(r.Footer, "%s has no item %d", r.list, r.m)
		}
		gone, err := f.isRemoved(st, r.list, tl, r.m)
		if err != nil {
			return err
		}
		if gone == (r.Op == Removed) {
			return formatErr(r.Footer, "%s was already %s", r.Path, r.Op)
		}
		tl.marks = append(tl.marks, mark{r.m, r.End})
	}
	st.tail[r.list] = tl
	st.recent = append(st.recent, r.Append)
	st.size = r.End
	st.open = r.More
	keep(f, &f.records, r.End, r)
	return nil
}

// tailOf returns the list's tail, or a new one if the list exists.
func (f *File) tailOf(st *state, list string) (*tailList, error) {
	if tl := st.tail[list]; tl != nil {
		return tl, nil
	}
	e, err := f.findList(st, list)
	if err != nil {
		return nil, err
	}
	return &tailList{base: e.count}, nil
}

// findList returns a list's entry in the index, checking that every item on the
// way to it exists.
func (f *File) findList(st *state, list string) (slotEnt, error) {
	typ, node := f.current(), nref{}
	if st.tree != nil {
		node = st.tree.root()
	}
	segs := segments(list)
	for at := 0; ; {
		slot, n := nextList(typ, segs[at:])
		if slot < 0 {
			return slotEnt{}, notFound("%s is not a list", list)
		}
		at += n
		e, err := f.slotAt(node, slot)
		if err != nil || at == len(segs) {
			return e, err
		}
		path := strings.Join(segs[:at], ".")
		m, ok := itemNumber(segs[at])
		if !ok {
			return e, notFound("%s needs an item number, not %q", path, segs[at])
		}
		node = nref{}
		if m < e.count {
			it, err := f.indexItem(e, m)
			if err != nil {
				return e, err
			}
			node = it.node
		} else if tl := st.tail[path]; tl == nil || m >= tl.base+uint64(len(tl.ends)) {
			return e, notFound("%s has no item %d", path, m)
		}
		if typ = typ.lists[slot].Field.Type; typ == nil {
			return e, notFound("%s holds values, not objects", path)
		}
		at++
	}
}

// nextList finds the list that the first segments of a path name, in an object
// of type typ. It returns the list's slot and how many segments name it, or a
// slot of -1 if none do.
func nextList(typ *Type, segs []string) (slot, n int) {
	rel := ""
	for i, seg := range segs {
		rel += seg
		if slot := typ.slot(rel); slot >= 0 {
			return slot, i + 1
		}
		rel += "."
	}
	return -1, len(segs)
}

// isRemoved reports whether item m of a list is removed now. Callers hold mu.
func (f *File) isRemoved(st *state, list string, tl *tailList, m uint64) (bool, error) {
	before, ok := st.before[list]
	if !ok {
		e, err := f.findList(st, list)
		if err != nil {
			return false, err
		}
		if before, err = f.removedItems(st, list, e.marks, nil, st.size); err != nil {
			return false, err
		}
		st.before[list] = before
	}
	gone := contains(before, m)
	for _, k := range tl.marks {
		if k.m == m {
			gone = !gone
		}
	}
	return gone, nil
}

// removedItems returns the numbers of the items removed as of pos, sorted.
// Callers hold mu.
func (f *File) removedItems(st *state, list string, indexed nref, tail []mark, pos int64) ([]uint64, error) {
	if indexed.none() && len(tail) == 0 {
		return nil, nil
	}
	all, err := f.allMarks(indexed)
	if err != nil {
		return nil, err
	}
	all = append(all, tail...)
	for len(all) > 0 && all[len(all)-1].end > pos {
		all = all[:len(all)-1]
	}
	if c := st.removed[list]; c != nil && c.n == len(all) {
		return c.items, nil
	}
	odd := map[uint64]bool{}
	for _, k := range all {
		if odd[k.m] {
			delete(odd, k.m)
		} else {
			odd[k.m] = true
		}
	}
	items := sortedKeys(odd)
	st.removed[list] = &removals{len(all), items}
	return items, nil
}

// Moments.

// segment returns the appends between the index line before x and x.
func (f *File) segment(x *index) ([]Append, error) {
	if s, ok := lookup(f, &f.segments, x.End); ok {
		return s, nil
	}
	floor := max(x.prev, firstRecord)
	var out []Append
	win := &window{f: f}
	for e := x.Start; e > floor; {
		r, err := win.rawRecord(e)
		if err != nil {
			return nil, err
		}
		if r.kind == recIndex {
			return nil, formatErr(x.Start, "the index line skips one before it")
		}
		if r.kind == recAppend {
			out = append(out, r.Append)
		}
		e = r.Start
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	if len(out) == 0 || out[len(out)-1].Version != x.Version {
		return nil, formatErr(x.Start, "the index line doesn't follow version %d", x.Version)
	}
	for i, a := range out { // callers find a version by its place
		if a.Version != out[0].Version+uint64(i) {
			return nil, formatErr(a.Footer, "version %d is out of order", a.Version)
		}
	}
	keep(f, &f.segments, x.End, out)
	return out, nil
}

// firstIndex returns the earliest index line that ok holds for. It must hold for
// x, and for every line after one it holds for. An error from ok stops the walk.
func (f *File) firstIndex(x *index, ok func(*index) (bool, error)) (*index, error) {
	for x.prev != 0 {
		p, err := f.head(x.prev)
		if err != nil {
			return nil, err
		}
		holds, err := ok(p)
		if err != nil {
			return nil, err
		}
		if !holds {
			return x, nil
		}
		x = p
		for x.jump != 0 {
			if p, err = f.head(x.jump); err != nil {
				return nil, err
			}
			holds, err := ok(p)
			if err != nil {
				return nil, err
			}
			if !holds {
				break
			}
			x = p
		}
	}
	return x, nil
}

// now returns the state with a copy of its recent appends' header.
func (f *File) now() (*state, []Append) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.st, f.st.recent
}

// around returns a run of appends in file order that holds version v.
func (f *File) around(v uint64) ([]Append, error) {
	st, recent := f.now()
	if n := len(recent); n > 0 && v >= recent[0].Version && v <= recent[n-1].Version {
		return recent, nil
	}
	if v == 0 || st.tree == nil || v > st.tree.Version {
		return nil, notFound("version %d", v)
	}
	x, err := f.firstIndex(st.tree, func(x *index) (bool, error) { return x.Version >= v, nil })
	if err != nil {
		return nil, err
	}
	seg, err := f.segment(x)
	if err == nil && v < seg[0].Version {
		err = formatErr(x.Start, "version %d is missing", v)
	}
	return seg, err
}

// Record describes the append that made a version.
func (f *File) Record(version uint64) (Append, error) {
	run, err := f.around(version)
	if err != nil {
		return Append{}, err
	}
	return run[version-run[0].Version], nil
}

// versionAsOf returns the last version written at or before t.
func (f *File) versionAsOf(t time.Time) (uint64, error) {
	st, run := f.now()
	ms := t.UnixMilli()
	after := func(a Append) bool { return a.Time.UnixMilli() > ms }
	if len(run) == 0 || after(run[0]) {
		if st.tree == nil {
			return 0, nil
		}
		if st.tree.Time.UnixMilli() <= ms {
			return st.tree.Version, nil
		}
		x, err := f.firstIndex(st.tree, func(x *index) (bool, error) { return x.Time.UnixMilli() > ms, nil })
		if err != nil {
			return 0, err
		}
		if run, err = f.segment(x); err != nil {
			return 0, err
		}
	}
	lo, hi := 0, len(run)
	for lo < hi {
		if mid := (lo + hi) / 2; after(run[mid]) {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	return run[0].Version + uint64(lo) - 1, nil
}

// cache keeps recently used values, in two generations. A generation holds up
// to max entries, or with weigh, up to max in weight.
type cache[K comparable, V any] struct {
	max      int
	weigh    func(V) int
	used     int
	cur, old map[K]V
}

func newCache[K comparable, V any](max int, weigh func(V) int) cache[K, V] {
	return cache[K, V]{max: max, weigh: weigh, cur: map[K]V{}}
}

func lookup[K comparable, V any](f *File, c *cache[K, V], key K) (V, bool) {
	f.cacheMu.Lock()
	defer f.cacheMu.Unlock()
	v, ok := c.cur[key]
	if !ok {
		if v, ok = c.old[key]; ok {
			c.put(key, v)
		}
	}
	return v, ok
}

func keep[K comparable, V any](f *File, c *cache[K, V], key K, v V) {
	f.cacheMu.Lock()
	defer f.cacheMu.Unlock()
	c.put(key, v)
}

func (c *cache[K, V]) put(key K, v V) {
	w := 1
	if c.weigh != nil {
		w = c.weigh(v)
	}
	if c.used+w > c.max && len(c.cur) > 0 {
		c.old, c.cur, c.used = c.cur, make(map[K]V, len(c.cur)), 0
	}
	c.used += w
	c.cur[key] = v
}

func notFound(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrNotFound, fmt.Sprintf(format, args...))
}

func contains(sorted []uint64, m uint64) bool {
	i := rank(sorted, m)
	return i < len(sorted) && sorted[i] == m
}

// rank returns how many of sorted are below m.
func rank(sorted []uint64, m uint64) int {
	lo, hi := 0, len(sorted)
	for lo < hi {
		if mid := (lo + hi) / 2; sorted[mid] < m {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return lo
}

func appendUint(b []byte, v uint64) []byte { return strconv.AppendUint(b, v, 10) }

// Damage returns what is wrong if the file is damaged before its end, so that this
// File shows less than the file holds: whole records follow the last one it could
// read. It is nil for a whole file, and for a torn append at the end, which a crash
// leaves and which loses nothing that was finished. A writer refuses a damaged file.
// It is about the file as Open or the last Refresh saw it.
func (f *File) Damage() error {
	if f.writer {
		return nil
	}
	err := f.damage()
	if errors.Is(err, io.ErrUnexpectedEOF) {
		return nil // a writer cut it off since, so it was torn
	}
	return err
}

// damage tells a damaged file from one with a torn append at the end, and returns
// what is wrong with a damaged one.
//
// A crash leaves the first part of a write: whole records, which are all valid, then
// part of one. So the file is damaged if a whole record comes after bytes that are
// none. A torn append's own text may hold lines that look like records, though: an
// append or index line counts if its version is later than any before it, which copied
// from this file it isn't. A schema's line counts whatever it links to, since that may
// be the damaged one, unless it is a file's first. So does what is left of a damaged
// line, since that line may have ended a group, which without it looks unfinished.
// When in doubt the file is damaged, since cutting can't be undone.
//
// It looks at what the last advance saw.
func (f *File) damage() error { return f.damageIn(1 << 20) }

// damageIn is damage, reading the tail in pieces of the given size: what it holds
// at once is a piece, or the longest line, not the tail, which in a file damaged
// near its start is nearly all of it.
func (f *File) damageIn(piece int) error {
	f.mu.Lock() // a Refresh must not move the state meanwhile
	defer f.mu.Unlock()
	from := f.st.size
	if f.seen <= from {
		return nil
	}
	tail := &lines{f: f, pos: from, start: from, end: f.seen, piece: piece}
	// Follow the records that chain on from the last valid one. Lines of a group
	// that go on are passed over: if the group never ends, it is torn, and cut
	// off whole; if a line ends it, that line is what is wrong.
	next, version := from, f.st.version()
	long, head := false, false // in a line held in part; its start is like a record's
	for {
		line, start, part, err := tail.next()
		if err != nil {
			return err
		}
		if line == nil {
			return nil
		}
		if part {
			// What is left of a record may be in it: the rest of the line is not.
			if hasRemains(line, version) {
				return formatErr(next, "the file is damaged here: a record follows at byte %d", start)
			}
			if !long {
				long, head = true, isLineStart(line[max(recordIn(line), 0):])
			}
			continue
		}
		n := len(line)
		end := start + int64(n)
		if long {
			// The rest of a line too long for a record. The file may end in it: then
			// it ends in a whole line, and isn't torn.
			if line[n-1] == '\n' && end == f.seen && head {
				return formatErr(next, "the file is damaged here: the last line, which ends whole, is %d bytes long", end-next)
			}
			long = false
		} else if line[n-1] == '\n' {
			// A record can also stand behind other bytes on its line: one without a
			// body, when the LF before it is damaged.
			i := max(recordIn(line), 0)
			r, err := parseLine(line[i:], end, firstRecord)
			switch {
			case err != nil:
				if end == f.seen && isLineStart(line[i:]) {
					return err // the file ends in a whole line, so it isn't torn
				}
			case i == 0 && r.Start == next && r.More && r.Version == version+1:
				next, version = r.End, r.Version
				continue
			case i == 0 && r.Start == next:
				if err := f.moveTo(r.End, 0, nil, map[int64]bool{}); err != nil {
					return err
				}
				next, version = r.End, f.st.version()
				continue
			case end == f.seen, r.kind == recSchema && !(len(r.vals) == 1 && r.vals[0] == 0):
				return formatErr(next, "the file is damaged here: a whole record follows at byte %d", r.Footer)
			}
		}
		if hasRemains(line, version) {
			return formatErr(next, "the file is damaged here: a record follows at byte %d", start)
		}
	}
}

// lines reads bytes of the file from start to end a line at a time, in pieces, into
// one buffer. A line longer than maxLine is held in part: before all but its last
// maxLine/2 bytes are let go, next returns what it holds so far, as part of a line,
// for a look at it. A record's own line is never that long, so one that is in it,
// whole or what is left of one, is seen whole in one part or the next.
type lines struct {
	f        *File
	pos, end int64  // the next piece starts at pos
	mem      []byte // the buffer
	buf      []byte // read and not yet returned, from start; in mem
	start    int64
	piece    int
	shown    bool // the part held now was returned
}

const maxLine = 8 << 20

// next returns the next line and where it starts, and whether it is only the first
// part of a line: the last one may lack its LF. It returns nil after the last. The
// line is good until the next call.
func (t *lines) next() ([]byte, int64, bool, error) {
	for {
		i := bytes.IndexByte(t.buf, '\n')
		if i < 0 && t.pos < t.end {
			if len(t.buf) > maxLine {
				if !t.shown {
					t.shown = true
					return t.buf, t.start, true, nil
				}
				t.shown = false
				cut := len(t.buf) - maxLine/2
				t.buf, t.start = t.buf[cut:], t.start+int64(cut)
			}
			n := int(min(int64(t.piece), t.end-t.pos))
			if cap(t.mem) < len(t.buf)+n {
				t.mem = make([]byte, 0, max(2*cap(t.mem), len(t.buf)+n, 1<<16))
			}
			m := copy(t.mem[:cap(t.mem)], t.buf)
			b := t.mem[:m+n]
			if err := t.f.readInto(b[m:], t.pos); err != nil {
				return nil, 0, false, err
			}
			t.buf, t.pos = b, t.pos+int64(n)
			continue
		}
		if i < 0 {
			i = len(t.buf) - 1 // the last line, which was not finished
		}
		if i < 0 {
			return nil, 0, false, nil
		}
		line, at := t.buf[:i+1], t.start
		t.buf, t.start, t.shown = t.buf[i+1:], t.start+int64(i+1), false
		return line, at, false, nil
	}
}

// hasRemains reports whether a line holds a record's line with a version after the
// given one, or what damage left of one: its version and time with a mark on either
// side, or its closing mark and letters. It may hold other bytes too, if the LF
// before or after the record's line is damaged. A line without LF, the last one of
// the file, may be the first part of a record's: that is torn.
func hasRemains(line []byte, version uint64) bool {
	whole := line[len(line)-1] == '\n'
	copied := false
	for z := 20; z < len(line); z++ {
		if line[z] != 'Z' || line[z-20] != ' ' || !validStampSyntax(string(line[z-19:z+1])) {
			continue
		}
		head, rest := line[:z-20], line[z+1:]
		v := bytes.LastIndexByte(head, ' ')
		if v < 0 {
			continue
		}
		p := bytes.LastIndexByte(head[:v], ' ') + 1
		if !bytes.HasSuffix(head[:p], []byte("[ ")) && !bytes.HasPrefix(rest, []byte(" ]")) {
			continue
		}
		n, err := strconv.ParseUint(string(head[v+1:]), 10, 63)
		if err != nil {
			continue
		}
		copied = true
		// An index line repeats the version before it.
		later := n > version || n == version && string(head[p:v]) == "index"
		if later && (whole || !startsMark(rest)) {
			return true
		}
	}
	if copied || !whole {
		return false
	}
	n := closingMark(line)
	return n >= 0 && isLetter(line[n+4]) && !bytes.HasSuffix(line[:n], []byte("[ schema"))
}

// startsMark reports whether b is the first part of what follows a line's time: the
// closing mark and letters.
func startsMark(b []byte) bool {
	for i, c := range b {
		if i < 4 && c != " ]=="[i] && c != " ]##"[i] || i >= 4 && !isLetter(c) {
			return false
		}
	}
	return true
}

// recordIn returns where a record's line starts in a line that ends like one, with
// its closing mark and letters: at the last opening mark before them. It returns -1
// if there is none.
func recordIn(line []byte) int {
	n := closingMark(line)
	if n < 0 {
		return -1
	}
	head := line[:n]
	return max(bytes.LastIndex(head, []byte("==[ ")), bytes.LastIndex(head, []byte("=&[ ")), bytes.LastIndex(head, []byte("##[ ")))
}

// closingMark returns where the " ]==" or " ]##" is that ends a line but for its
// letters, or -1.
func closingMark(line []byte) int {
	n := len(line)
	if n > 0 && line[n-1] == '\n' {
		n--
	}
	for n > 0 && isLetter(line[n-1]) {
		n--
	}
	if h := line[:n]; bytes.HasSuffix(h, []byte(" ]==")) || bytes.HasSuffix(h, []byte(" ]##")) {
		return n - 4
	}
	return -1
}

func isLetter(c byte) bool { return c|0x20 >= 'a' && c|0x20 <= 'z' }
