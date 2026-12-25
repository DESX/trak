package trak

import (
	"fmt"
	"io"
	"math"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Options configure a Writer.
type Options struct {
	Now  func() time.Time // the clock; time.Now if nil
	Sync bool             // fsync every append, and the directory on create
}

// A new index line is due after this many appends or bytes since the last one.
// An index line rewrites the nodes of every list changed since the one before,
// so with many lists a short stretch makes it as large as the appends it covers
// (docs/DECISIONS.md E31).
const (
	indexAppends = 4000
	indexBytes   = 1 << 20
)

// Writer appends to a trak file, and is a File that sees each append at once. It
// holds the file's lock until Close, and is safe for use by many goroutines.
type Writer struct {
	*File
	opt   Options
	out   *output
	mu    sync.Mutex // one append at a time
	bulk  bool
	group *Group // the one being made, if any
	into  *state // the state a value's path is checked against
	err   error  // a failed flush: the file lacks what readers have seen
	body  []byte
	lens  []byte
	buf   []byte

	indexEvery int // appends between index lines; tests make it small
}

// OpenWriter opens a file for writing, and creates it if it doesn't exist. If the
// schema differs from the file's, it is written to the file and takes effect from
// there on; it must be one that can follow the file's (SPEC §3). An empty schema
// keeps the file's. A torn append at the end is cut off; a file with a damaged
// record before its end is refused.
func OpenWriter(name, schema string, opt *Options) (*Writer, error) {
	if schema != "" && !strings.HasSuffix(schema, "\n") {
		schema += "\n"
	}
	if schema != "" {
		if _, err := ParseSchema(schema); err != nil {
			return nil, err
		}
	}
	flags := os.O_RDWR
	if schema != "" {
		flags |= os.O_CREATE
	}
	fh, err := os.OpenFile(name, flags, 0o644)
	if err != nil {
		return nil, err
	}
	w, err := openWriter(fh, name, schema, opt)
	if err != nil {
		fh.Close()
		return nil, err
	}
	return w, nil
}

func openWriter(fh *os.File, name, schema string, opt *Options) (*Writer, error) {
	if err := lockFile(fh); err != nil {
		return nil, err
	}
	st, err := fh.Stat()
	if err != nil {
		return nil, err
	}
	w := &Writer{out: &output{fh: fh}, indexEvery: indexAppends}
	if opt != nil {
		w.opt = *opt
	}
	if w.opt.Now == nil {
		w.opt.Now = time.Now
	}
	size := st.Size()
	w.out.size = size
	w.File = newFile(w.out)
	if size > 0 {
		err := w.checkMagic(size)
		if err == nil {
			err = w.advance(size)
		}
		if err == nil && w.st == nil {
			err = formatErr(firstRecord, "the file has no schema")
		}
		// A crash while the file was being created leaves part of its first lines,
		// and nothing to lose.
		if err != nil && (schema == "" || !unfinished(fh, size)) {
			return nil, err
		}
	}
	w.writer = true
	if w.st == nil {
		if schema == "" {
			return nil, formatErr(firstRecord, "the file has no schema")
		}
		if err := fh.Truncate(0); err != nil {
			return nil, err
		}
		w.out.size = 0
		if err := w.writeSchema(Magic, schema, firstRecord); err != nil {
			return nil, err
		}
		if w.opt.Sync {
			if err := syncDir(name); err != nil {
				return nil, err
			}
		}
		return w, nil
	}
	// Cut off a torn append, but never whole ones that can't be read, and nothing if
	// the schema can't follow the file's.
	if err := w.damage(); err != nil {
		return nil, err
	}
	var next *Schema
	if schema != "" && schema != w.Schema().Text {
		if next, err = ParseSchema(schema); err != nil {
			return nil, err
		}
		if err := next.extend(w.Schema()); err != nil {
			return nil, err
		}
	}
	if w.st.size < size {
		if err := fh.Truncate(w.st.size); err != nil {
			return nil, err
		}
	}
	w.out.size = w.st.size
	if next != nil {
		if err := w.writeSchema("", schema, w.st.size); err != nil {
			return nil, err
		}
	}
	return w, nil
}

// unfinished reports whether the file holds no complete record line at all, nor a
// damaged one.
func unfinished(r io.ReaderAt, size int64) bool {
	if size > 1<<20 {
		return false
	}
	b := make([]byte, size)
	if _, err := r.ReadAt(b, 0); err != nil && err != io.EOF {
		return false
	}
	s := string(b)
	if n := min(len(s), len(Magic)); s[:n] != Magic[:n] {
		return false
	}
	for _, l := range strings.SplitAfter(s, "\n") {
		if l != "" && (strings.HasSuffix(l, "\n") && (isLineStart([]byte(l)) || closingMark([]byte(l)) >= 0) || hasRemains([]byte(l), 0)) {
			return false
		}
	}
	return true
}

// writeSchema writes a schema record whose text starts at start, after head.
func (w *Writer) writeSchema(head, schema string, start int64) error {
	b := append([]byte(head), schema...)
	b = append(b, "##[ schema ]##"...)
	b = AppendVLQ(b, uint64(len(schema)))
	prev := uint64(0)
	if n := len(w.schemas); n > 0 {
		prev = uint64(start - w.schemas[n-1].end + 1)
	}
	b = append(AppendVLQ(b, prev), '\n')
	if err := w.write(b); err != nil {
		return err
	}
	w.File.mu.Lock()
	defer w.File.mu.Unlock()
	if w.st == nil {
		w.st = newState(nil, firstRecord)
	}
	if err := w.loadSchemas(w.out.size); err != nil {
		return err
	}
	w.st.size = w.out.size
	return nil
}

func (w *Writer) write(b []byte) error {
	hold := w.bulk || w.group != nil
	size := w.out.length()
	if err := w.out.write(b, hold); err != nil {
		if !hold {
			w.undo(size) // part of it may be there
		}
		return err
	}
	if hold {
		return nil
	}
	if err := w.sync(); err != nil {
		// The append isn't kept, so it must not be in the file either: a caller that
		// tries again would have it twice, and the system may never write its pages.
		w.undo(size)
		return err
	}
	return nil
}

// undo cuts off what was written after size, as best it can.
func (w *Writer) undo(size int64) {
	if err := w.out.cut(size); err == nil && w.opt.Sync {
		fsync(w.out.fh)
	}
	w.forget(size)
}

// fsync is (*os.File).Sync; tests make it fail.
var fsync = (*os.File).Sync

// sync is fsync when Options.Sync asks for it. If it fails, the bytes may or
// may not be there, so nothing can follow them.
func (w *Writer) sync() error {
	if !w.opt.Sync {
		return nil
	}
	if err := fsync(w.out.fh); err != nil {
		w.fail(err)
		return err
	}
	return nil
}

// Close releases the lock and closes the file.
func (w *Writer) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.File.Close(); err != nil {
		return err
	}
	err := w.out.flush() // closed in the middle of a Bulk
	if cerr := w.out.fh.Close(); err == nil {
		err = cerr
	}
	return err
}

