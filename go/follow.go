package trak

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"
)

// pollEvery is how often a reader in another process looks for new appends.
const pollEvery = 250 * time.Millisecond

// Refresh looks for appends written by another process since the last look. It
// reports whether there were any. Wait and Next call it themselves.
func (f *File) Refresh() (bool, error) {
	if f.writer || f.fh == nil {
		return false, nil
	}
	f.refreshing.Lock()
	defer f.refreshing.Unlock()
	before := f.Version()
	for try := 1; ; try++ {
		st, err := f.fh.Stat()
		if err != nil {
			return false, err
		}
		if sizeRead != nil {
			sizeRead(f.fh.Name())
		}
		if err := f.stillThere(st.Size()); err != nil {
			return false, err
		}
		if st.Size() <= f.Size() {
			f.mu.Lock()
			f.seen = st.Size() // a writer may have cut off a torn append
			f.mu.Unlock()
			return false, nil
		}
		err = f.advance(st.Size())
		if errors.Is(err, io.ErrUnexpectedEOF) && try < shrinkTries {
			continue // a writer cut off a torn append meanwhile
		}
		if err != nil {
			return false, err
		}
		break
	}
	if f.Version() == before {
		return false, nil
	}
	f.changed()
	return true, nil
}

// stillThere reports ErrCutBack if the file, now of the given size, no longer holds
// the last record this File read where it read it.
func (f *File) stillThere(size int64) error {
	f.mu.Lock()
	end, version := f.st.size, f.st.version()
	f.mu.Unlock()
	if size < end {
		return fmt.Errorf("%w: the file is %d bytes, and %d were read", ErrCutBack, size, end)
	}
	if end <= firstRecord {
		return nil
	}
	r, err := (&window{f: f, size: 1 << 10}).rawRecord(end) // a small read first: Refresh polls
	if err != nil || r.kind != recSchema && (r.Version != version || r.More) {
		return fmt.Errorf("%w: version %d isn't at byte %d now", ErrCutBack, version, end)
	}
	return nil
}

// changed wakes everything that waits for a new version.
func (f *File) changed() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.closed {
		close(f.wake)
		f.wake = make(chan struct{})
	}
}

// Wait blocks until the file has a version after the given one, and returns the
// latest. It returns ErrClosed when the file is closed.
func (f *File) Wait(ctx context.Context, after uint64) (uint64, error) {
	for {
		f.mu.Lock()
		v, wake, closed := f.st.version(), f.wake, f.closed
		f.mu.Unlock()
		if v > after {
			return v, nil
		}
		if closed {
			return v, ErrClosed
		}
		var tick <-chan time.Time
		var timer *time.Timer
		if !f.writer && f.fh != nil {
			timer = time.NewTimer(pollEvery)
			tick = timer.C
		}
		var err error
		select {
		case <-wake:
		case <-tick:
			_, err = f.Refresh()
		case <-ctx.Done():
			err = ctx.Err()
		}
		if timer != nil {
			timer.Stop()
		}
		if err != nil {
			return v, err
		}
	}
}

// Changes calls fn for the appends of versions after < v ≤ upTo under a path, in
// order. The empty path is the whole file.
//
// It reads only the stretches of the file where something under the path changed,
// as the index tells.
func (f *File) Changes(after, upTo uint64, under string, fn func(Append) error) error {
	upTo = min(upTo, f.Version())
	for v := after + 1; v <= upTo; {
		run, err := f.around(v)
		if err != nil {
			return err
		}
		found := false
		for _, a := range run[v-run[0].Version:] {
			if a.Version > upTo {
				return nil
			}
			if isUnder(a.Path, under) {
				found = true
				if err := fn(a); err != nil {
					return err
				}
			}
			v++
		}
		// After a stretch with nothing under the path, look for the next with something.
		if under != "" && !found && v <= upTo {
			if v, err = f.skip(v, under); err != nil {
				return err
			}
		}
	}
	return nil
}

// skip returns the first version at or after v that may hold a change under a
// path; v follows the end of a stretch of the file already looked at. A path's
// key in the index (indexKey) never comes back once it has changed.
func (f *File) skip(v uint64, under string) (uint64, error) {
	st, _ := f.now()
	tree := st.tree
	if tree == nil || v-1 > tree.Version {
		return v, nil
	}
	a, err := f.firstIndex(tree, func(x *index) (bool, error) { return x.Version >= v-1, nil })
	if err != nil || a.Version != v-1 {
		return v, err
	}
	key, err := f.indexKey(a, under)
	if err != nil {
		return v, err
	}
	last, err := f.indexKey(tree, under)
	if err != nil || last == key {
		return tree.Version + 1, err
	}
	b, err := f.firstIndex(tree, func(x *index) (bool, error) {
		if x.Version <= a.Version {
			return false, nil
		}
		k, err := f.indexKey(x, under)
		return k != key, err
	})
	if err != nil || b.prev == 0 {
		return v, err
	}
	p, err := f.index(b.prev)
	if err != nil {
		return v, err
	}
	return max(v, p.Version+1), nil // a damaged index could lead back
}

