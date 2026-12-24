package trak

import (
	"bytes"
	"sort"
)

// The index (SPEC §5): a line written now and then that says where every item
// is. It holds the tree nodes that changed since the line before, and points at
// the others. Items never move, so the newest index answers for every past
// moment too: leave out the items that end after it.

// fanout is how many items a page, or pages a branch, holds.
const fanout = 16

// nref names node i (from 1) of the index line ending at end. Zero is none.
type nref struct {
	end int64
	i   uint32
}

func (r nref) none() bool { return r.i == 0 }

type nodeKind uint8

const (
	nodeObject nodeKind = iota // the root or an item: its lists that have items
	nodePage                   // up to 16 items of a list
	nodeBranch                 // up to 16 pages, or branches
	nodeMarks                  // a list's removals and restorations
)

type inode struct {
	kind  nodeKind
	slots []slotEnt
	items []itemEnt
	kids  []kidEnt
	marks []mark
	prev  nref // marks: the node with earlier ones
}

// slotEnt is one list of an object.
type slotEnt struct {
	slot  int
	count uint64
	marks nref
	one   itemEnt // the item, when count is 1
	root  nref    // the page or branch, when it is more
}

// itemEnt is one item: where its append ends, and its object node if any of its
// lists has items.
type itemEnt struct {
	end  int64
	node nref
}

// kidEnt is one child of a branch, with where its first item's append ends.
type kidEnt struct {
	first int64
	node  nref
}

// mark is a removal or restoration of item m. An item is removed when it has an
// odd number of them.
type mark struct {
	m   uint64
	end int64
}

// index is one index line, checked whole when it was read. Only its header is
// kept parsed; a node is read from the line's letters when it is asked for, so
// a cached line takes about the room it takes in the file.
type index struct {
	record
	k       uint64
	prev    int64 // ends of other lines, 0 for none
	jump    int64
	schema  int64
	floor   int64
	letters []byte   // the line's VLQs, from the header on
	starts  []uint32 // where in letters node i starts, at starts[i-1]; the last is the root
}

func (x *index) root() nref { return nref{x.End, uint32(len(x.starts))} }

// levels is how many nodes deep a list of c > 1 items is.
func levels(c uint64) int {
	h := 1
	for full := uint64(fanout); full < c && h < 16; full *= fanout {
		h++
	}
	return h
}

// parseIndex reads an index line's header and checks every node; with
// headOnly, only the header. r.letters holds the line's VLQs.
func parseIndex(r *record, floor int64, headOnly bool) (*index, error) {
	x := &index{record: *r, floor: floor}
	x.vals, x.record.letters = nil, nil // the letters are in the buffer they were read into
	d := nodeReader{x: x, b: r.letters}
	x.k = d.next()
	x.prev, x.jump, x.schema = d.back(d.next()), d.back(d.next()), d.back(d.next())
	if d.err == nil && (x.k == 0 || x.schema == 0 || (x.prev == 0) != (x.k == 1) || (x.jump == 0) != (Jump(x.k) == 0)) {
		d.bad("bad header")
	}
	if headOnly || d.err != nil {
		x.letters = nil
		return x, d.err
	}
	var last nodeKind
	for d.err == nil && d.pos < len(d.b) {
		x.starts = append(x.starts, uint32(d.pos))
		d.nodes = len(x.starts) - 1
		last = d.node().kind
	}
	if d.err == nil && len(x.starts) == 0 {
		d.bad("no nodes")
	} else if d.err == nil && last != nodeObject {
		d.bad("the last node must be the root")
	}
	if d.err != nil {
		return nil, d.err
	}
	x.letters = bytes.Clone(r.letters)
	return x, nil
}

// node reads node i, from 1.
func (x *index) node(i uint32) (inode, error) {
	d := nodeReader{x: x, b: x.letters, pos: int(x.starts[i-1]), nodes: int(i) - 1}
	n := d.node()
	return n, d.err
}

// nodeReader reads VLQs from an index line's letters, and nodes from them.
type nodeReader struct {
	x     *index
	b     []byte
	pos   int
	nodes int // how many nodes come before the one being read
	err   error
}

func (d *nodeReader) bad(format string, args ...any) {
	if d.err == nil {
		d.err = formatErr(d.x.off+int64(d.pos), "index: "+format, args...)
	}
}