// Append adds an item to a list, such as "sessions.12.turns". An object is a
// map[string]any, with nested maps for nested objects; a value is a string, a
// []byte, or any number for num. Lists inside a new item start empty.
func (w *Writer) Append(list string, value any) (Append, error) {
	return w.AppendAt(list, value, w.opt.Now())
}

// AppendAt is Append with a given time. A time before the last append's becomes
// that one, since time never goes back in a file.
func (w *Writer) AppendAt(list string, value any, t time.Time) (Append, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	st, err := w.ready()
	if err != nil {
		return Append{}, err
	}
	return w.add(st, list, value, t)
}

// add appends to st. Callers hold w.mu.
func (w *Writer) add(st *state, list string, value any, t time.Time) (Append, error) {
	w.File.mu.Lock()
	tl, err := w.tailOf(st, list)
	w.File.mu.Unlock()
	if err != nil {
		return Append{}, err
	}
	m := tl.base + uint64(len(tl.ends))
	f := w.Schema().Field(list)
	w.body, w.lens, w.into = w.body[:0], w.lens[:0], st
	if f.Item.Kind == KindObject {
		var o map[string]any
		if o, err = objectValue(f.Item.Type, value, list, ""); err == nil {
			err = w.object(f.Item.Type, o, "")
		}
	} else {
		err = w.leaf(f.Item, f.Item.Name, value)
	}
	if err != nil {
		return Append{}, err
	}
	return w.commit(st, list, m, Added, t)
}