// indexKey returns a string that, from one index line to a later one, changes if
// anything under the path changed in between, and may change when nothing did.
// Nodes are only ever written anew, so a node's place and a list's count never
// come back.
func (f *File) indexKey(x *index, under string) (string, error) {
	f.mu.Lock()
	typ := f.current()
	f.mu.Unlock()
	if x.starts == nil { // a header from a walk
		var err error
		if x, err = f.index(x.End); err != nil {
			return "", err
		}
	}
	node := x.root()
	segs := segments(under)
	for len(segs) > 0 {
		slot, n := nextList(typ, segs)
		if slot < 0 {
			break
		}
		e, err := f.slotAt(node, slot)
		if err != nil {
			return "", err
		}
		if segs = segs[n:]; len(segs) == 0 {
			return fmt.Sprint(e), nil
		}
		m, ok := itemNumber(segs[0])
		if !ok || m >= e.count {
			return "none", nil // not there yet, or not a path: nothing under it changed
		}
		items, err := f.page(e, m)
		if err != nil {
			return "", err
		}
		item := items[m%fanout].node
		if segs = segs[1:]; len(segs) == 0 {
			return fmt.Sprint(item, e.marks), nil
		}
		if typ = typ.lists[slot].Field.Type; typ == nil {
			return fmt.Sprint(e), nil
		}
		node = item
	}
	// An object, or a plain value: the lists inside it.
	rel := ""
	if len(segs) > 0 {
		rel = strings.Join(segs, ".") + "."
	}
	var b strings.Builder
	for s, l := range typ.lists {
		if strings.HasPrefix(l.Rel, rel) {
			e, err := f.slotAt(node, s)
			if err != nil {
				return "", err
			}
			fmt.Fprint(&b, e, " ")
		}
	}
	return b.String(), nil
}

func isUnder(path, under string) bool {
	return under == "" || strings.HasPrefix(path, under) && (len(path) == len(under) || path[len(under)] == '.')
}

// Subscription follows the appends under a path. It is a place in the log, not a
// queue: a slow reader holds nothing up and misses nothing. Use one from one
// goroutine at a time.
type Subscription struct {
	f     *File
	under string
	after uint64
}

// Subscribe follows everything under a path, or everything for "", after a
// version.
func (f *File) Subscribe(under string, after uint64) *Subscription {
	return &Subscription{f, under, after}
}

// Next blocks until there are appends it hasn't returned, and returns them all,
// up to a few thousand at a time.
func (s *Subscription) Next(ctx context.Context) ([]Append, error) {
	for {
		v, err := s.f.Wait(ctx, s.after)
		if err != nil {
			return nil, err
		}
		upTo := min(v, s.after+4096)
		var out []Append
		if err := s.f.Changes(s.after, upTo, s.under, func(a Append) error {
			out = append(out, a)
			return nil
		}); err != nil {
			return nil, err
		}
		s.after = upTo
		if len(out) > 0 {
			return out, nil
		}
	}
}

// Query says what Search looks for.
type Query struct {
	Text   string
	Fold   bool   // ignore the case of the letters a to z
	Under  string // only under this path
	Before uint64 // only versions before this one, to continue a search; 0 for all
}

// Hit is a value that holds the text.
type Hit struct {
	Append
	Leaf    string // the value's path
	Offset  int64  // of the first match, in the value
	Context string // the text around it
}

// Search scans the file for text in values, newest first, and calls fn for each
// value that holds it, until fn returns false. It looks at what was written:
// a value left out because it was its field's default isn't found.
func (f *File) Search(ctx context.Context, q Query, fn func(Hit) bool) error {
	if q.Text == "" {
		return valueErr("nothing to search for")
	}
	want := []byte(q.Text)
	if q.Fold {
		foldCase(want)
	}
	v := f.Version()
	if q.Before > 0 {
		v = min(v, q.Before-1)
	}
	if v == 0 {
		return nil
	}
	st, run := f.now()
	if len(run) > 0 && run[0].Version <= v {
		if more, err := f.searchRun(ctx, run, v, q, want, fn); err != nil || !more {
			return err
		}
	}
	// Then the stretch before each index line. Most don't hold the text, and
	// their appends need no parsing.
	filter := &prefilter{f: f, want: want, fold: q.Fold}
	for x := st.tree; x != nil; {
		if err := ctx.Err(); err != nil {
			return err
		}
		var prev *index
		floor, before := firstRecord, uint64(0)
		if x.prev != 0 {
			var err error
			if prev, err = f.index(x.prev); err != nil {
				return err
			}
			floor, before = prev.End, prev.Version
		}
		if before < v {
			if q.Under != "" && prev != nil {
				c, err := f.passUnchanged(x, prev, q.Under)
				if err != nil {
					return err
				}
				if c != x {
					x = c // its own stretch may hold a change
					continue
				}
			}
			found, err := filter.mayHold(floor, x.Start)
			if err != nil {
				return err
			}
			if found {
				seg, err := f.segment(x)
				if err != nil {
					return err
				}
				if more, err := f.searchRun(ctx, seg, v, q, want, fn); err != nil || !more {
					return err
				}
			}
		}
		x = prev
	}
	return nil
}