// next reads one VLQ. The letters were checked as VLQs when the line was read.
func (d *nodeReader) next() uint64 {
	var v uint64
	for d.pos < len(d.b) {
		c := d.b[d.pos]
		d.pos++
		if c <= 'Z' {
			return v*26 + uint64(c-'A')
		}
		v = v*26 + uint64(c-'a')
	}
	d.bad("the line ends early")
	return 0
}

// back is the end of a line d-1 bytes before this one.
func (d *nodeReader) back(n uint64) int64 {
	if n == 0 {
		return 0
	}
	if n-1 > uint64(d.x.Start-d.x.floor) {
		d.bad("a reference reaches before the first record")
		return 0
	}
	return d.x.Start - int64(n-1)
}

func (d *nodeReader) ptr() nref {
	i := d.next()
	if i == 0 {
		return nref{}
	}
	n := d.next()
	if i > 1<<30 || n == 0 && i > uint64(d.nodes) {
		d.bad("a pointer to node %d", i)
		return nref{}
	}
	if n == 0 {
		return nref{d.x.End, uint32(i)}
	}
	return nref{d.back(n), uint32(i)}
}

// place reads a position: the first of a run counts back from this line, the
// others forward from the one before.
func (d *nodeReader) place(before int64) int64 {
	n := d.next()
	if before == 0 {
		if n > uint64(d.x.Start-d.x.floor) {
			d.bad("a position before the first record")
			return 0
		}
		return d.x.Start - int64(n)
	}
	if n > uint64(d.x.Start-before) {
		d.bad("a position after the line")
		return before
	}
	return before + int64(n)
}

func (d *nodeReader) count(max uint64) int {
	n := d.next()
	if n == 0 || n > max {
		d.bad("a node of %d entries", n)
		return 0
	}
	return int(n)
}

// node reads the node at pos.
func (d *nodeReader) node() inode {
	n := inode{kind: nodeKind(min(d.next(), 99))}
	switch n.kind {
	case nodeObject:
		slot := -1
		c := d.count(1 << 20)
		n.slots = make([]slotEnt, 0, min(c, 64))
		for ; c > 0 && d.err == nil; c-- {
			slot += int(min(d.next(), 1<<20)) + 1
			e := slotEnt{slot: slot}
			cc := d.next()
			e.count = cc / 2
			if e.count == 0 {
				d.bad("an empty list")
			}
			if cc%2 == 1 {
				e.marks = d.ptr()
			}
			if e.count == 1 {
				e.one = itemEnt{end: d.place(0), node: d.ptr()}
			} else if e.root = d.ptr(); e.root.none() {
				d.bad("a list without a node")
			}
			n.slots = append(n.slots, e)
		}
	case nodePage:
		var p int64
		c := d.count(fanout)
		n.items = make([]itemEnt, 0, c)
		for ; c > 0 && d.err == nil; c-- {
			p = d.place(p)
			n.items = append(n.items, itemEnt{end: p, node: d.ptr()})
		}
	case nodeBranch:
		var p int64
		c := d.count(fanout)
		n.kids = make([]kidEnt, 0, c)
		for ; c > 0 && d.err == nil; c-- {
			p = d.place(p)
			k := kidEnt{first: p, node: d.ptr()}
			if k.node.none() {
				d.bad("a branch without a child")
			}
			n.kids = append(n.kids, k)
		}
	case nodeMarks:
		n.prev = d.ptr()
		var p int64
		for c := d.count(1 << 30); c > 0 && d.err == nil; c-- {
			m := d.next()
			p = d.place(p)
			n.marks = append(n.marks, mark{m, p})
		}
	default:
		d.bad("unknown node")
	}
	return n
}

// Reading the index.

func (f *File) inode(r nref, kind nodeKind) (*inode, error) {
	if n, ok := lookup(f, &f.nodes, r); ok && n.kind == kind {
		return n, nil
	}
	x, err := f.index(r.end)
	if err != nil {
		return nil, err
	}
	if r.i == 0 || int(r.i) > len(x.starts) {
		return nil, formatErr(x.Start, "index: a pointer to the wrong node %d", r.i)
	}
	n, err := x.node(r.i)
	if err != nil {
		return nil, err
	}
	if n.kind != kind {
		return nil, formatErr(x.Start, "index: a pointer to the wrong node %d", r.i)
	}
	keep(f, &f.nodes, r, &n)
	return &n, nil
}