// Remove takes an item out of the current state. It keeps its number, stays in
// every earlier moment, and can still be read by its path.
func (w *Writer) Remove(item string) (Append, error) { return w.mark(item, Removed) }

// Restore brings a removed item back.
func (w *Writer) Restore(item string) (Append, error) { return w.mark(item, Restored) }

func (w *Writer) mark(item string, op Op) (Append, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	st, err := w.ready()
	if err != nil {
		return Append{}, err
	}
	return w.markIn(st, item, op, w.opt.Now())
}

// markIn removes or restores an item in st. Callers hold w.mu.
func (w *Writer) markIn(st *state, item string, op Op, t time.Time) (Append, error) {
	list, m, ok := splitItem(item)
	if !ok {
		return Append{}, notFound("%s is not an item's path", item)
	}
	w.File.mu.Lock()
	tl, err := w.tailOf(st, list)
	gone := false
	if err == nil {
		gone, err = w.isRemoved(st, list, tl, m)
	}
	w.File.mu.Unlock()
	if err != nil {
		return Append{}, err
	}
	if m >= tl.base+uint64(len(tl.ends)) {
		return Append{}, notFound("%s has no item %d", list, m)
	}
	if gone == (op == Removed) {
		if gone {
			return Append{}, valueErr("%s is already removed", item)
		}
		return Append{}, valueErr("%s isn't removed", item)
	}
	w.body, w.lens = w.body[:0], w.lens[:0]
	return w.commit(st, list, m, op, t)
}

// ready returns the state to append to.
func (w *Writer) ready() (*state, error) {
	w.File.mu.Lock()
	defer w.File.mu.Unlock()
	if w.closed {
		return nil, ErrClosed
	}
	return w.st, w.err
}

// commit writes the append in w.body and w.lens, and an index line if one is due.
func (w *Writer) commit(st *state, list string, m uint64, op Op, t time.Time) (Append, error) {
	ms := t.UnixMilli()
	if st.version() > 0 {
		ms = max(ms, st.ms())
	}
	if y := time.UnixMilli(ms).UTC().Year(); y < 1 || y > 9999 {
		return Append{}, valueErr("the year %d is out of range", y)
	}
	g := w.group
	bodyLen := len(w.body)
	b := append(w.buf[:0], w.body...)
	if g != nil {
		b = append(b, "=&[ "...) // the last one becomes ==[ when the group ends
	} else {
		b = append(b, "==[ "...)
	}
	switch op {
	case Removed:
		b = append(b, '-')
	case Restored:
		b = append(b, '+')
	}
	b = append(append(b, list...), '.')
	b = append(appendUint(b, m), ' ')
	b = append(appendUint(b, st.version()+1), ' ')
	b = append(appendStamp(b, ms), " ]=="...)
	b = AppendVLQ(b, uint64(bodyLen))
	b = append(append(b, w.lens...), '\n')
	w.buf = b
	if err := w.write(b); err != nil {
		if g != nil {
			g.err = err // what is held may include it, or part of it
		} else if w.bulk {
			w.fail(err)
		}
		return Append{}, err
	}
	r, err := parseLine(b[bodyLen:], w.out.size, firstRecord)
	if err == nil {
		w.File.mu.Lock()
		err = w.apply(st, r)
		w.File.mu.Unlock()
	}
	if err != nil {
		w.fail(err)
		if g != nil {
			g.err = err
		}
		return Append{}, fmt.Errorf("trak: the writer wrote a bad append: %w", err)
	}
	if g != nil {
		g.last = r
		return r.Append, nil // the group's end wakes subscribers and writes the index
	}
	if !w.bulk {
		w.changed()
	}
	w.indexIfDue(st)
	return r.Append, nil
}

// indexIfDue writes an index line if one is due.
func (w *Writer) indexIfDue(st *state) {
	base := firstRecord
	if st.tree != nil {
		base = st.tree.End
	}
	if len(st.recent) >= w.indexEvery || w.out.size-base >= indexBytes {
		// The append is safe already. If this fails, the next append tries again,
		// unless a Bulk is holding a part of the line.
		if err := w.writeIndex(st); err != nil && w.bulk {
			w.fail(err)
		}
	}
}