// passUnchanged passes over the stretches before x where nothing under a path
// changed. prev is the index line before x. It returns x if x's own stretch
// changed something, or else the earliest line whose key is x's.
func (f *File) passUnchanged(x, prev *index, under string) (*index, error) {
	key, err := f.indexKey(x, under)
	if err != nil {
		return nil, err
	}
	kp, err := f.indexKey(prev, under)
	if err != nil || kp != key {
		return x, err
	}
	return f.firstIndex(prev, func(p *index) (bool, error) {
		k, err := f.indexKey(p, under)
		return k == key, err
	})
}

// prefilter tells, from their raw bytes, the stretches of the file that can't
// hold the text Search looks for.
type prefilter struct {
	f    *File
	want []byte // folded, if fold
	fold bool
	buf  []byte
}

// mayHold reports whether the bytes from lo to hi may hold the text. A stretch
// too long to read at once may.
func (p *prefilter) mayHold(lo, hi int64) (bool, error) {
	n := hi - lo
	if n <= 0 || n > 4*searchRead {
		return true, nil
	}
	if int64(cap(p.buf)) < n {
		p.buf = make([]byte, n+n/4)
	}
	p.buf = p.buf[:n]
	if err := p.f.readInto(p.buf, lo); err != nil {
		return false, err
	}
	if p.fold {
		foldCase(p.buf)
	}
	return bytes.Contains(p.buf, p.want), nil
}

// searchRead is about how much Search reads at a time.
const searchRead = 4 << 20

// searchRun searches the appends of run up to version v, last first. It reports
// false once fn has.
func (f *File) searchRun(ctx context.Context, run []Append, v uint64, q Query, want []byte, fn func(Hit) bool) (bool, error) {
	run = run[:min(uint64(len(run)), v-run[0].Version+1)]
	var buf []byte
	for len(run) > 0 {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		end := run[len(run)-1].End
		i := len(run) - 1
		for i > 0 && end-run[i-1].Start <= searchRead {
			i--
		}
		start := run[i].Start
		if n := end - start; int64(cap(buf)) < n {
			buf = make([]byte, n)
		}
		buf = buf[:end-start]
		if err := f.readInto(buf, start); err != nil {
			return false, err
		}
		for j := len(run) - 1; j >= i; j-- {
			a := run[j]
			if !isUnder(a.Path, q.Under) {
				continue
			}
			more, err := f.searchBody(a, buf[a.Start-start:a.Footer-start], want, q.Fold, fn)
			if err != nil || !more {
				return false, err
			}
		}
		run = run[:i]
	}
	return true, nil
}

func (f *File) searchBody(a Append, body, want []byte, fold bool, fn func(Hit) bool) (bool, error) {
	text := body
	if fold {
		text = append([]byte(nil), body...)
		foldCase(text)
	}
	if !bytes.Contains(text, want) {
		return true, nil
	}
	r, err := f.record(a.End)
	if err != nil {
		return false, err
	}
	for _, p := range r.leaves {
		if !p.present {
			continue
		}
		at := bytes.Index(text[p.off:p.off+p.n], want)
		if at < 0 {
			continue
		}
		h := Hit{Append: a, Leaf: a.Path, Offset: int64(at)}
		if r.item.Kind == KindObject {
			h.Leaf += "." + p.rel
		}
		val := body[p.off : p.off+p.n]
		lo, hi := max(0, at-60), min(len(val), at+len(want)+100)
		for lo > 0 && lo < at && !utf8.RuneStart(val[lo]) {
			lo++
		}
		for hi < len(val) && hi > at+len(want) && !utf8.RuneStart(val[hi]) {
			hi--
		}
		h.Context = string(val[lo:hi])
		if !fn(h) {
			return false, nil
		}
	}
	return true, nil
}

// foldCase makes A to Z lower case, eight bytes at a time.
func foldCase(b []byte) {
	const ones = 0x0101010101010101
	for ; len(b) >= 8; b = b[8:] {
		x := binary.LittleEndian.Uint64(b)
		low := x & (0x7f * ones)
		// The top bit of each byte that is at least A and not above Z.
		up := ((low + (0x80-'A')*ones) ^ (low + (0x7f-'Z')*ones)) &^ x & (0x80 * ones)
		if up != 0 {
			binary.LittleEndian.PutUint64(b, x|up>>2)
		}
	}
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
}