// slotAt returns an object node's entry for a list, with count 0 if it has none.
func (f *File) slotAt(node nref, slot int) (slotEnt, error) {
	if node.none() {
		return slotEnt{slot: slot}, nil
	}
	n, err := f.inode(node, nodeObject)
	if err != nil {
		return slotEnt{}, err
	}
	i := sort.Search(len(n.slots), func(i int) bool { return n.slots[i].slot >= slot })
	if i < len(n.slots) && n.slots[i].slot == slot {
		return n.slots[i], nil
	}
	return slotEnt{slot: slot}, nil
}

// page returns the items of the page holding item m < e.count.
func (f *File) page(e slotEnt, m uint64) ([]itemEnt, error) {
	if e.count == 1 {
		return []itemEnt{e.one}, nil
	}
	r := e.root
	for h := levels(e.count) - 1; h > 0; h-- {
		n, err := f.inode(r, nodeBranch)
		if err != nil {
			return nil, err
		}
		j := int(m >> (4 * uint(h)) & (fanout - 1))
		if j >= len(n.kids) {
			return nil, formatErr(r.end, "index: item %d is missing", m)
		}
		r = n.kids[j].node
	}
	n, err := f.inode(r, nodePage)
	if err != nil {
		return nil, err
	}
	if int(m%fanout) >= len(n.items) {
		return nil, formatErr(r.end, "index: item %d is missing", m)
	}
	return n.items, nil
}

func (f *File) indexItem(e slotEnt, m uint64) (itemEnt, error) {
	p, err := f.page(e, m)
	if err != nil {
		return itemEnt{}, err
	}
	return p[m%fanout], nil
}

// countBefore counts the items of e whose append ends at or before pos.
func (f *File) countBefore(e slotEnt, pos int64) (uint64, error) {
	if e.count == 0 {
		return 0, nil
	}
	if e.count == 1 {
		if e.one.end <= pos {
			return 1, nil
		}
		return 0, nil
	}
	var n uint64
	r := e.root
	for h := levels(e.count) - 1; h > 0; h-- {
		b, err := f.inode(r, nodeBranch)
		if err != nil {
			return 0, err
		}
		j := sort.Search(len(b.kids), func(j int) bool { return b.kids[j].first > pos }) - 1
		if j < 0 {
			return n, nil
		}
		n += uint64(j) << (4 * uint(h))
		r = b.kids[j].node
	}
	p, err := f.inode(r, nodePage)
	if err != nil {
		return 0, err
	}
	return n + uint64(sort.Search(len(p.items), func(j int) bool { return p.items[j].end > pos })), nil
}

// allMarks returns every mark from node r back, oldest first.
func (f *File) allMarks(r nref) ([]mark, error) {
	var chain []*inode
	total := 0
	for !r.none() {
		n, err := f.inode(r, nodeMarks)
		if err != nil {
			return nil, err
		}
		if n.prev.end > r.end || n.prev.end == r.end && n.prev.i >= r.i {
			return nil, formatErr(r.end, "index: removals point forward")
		}
		chain = append(chain, n)
		total += len(n.marks)
		r = n.prev
	}
	out := make([]mark, 0, total)
	for i := len(chain) - 1; i >= 0; i-- {
		out = append(out, chain[i].marks...)
	}
	return out, nil
}

// Writing the index.

// touched is an object with changes since the last index line.
type touched struct {
	typ   *Type
	lists map[int]*touchedList // by slot
}

type touchedList struct {
	tail  *tailList // nil if only the items below changed
	items map[uint64]*touched
}

// indexer builds one index line.
type indexer struct {
	f     *File
	b     []byte
	start int64
	n     uint32
}