func (w *Writer) fail(err error) {
	w.File.mu.Lock()
	w.err = err
	w.File.mu.Unlock()
}

func (w *Writer) writeIndex(st *state) error {
	w.File.mu.Lock()
	defer w.File.mu.Unlock()
	line, err := w.buildIndex(st)
	if err != nil {
		return err
	}
	r, err := parseLine(line, st.size+int64(len(line)), firstRecord)
	if err != nil {
		return err
	}
	x, err := parseIndex(r, firstRecord, false)
	if err != nil {
		return err
	}
	if err := w.out.write(line, w.bulk); err != nil {
		return err
	}
	w.newest.Store(x)
	keep(w.File, &w.segments, x.End, st.recent)
	w.st = newState(x, x.End)
	return nil
}

// Bulk runs fn with appends held in memory and written in large pieces, for
// writing a great many at once. Readers in this process see each append as usual;
// subscribers wake, and the file is complete on disk, when it returns, also with an
// error or a panic from fn: what was appended stays.
//
// Every append made while Bulk runs, by fn or by any other goroutine, is held in
// memory until Bulk returns, even with Options.Sync: an Append that returns
// meanwhile is not on disk yet, and a crash loses it. Where other goroutines
// append while a great many are written, use Batch, which makes them wait.
func (w *Writer) Bulk(fn func() error) (err error) {
	w.mu.Lock()
	if w.bulk {
		w.mu.Unlock()
		return fmt.Errorf("trak: already in Bulk")
	}
	w.bulk = true
	w.mu.Unlock()
	defer func() { // also when fn panics
		w.mu.Lock()
		defer w.mu.Unlock()
		if berr := w.endBulk(); berr != nil {
			err = berr
		}
	}()
	return fn()
}

// endBulk writes and syncs what a Bulk or Batch held. Callers hold w.mu.
func (w *Writer) endBulk() error {
	w.bulk = false
	if err := w.out.flush(); err != nil {
		w.fail(err)
		return err
	}
	if err := w.sync(); err != nil {
		return err
	}
	w.changed()
	return nil
}

// Batch is Bulk with appends made through b, which fn alone uses. Other appends to
// the file wait until it returns, so that each one that returns is on disk with
// Options.Sync, as outside a Batch. fn must not append through w itself.
func (w *Writer) Batch(fn func(b *Batch) error) (err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.bulk {
		return fmt.Errorf("trak: already in Bulk")
	}
	w.bulk = true
	b := &Batch{w: w}
	defer func() { // also when fn panics
		b.done = true
		if berr := w.endBulk(); berr != nil {
			err = berr
		}
	}()
	return fn(b)
}

// Batch makes the appends of one call to Writer.Batch.
type Batch struct {
	w    *Writer
	done bool
}

func (b *Batch) state() (*state, error) {
	if b.done {
		return nil, fmt.Errorf("trak: the batch is over")
	}
	return b.w.ready()
}

// Append is Writer.Append inside the batch.
func (b *Batch) Append(list string, value any) (Append, error) {
	return b.AppendAt(list, value, b.w.opt.Now())
}

// AppendAt is Writer.AppendAt inside the batch.
func (b *Batch) AppendAt(list string, value any, t time.Time) (Append, error) {
	st, err := b.state()
	if err != nil {
		return Append{}, err
	}
	return b.w.add(st, list, value, t)
}

// Remove is Writer.Remove inside the batch.
func (b *Batch) Remove(item string) (Append, error) { return b.mark(item, Removed) }

// Restore is Writer.Restore inside the batch.
func (b *Batch) Restore(item string) (Append, error) { return b.mark(item, Restored) }

func (b *Batch) mark(item string, op Op) (Append, error) {
	st, err := b.state()
	if err != nil {
		return Append{}, err
	}
	return b.w.markIn(st, item, op, b.w.opt.Now())
}

// Together is Writer.Together inside the batch.
func (b *Batch) Together(fn func(g *Group) error) error {
	if b.done {
		return fmt.Errorf("trak: the batch is over")
	}
	return b.w.together(fn)
}

// View shows the file with what the batch has appended so far.
func (b *Batch) View() *View { return b.w.Latest() }