// buildIndex returns the index line that belongs after st.
func (f *File) buildIndex(st *state) ([]byte, error) {
	root := &touched{typ: f.current(), lists: map[int]*touchedList{}}
	for path, tl := range st.tail {
		obj, segs := root, segments(path)
		for {
			slot, n := nextList(obj.typ, segs)
			if slot < 0 {
				break
			}
			t := obj.lists[slot]
			if t == nil {
				t = &touchedList{items: map[uint64]*touched{}}
				obj.lists[slot] = t
			}
			if segs = segs[n:]; len(segs) == 0 {
				t.tail = tl
				break
			}
			m, _ := itemNumber(segs[0])
			segs = segs[1:]
			sub := t.items[m]
			if sub == nil {
				sub = &touched{typ: obj.typ.lists[slot].Field.Type, lists: map[int]*touchedList{}}
				t.items[m] = sub
			}
			obj = sub
		}
	}
	w := &indexer{f: f, start: st.size}
	var old nref
	k, prev, jump := uint64(1), int64(0), int64(0)
	if st.tree != nil {
		old, k, prev = st.tree.root(), st.tree.k+1, st.tree.End
		var err error
		if jump, err = f.indexEnd(st.tree, Jump(k)); err != nil {
			return nil, err
		}
	}
	w.b = append(w.b, "##[ index "...)
	w.b = appendUint(w.b, st.version())
	w.b = append(w.b, ' ')
	w.b = appendStamp(w.b, st.ms())
	w.b = append(w.b, " ]##"...)
	w.vlq(k)
	w.line(prev)
	w.line(jump)
	w.line(f.schemaEnd(st.size))
	if _, err := w.object(old, root); err != nil {
		return nil, err
	}
	return append(w.b, '\n'), nil
}

// indexEnd returns where index line k ends, walking back from x.
func (f *File) indexEnd(x *index, k uint64) (int64, error) {
	if k == 0 {
		return 0, nil
	}
	for x.k > k {
		next := x.prev
		if Jump(x.k) >= k {
			next = x.jump
		}
		var err error
		if x, err = f.head(next); err != nil { // only k and the links are needed
			return 0, err
		}
	}
	return x.End, nil
}

func (w *indexer) vlq(v uint64) { w.b = AppendVLQ(w.b, v) }

func (w *indexer) line(end int64) {
	if end == 0 {
		w.vlq(0)
		return
	}
	w.vlq(uint64(w.start - end + 1))
}

func (w *indexer) ptr(r nref) {
	w.vlq(uint64(r.i))
	if !r.none() {
		w.line(r.end) // 0 for a node of this line
	}
}

func (w *indexer) place(p, before int64) int64 {
	if before == 0 {
		w.vlq(uint64(w.start - p))
	} else {
		w.vlq(uint64(p - before))
	}
	return p
}

func (w *indexer) node() nref {
	w.n++
	return nref{0, w.n}
}

func (w *indexer) object(old nref, t *touched) (nref, error) {
	var slots []slotEnt
	if !old.none() {
		n, err := w.f.inode(old, nodeObject)
		if err != nil {
			return nref{}, err
		}
		slots = append(slots, n.slots...)
	}
	for _, slot := range sortedKeys(t.lists) {
		i := sort.Search(len(slots), func(i int) bool { return slots[i].slot >= slot })
		if i == len(slots) || slots[i].slot != slot {
			slots = append(slots, slotEnt{})
			copy(slots[i+1:], slots[i:])
			slots[i] = slotEnt{slot: slot}
		}
		e, err := w.list(slots[i], t.typ.lists[slot].Field, t.lists[slot])
		if err != nil {
			return nref{}, err
		}
		slots[i] = e
	}
	w.vlq(uint64(nodeObject))
	w.vlq(uint64(len(slots)))
	before := -1
	for _, e := range slots {
		w.vlq(uint64(e.slot - before - 1))
		before = e.slot
		if e.marks.none() {
			w.vlq(2 * e.count)
		} else {
			w.vlq(2*e.count + 1)
			w.ptr(e.marks)
		}
		if e.count == 1 {
			w.place(e.one.end, 0)
			w.ptr(e.one.node)
		} else {
			w.ptr(e.root)
		}
	}
	return w.node(), nil
}

type itemChange struct {
	m uint64
	itemEnt
}