// Group makes the appends of one call to Together.
type Group struct {
	w    *Writer
	st   *state
	t    time.Time
	last *record
	done bool
	err  error // an append that couldn't be written: the group can't be kept
}

// Together makes the appends fn makes through g as one: after a crash the file
// holds all of them or none, and readers see them all at once. They have the same
// time. Other appends wait until it returns; fn must not append through w itself,
// and g is for fn's goroutine only.
// If fn returns an error, or an append fails to be written, nothing it made is
// kept, and Together returns the error, even if fn passes over it. An append that is
// refused, such as a bad value, writes nothing: fn may go on after it. A Together inside a Bulk is held and written with the rest.
func (w *Writer) Together(fn func(g *Group) error) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.together(fn)
}

// together is Together for callers that hold w.mu.
func (w *Writer) together(fn func(g *Group) error) error {
	if w.group != nil {
		return fmt.Errorf("trak: already in Together")
	}
	st, err := w.ready()
	if err != nil {
		return err
	}
	w.File.mu.Lock()
	g := &Group{w: w, st: st.fork(), t: w.opt.Now()}
	w.File.mu.Unlock()
	size := w.out.length()
	w.group = g
	kept := false
	defer func() { // also when fn panics
		g.done, w.group = true, nil
		if !kept {
			if cerr := w.out.cut(size); cerr != nil {
				w.fail(cerr)
			}
			w.forget(size)
		}
	}()
	err = fn(g)
	g.done, w.group = true, nil
	if err == nil {
		err = g.err // fn may have passed over it
	}
	if err == nil && g.last != nil {
		err = w.finish(g)
	}
	if err != nil {
		return err
	}
	kept = true
	return nil
}

// finish closes the group's last line and makes the group the current state.
func (w *Writer) finish(g *Group) error {
	last := g.last
	if err := w.out.patch(last.Footer+1, '='); err != nil {
		return err
	}
	if !w.bulk {
		if err := w.out.flush(); err != nil {
			return err
		}
		if err := w.sync(); err != nil {
			return err
		}
	}
	w.File.mu.Lock()
	last.More = false
	g.st.recent[len(g.st.recent)-1].More = false
	g.st.open = false
	w.st = g.st
	w.File.mu.Unlock()
	if !w.bulk {
		w.changed()
	}
	w.indexIfDue(g.st)
	return nil
}

// forget drops what the caches hold about records after size.
func (w *Writer) forget(size int64) {
	w.cacheMu.Lock()
	defer w.cacheMu.Unlock()
	for _, m := range []map[int64]*record{w.records.cur, w.records.old} {
		for k := range m {
			if k > size {
				delete(m, k)
			}
		}
	}
}

// over returns why the group takes no more appends, or nil.
func (g *Group) over() error {
	if g.done {
		return fmt.Errorf("trak: the group is over")
	}
	return g.err
}

// Append is Writer.Append inside the group.
func (g *Group) Append(list string, value any) (Append, error) {
	if err := g.over(); err != nil {
		return Append{}, err
	}
	return g.w.add(g.st, list, value, g.t)
}

// Remove is Writer.Remove inside the group.
func (g *Group) Remove(item string) (Append, error) { return g.mark(item, Removed) }

// Restore is Writer.Restore inside the group.
func (g *Group) Restore(item string) (Append, error) { return g.mark(item, Restored) }

func (g *Group) mark(item string, op Op) (Append, error) {
	if err := g.over(); err != nil {
		return Append{}, err
	}
	return g.w.markIn(g.st, item, op, g.t)
}

// View shows the file as it will be if the group ends now.
func (g *Group) View() *View {
	g.w.File.mu.Lock()
	defer g.w.File.mu.Unlock()
	return g.w.viewOf(g.st)
}

// object encodes an object's leaves, depth first.
// objectValue takes an object's value as a map, or a struct turned into one.
// Nil is an object with nothing set.
func objectValue(t *Type, val any, name, prefix string) (map[string]any, error) {
	if m, ok := val.(map[string]any); ok || val == nil {
		return m, nil
	}
	if sv, ok := asStruct(val); ok {
		return structMap(t, sv, prefix)
	}
	return nil, valueErr("%s needs a map[string]any or a struct, not %T", name, val)
}

func (w *Writer) object(t *Type, m map[string]any, prefix string) error {
	used := 0
	for _, f := range t.Fields {
		val, has := m[f.Name]
		if has {
			used++
			has = val != nil
		}
		rel := prefix + f.Name
		switch {
		case f.Kind == KindList:
			if has {
				return valueErr("%s is a list; append its items separately", rel)
			}
		case f.Kind == KindObject:
			if !has && f.Optional {
				w.lens = AppendVLQ(w.lens, 0)
				continue
			}
			sub, err := objectValue(f.Type, val, rel, rel+".")
			if err != nil {
				return err
			}
			if f.Optional {
				w.lens = AppendVLQ(w.lens, 1)
			}
			if err := w.object(f.Type, sub, rel+"."); err != nil {
				return err
			}
		case has:
			s, err := w.value(f, rel, val)
			if err != nil {
				return err
			}
			if f.HasDefault && string(s) == f.Default {
				// The reader gives the default, from the schema this append is
				// laid out by, even if a later schema changes it (SPEC §2).
				w.lens = AppendVLQ(w.lens, 0)
				continue
			}
			w.put(f, rel, s)
		case f.Optional || f.HasDefault:
			w.lens = AppendVLQ(w.lens, 0)
		default:
			return valueErr("%s is missing", rel)
		}
	}
	if used < len(m) {
		for k := range m {
			if t.Field(k) == nil {
				return valueErr("there is no field %s%s", prefix, k)
			}
		}
	}
	return nil
}

// leaf encodes one present leaf.
// leaf writes a plain value.
func (w *Writer) leaf(f *Field, rel string, val any) error {
	s, err := w.value(f, rel, val)
	if err != nil {
		return err
	}
	w.put(f, rel, s)
	return nil
}

// put writes a plain value's bytes and length.
func (w *Writer) put(f *Field, rel string, s []byte) {
	n := uint64(len(s))
	if f.Optional || f.HasDefault {
		n++
	}
	w.lens = AppendVLQ(w.lens, n)
	w.body = appendLeaf(w.body, f, rel, s)
}

// value turns a Go value into a plain value's bytes, and checks them.
func (w *Writer) value(f *Field, rel string, val any) ([]byte, error) {
	var s []byte
	num := true
	switch x := val.(type) {
	case string:
		s, num = []byte(x), false
	case []byte:
		s, num = x, false
	case bool:
		if f.Kind != KindEnum {
			return nil, valueErr("%s is a %s, not a bool", rel, typeExprOf(f))
		}
		s, num = []byte(strconv.FormatBool(x)), false
	case int:
		s = strconv.AppendInt(nil, int64(x), 10)
	case int32:
		s = strconv.AppendInt(nil, int64(x), 10)
	case int64:
		s = strconv.AppendInt(nil, x, 10)
	case uint32:
		s = strconv.AppendUint(nil, uint64(x), 10)
	case uint64:
		s = strconv.AppendUint(nil, x, 10)
	case float32:
		if math.IsNaN(float64(x)) || math.IsInf(float64(x), 0) {
			return nil, valueErr("%s: %v is not a num", rel, x)
		}
		s = strconv.AppendFloat(nil, float64(x), 'g', -1, 32)
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return nil, valueErr("%s: %v is not a num", rel, x)
		}
		s = strconv.AppendFloat(nil, x, 'g', -1, 64)
	case nil:
		return nil, valueErr("%s is missing", rel)
	default:
		// Named types, such as type Kind string.
		switch rv := reflect.ValueOf(val); rv.Kind() {
		case reflect.String:
			return w.value(f, rel, rv.String())
		case reflect.Bool:
			return w.value(f, rel, rv.Bool())
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			return w.value(f, rel, rv.Int())
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			return w.value(f, rel, rv.Uint())
		case reflect.Float32:
			return w.value(f, rel, float32(rv.Float()))
		case reflect.Float64:
			return w.value(f, rel, rv.Float())
		case reflect.Slice:
			if rv.Type().Elem().Kind() == reflect.Uint8 {
				return w.value(f, rel, rv.Bytes())
			}
		case reflect.Pointer:
			if !rv.IsNil() {
				return w.value(f, rel, rv.Elem().Interface())
			}
		}
		return nil, valueErr("%s: can't write a %T", rel, val)
	}
	if num && f.Kind != KindNum {
		return nil, valueErr("%s is a %s, not a number", rel, f.Kind)
	}
	var v *View
	if f.Kind == KindPath {
		w.File.mu.Lock()
		v = w.viewOf(w.into)
		w.File.mu.Unlock()
	}
	if err := checkValue(f, s, v); err != nil {
		return nil, valueErr("%s: %v", rel, err)
	}
	return s, nil
}