func (w *indexer) list(e slotEnt, f *Field, t *touchedList) (slotEnt, error) {
	var changes []itemChange
	count := e.count
	var ends []int64
	if t.tail != nil {
		ends = t.tail.ends
		count += uint64(len(ends))
	}
	for _, m := range sortedKeys(t.items) {
		if m >= e.count {
			break
		}
		it, err := w.f.indexItem(e, m)
		if err != nil {
			return e, err
		}
		if it.node, err = w.object(it.node, t.items[m]); err != nil {
			return e, err
		}
		changes = append(changes, itemChange{m, it})
	}
	for i, end := range ends {
		c := itemChange{e.count + uint64(i), itemEnt{end: end}}
		if sub := t.items[c.m]; sub != nil {
			var err error
			if c.node, err = w.object(nref{}, sub); err != nil {
				return e, err
			}
		}
		changes = append(changes, c)
	}
	if t.tail != nil && len(t.tail.marks) > 0 {
		marks, prev := t.tail.marks, e.marks
		if !prev.none() {
			// Fill the last node up before starting another.
			n, err := w.f.inode(prev, nodeMarks)
			if err != nil {
				return e, err
			}
			if len(n.marks) < 4*fanout {
				marks, prev = append(append([]mark(nil), n.marks...), marks...), n.prev
			}
		}
		w.vlq(uint64(nodeMarks))
		w.ptr(prev)
		w.vlq(uint64(len(marks)))
		var p int64
		for _, k := range marks {
			w.vlq(k.m)
			p = w.place(k.end, p)
		}
		e.marks = w.node()
	}
	if len(changes) == 0 {
		return e, nil
	}
	if count == 1 {
		e.count, e.one = 1, changes[0].itemEnt
		return e, nil
	}
	oldH := -1
	if e.count == 1 && changes[0].m != 0 {
		changes = append([]itemChange{{0, e.one}}, changes...)
	} else if e.count > 1 {
		oldH = levels(e.count) - 1
	}
	r, err := w.trie(levels(count)-1, e.root, oldH, 0, changes)
	if err != nil {
		return e, err
	}
	return slotEnt{slot: e.slot, count: count, marks: e.marks, root: r}, nil
}

// trie writes the node of height h whose first item is lo, and those below it,
// with the changes applied. old is the node it replaces, of height oldH, or -1
// for none. When a list outgrows its root, the old root is lower than h and
// becomes the first child.
func (w *indexer) trie(h int, old nref, oldH int, lo uint64, changes []itemChange) (nref, error) {
	if h == 0 {
		var items []itemEnt
		if oldH == 0 {
			n, err := w.f.inode(old, nodePage)
			if err != nil {
				return nref{}, err
			}
			items = append(items, n.items...)
		}
		for _, c := range changes {
			if j := int(c.m - lo); j < len(items) {
				items[j] = c.itemEnt
			} else {
				items = append(items, c.itemEnt)
			}
		}
		w.vlq(uint64(nodePage))
		w.vlq(uint64(len(items)))
		var p int64
		for _, it := range items {
			p = w.place(it.end, p)
			w.ptr(it.node)
		}
		return w.node(), nil
	}
	var kids []kidEnt
	kidH := h - 1
	switch {
	case oldH == h:
		n, err := w.f.inode(old, nodeBranch)
		if err != nil {
			return nref{}, err
		}
		kids = append(kids, n.kids...)
	case oldH >= 0:
		first, err := w.firstItem(old, oldH)
		if err != nil {
			return nref{}, err
		}
		kids, kidH = []kidEnt{{first, old}}, oldH
	}
	span := uint64(1) << (4 * uint(h))
	for len(changes) > 0 {
		j := (changes[0].m - lo) / span
		n := 1
		for n < len(changes) && (changes[n].m-lo)/span == j {
			n++
		}
		k, kh := kidEnt{first: changes[0].end}, -1
		if int(j) < len(kids) {
			k, kh = kids[j], kidH
		} else {
			kids = append(kids, kidEnt{})
		}
		r, err := w.trie(h-1, k.node, kh, lo+j*span, changes[:n])
		if err != nil {
			return nref{}, err
		}
		kids[j] = kidEnt{k.first, r}
		changes = changes[n:]
	}
	w.vlq(uint64(nodeBranch))
	w.vlq(uint64(len(kids)))
	var p int64
	for _, k := range kids {
		p = w.place(k.first, p)
		w.ptr(k.node)
	}
	return w.node(), nil
}

func (w *indexer) firstItem(r nref, h int) (int64, error) {
	if h == 0 {
		n, err := w.f.inode(r, nodePage)
		if err != nil {
			return 0, err
		}
		return n.items[0].end, nil
	}
	n, err := w.f.inode(r, nodeBranch)
	if err != nil {
		return 0, err
	}
	return n.kids[0].first, nil
}

func sortedKeys[K int | uint64, V any](m map[K]V) []K {
	out := make([]K, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}