// checkValue checks a value against its type. A path must name something that
// exists in v.
func checkValue(f *Field, s []byte, v *View) error {
	switch f.Kind {
	case KindNum:
		if !ValidNum(s) {
			return valueErr("%q is not a num", s)
		}
	case KindEnum:
		if !slices.Contains(f.Words, string(s)) {
			return valueErr("%q is not one of %s", s, strings.Join(f.Words, ", "))
		}
	case KindPath:
		for _, seg := range segments(string(s)) {
			if !IsName(seg) && !isIndex(seg) {
				return valueErr("bad path %q", s)
			}
		}
		if len(s) == 0 {
			return valueErr("the path is empty")
		}
		x, err := v.Get(string(s))
		if err != nil {
			return err
		}
		if l, ok := x.(Leaf); ok && !l.Present {
			return valueErr("%s is absent", s)
		}
	}
	return nil
}

// output is the file being written, with what Bulk holds back still readable.
type output struct {
	fh   *os.File
	mu   sync.RWMutex
	size int64 // with what is held
	held []byte
}

func (o *output) write(b []byte, hold bool) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !hold {
		if _, err := o.fh.WriteAt(b, o.size); err != nil {
			o.fh.Truncate(o.size) // leave no part of it
			return err
		}
		o.size += int64(len(b))
		return nil
	}
	o.held = append(o.held, b...)
	o.size += int64(len(b))
	if len(o.held) >= 1<<20 {
		return o.flushLocked()
	}
	return nil
}

func (o *output) length() int64 {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.size
}

// cut drops everything after size.
func (o *output) cut(size int64) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	disk := o.size - int64(len(o.held))
	o.size = size
	if size >= disk {
		o.held = o.held[:size-disk]
		return o.fh.Truncate(disk) // a flush that failed may have written part
	}
	o.held = o.held[:0]
	return o.fh.Truncate(size)
}

// patch changes one byte that was written or is held.
func (o *output) patch(off int64, c byte) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if disk := o.size - int64(len(o.held)); off >= disk {
		o.held[off-disk] = c
		return nil
	}
	_, err := o.fh.WriteAt([]byte{c}, off)
	return err
}

func (o *output) flush() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.flushLocked()
}

func (o *output) flushLocked() error {
	if len(o.held) == 0 {
		return nil
	}
	if _, err := o.fh.WriteAt(o.held, o.size-int64(len(o.held))); err != nil {
		return err
	}
	o.held = o.held[:0]
	return nil
}

func (o *output) ReadAt(b []byte, off int64) (int, error) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	disk := o.size - int64(len(o.held))
	n := 0
	if off < disk {
		part := b[:min(int64(len(b)), disk-off)]
		m, err := o.fh.ReadAt(part, off)
		if n = m; m < len(part) {
			return n, err
		}
	}
	if n < len(b) {
		n += copy(b[n:], o.held[min(int64(len(o.held)), off+int64(n)-disk):])
	}
	if n < len(b) {
		return n, io.EOF
	}
	return n, nil
}

// ValidNum reports whether s matches the num grammar (SPEC §2).
func ValidNum(s []byte) bool {
	i := 0
	if i < len(s) && s[i] == '-' {
		i++
	}
	digits := func() int {
		j := i
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		return i - j
	}
	if i < len(s) && s[i] == '0' {
		i++
	} else if digits() == 0 {
		return false
	}
	if i < len(s) && s[i] == '.' {
		i++
		if digits() == 0 {
			return false
		}
	}
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		i++
		if i < len(s) && (s[i] == '+' || s[i] == '-') {
			i++
		}
		if digits() == 0 {
			return false
		}
	}
	return i == len(s)
}
