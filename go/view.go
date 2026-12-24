package trak

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// View is the whole tree at one moment. It never changes, so it can be kept and
// shared. Every read of a file goes through one.
type View struct {
	f        *File
	st       *state
	pos      int64 // the end of its last append: items that end after it aren't there yet
	version  uint64
	time     time.Time
	schema   *Schema // the file's newest: old items are read with it
	defaults *Schema // the one whose defaults apply
}

// Latest returns the state now.
func (f *File) Latest() *View {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.viewOf(f.st)
}

// viewOf returns the view at the end of st. Callers hold mu.
func (f *File) viewOf(st *state) *View {
	s := f.schemas[len(f.schemas)-1].s
	v := &View{f: f, st: st, pos: st.size, version: st.version(), schema: s, defaults: s}
	if v.version > 0 {
		v.time = fromMillis(st.ms())
	}
	return v
}

// At returns the state right after a version. Version 0 is the empty file.
func (f *File) At(version uint64) (*View, error) {
	v := f.Latest()
	if version == v.version {
		return v, nil
	}
	v.version, v.pos, v.time = version, firstRecord, time.Time{}
	if version > 0 {
		a, err := f.Record(version)
		if err != nil {
			return nil, err
		}
		v.pos, v.time = a.End, a.Time
	}
	v.defaults = f.schemaFor(v.pos)
	return v, nil
}

// AsOf returns the state at a time: after the last append at or before t.
func (f *File) AsOf(t time.Time) (*View, error) {
	version, err := f.versionAsOf(t)
	if err != nil {
		return nil, err
	}
	return f.At(version)
}

// Version returns the version the view shows.
func (v *View) Version() uint64 { return v.version }

// Time returns when its last append was made, or the zero time at version 0.
func (v *View) Time() time.Time { return v.time }

// Root returns the root object.
func (v *View) Root() *Object {
	o := &Object{v: v, typ: v.schema.Root, item: v.schema.Root}
	if v.st.tree != nil {
		o.node = v.st.tree.root()
	}
	return o
}

// Get resolves a path: an *Object, a *List or a Leaf. The empty path is the root.
func (v *View) Get(path string) (any, error)        { return v.Root().Get(path) }
func (v *View) Object(path string) (*Object, error) { return v.Root().Object(path) }
func (v *View) List(path string) (*List, error)     { return v.Root().List(path) }

// Value returns the leaf at a path. For a list of values it is the current one:
// the latest that isn't removed, or the list's default.
func (v *View) Value(path string) (Leaf, error) { return v.Root().Value(path) }

// Text is Value as a string. An absent value is "".
func (v *View) Text(path string) (string, error) { return v.Root().Text(path) }

// Object is one object of a view: the root, an item, or a nested object.
type Object struct {
	v       *View
	typ     *Type
	path    string // "" for the root
	item    *Type  // the type of the item it is or is nested in, or of the root
	prefix  string // its path inside that item, with a trailing dot
	end     int64  // where the item's append ends, 0 for the root
	node    nref   // the item's lists in the index
	removed bool
}

// Type returns the object's type.
func (o *Object) Type() *Type { return o.typ }

// Path returns the object's path, "" for the root.
func (o *Object) Path() string { return o.path }

// Removed reports whether the item is removed in this view.
func (o *Object) Removed() bool { return o.removed }

// Created describes the append that wrote the object.
func (o *Object) Created() (Append, error) {
	if o.end == 0 {
		return Append{}, notFound("the root has no append of its own")
	}
	r, err := o.v.f.record(o.end)
	if err != nil {
		return Append{}, err
	}
	return r.Append, nil
}

func (o *Object) child(rel string) string {
	if o.path == "" {
		return rel
	}
	return o.path + "." + rel
}

func (o *Object) describe() string {
	if o.path == "" {
		return o.typ.Name
	}
	return o.path
}

// Get resolves a path from this object.
func (o *Object) Get(path string) (any, error) {
	var cur any = o
	segs := segments(path)
	for i := 0; i < len(segs); i++ {
		switch x := cur.(type) {
		case *Object:
			f := x.typ.Field(segs[i])
			switch {
			case f == nil:
				return nil, notFound("%s has no field %s", x.describe(), segs[i])
			case f.Kind == KindObject:
				c := *x
				c.typ, c.path, c.prefix = f.Type, x.child(f.Name), x.prefix+f.Name+"."
				cur = &c
			case f.Kind == KindList:
				l, err := x.list(f)
				if err != nil {
					return nil, err
				}
				cur = l
			default:
				l, err := x.leaf(f)
				if err != nil {
					return nil, err
				}
				cur = l
			}
		case *List:
			m, err := strconv.ParseInt(segs[i], 10, 64)
			if err != nil {
				return nil, notFound("%s needs an item number, not %q", x.path, segs[i])
			}
			if cur, err = x.Item(m); err != nil {
				return nil, err
			}
		default:
			return nil, notFound("%s goes past a value", path)
		}
	}
	return cur, nil
}

// Object resolves a path to an object.
func (o *Object) Object(path string) (*Object, error) {
	x, err := o.Get(path)
	if err != nil {
		return nil, err
	}
	if c, ok := x.(*Object); ok {
		return c, nil
	}
	return nil, notFound("%s is not an object", o.child(path))
}

// List resolves a path to a list.
func (o *Object) List(path string) (*List, error) {
	x, err := o.Get(path)
	if err != nil {
		return nil, err
	}
	if l, ok := x.(*List); ok {
		return l, nil
	}
	return nil, notFound("%s is not a list", o.child(path))
}

// Value resolves a path to a value. See View.Value.
func (o *Object) Value(path string) (Leaf, error) {
	x, err := o.Get(path)
	if err != nil {
		return Leaf{}, err
	}
	switch x := x.(type) {
	case Leaf:
		return x, nil
	case *List:
		if x.field.Item.IsLeaf() {
			return x.current()
		}
	}
	return Leaf{}, notFound("%s is not a value", o.child(path))
}

// Text is Value as a string. An absent value is "".
func (o *Object) Text(path string) (string, error) {
	l, err := o.Value(path)
	if err != nil {
		return "", err
	}
	b, err := l.Bytes()
	return string(b), err
}

func (o *Object) leaf(f *Field) (Leaf, error) {
	r, err := o.v.f.record(o.end)
	if err != nil {
		return Leaf{}, err
	}
	return o.leafOf(r, f, f.Name), nil
}

// leafOf finds a plain leaf, at rel from o, in the item's append.
func (o *Object) leafOf(r *record, f *Field, rel string) Leaf {
	l := Leaf{f: o.v.f, Field: f, Path: o.child(rel)}
	full := o.prefix + rel
	for i := range r.leaves {
		p := &r.leaves[i]
		if p.rel != full {
			continue
		}
		if l.end = r.End; p.present {
			l.Present, l.off, l.Len = true, r.Start+p.off, p.n
		} else if p.field.HasDefault {
			l.setDefault(p.field.Default)
		} else if d, ok := o.v.lateDefault(r, f, full); ok { // it was opt then
			l.setDefault(d)
		}
		return l
	}
	// The append was written before the schema had this field, or its object is
	// absent.
	if i := strings.LastIndexByte(full, '.'); i > 0 && o.v.absent(r, full[:i]) {
		return l
	}
	if d, ok := o.v.lateDefault(r, f, full); ok {
		l.setDefault(d)
	}
	return l
}

// absent reports whether the object at rel in the item that r wrote, or an object
// around it, is an opt one that isn't there: r left it out, or it was new, as an opt,
// in a schema after r. An object that was new without opt is there, and stays so if it
// becomes opt later.
func (v *View) absent(r *record, rel string) bool {
	for _, g := range r.gone {
		if strings.HasPrefix(rel+".", g) {
			return true
		}
	}
	since := v.schemasSince(r.Start)
	if len(since) == 1 {
		return false
	}
	for i := 0; i <= len(rel); i++ {
		if i < len(rel) && rel[i] != '.' {
			continue
		}
		for n, at := range since {
			if f := at.s.Field(r.Path + "." + rel[:i]); f != nil {
				if n > 0 && f.Optional {
					return true
				}
				break
			}
		}
	}
	return false
}

// lateDefault returns the default of a value that the item's append, r, says nothing
// about: the newest schema's, or that of the last one after the append that had one,
// so that dropping a default takes nothing from the items that had it. f is the
// newest schema's field, and rel its path from the item.
func (v *View) lateDefault(r *record, f *Field, rel string) (string, bool) {
	if f.HasDefault {
		return f.Default, true
	}
	later := v.schemasSince(r.Start)[1:]
	for i := len(later) - 1; i >= 0; i-- {
		if f := later[i].s.Field(r.Path + "." + rel); f != nil && f.HasDefault {
			return f.Default, true
		}
	}
	return "", false
}

// schemasSince returns the schema in force at pos and those after it, up to the
// view's newest.
func (v *View) schemasSince(pos int64) []schemaAt {
	v.f.mu.Lock()
	all := v.f.schemas
	v.f.mu.Unlock()
	for len(all) > 1 && all[len(all)-1].s != v.schema {
		all = all[:len(all)-1]
	}
	i := len(all) - 1
	for i > 0 && all[i].end > pos {
		i--
	}
	return all[i:]
}

// Leaves returns the object's plain values, nested objects' included, in schema
// order. Absent ones are there, with Present unset.
func (o *Object) Leaves() ([]Leaf, error) {
	if o.end == 0 {
		return nil, nil // the root has none
	}
	r, err := o.v.f.record(o.end)
	if err != nil {
		return nil, err
	}
	var out []Leaf
	var walk func(t *Type, rel string)
	walk = func(t *Type, rel string) {
		for _, f := range t.Fields {
			if f.IsLeaf() {
				out = append(out, o.leafOf(r, f, rel+f.Name))
			} else if f.Kind == KindObject {
				walk(f.Type, rel+f.Name+".")
			}
		}
	}
	walk(o.typ, "")
	return out, nil
}

// Values returns the object's plain values that are present, by their path from
// it. It reads them all at once.
func (o *Object) Values() (map[string]string, error) {
	leaves, err := o.Leaves()
	if err != nil || len(leaves) == 0 {
		return map[string]string{}, err
	}
	r, err := o.v.f.record(o.end)
	if err != nil {
		return nil, err
	}
	body, err := o.v.f.read(r.Start, r.Footer-r.Start)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(leaves))
	skip := len(o.child(""))
	if o.path == "" {
		skip = 0
	}
	for _, l := range leaves {
		switch {
		case l.Default:
			out[l.Path[skip:]] = l.def
		case l.Present:
			out[l.Path[skip:]] = string(body[l.off-r.Start : l.off-r.Start+l.Len])
		}
	}
	return out, nil
}

// List is one list of a view.
type List struct {
	v       *View
	field   *Field
	path    string
	e       slotEnt // its entry in the index
	indexed uint64  // how many of its items in the index are in this view
	ends    []int64 // the items after the index
	removed []uint64
}

func (o *Object) list(f *Field) (*List, error) {
	v := o.v
	l := &List{v: v, field: f, path: o.child(f.Name)}
	var err error
	if l.e, err = v.f.slotAt(o.node, o.item.slot(o.prefix+f.Name)); err != nil {
		return nil, err
	}
	l.indexed = l.e.count
	if v.st.tree != nil && v.pos < v.st.tree.Start {
		if l.indexed, err = v.f.countBefore(l.e, v.pos); err != nil {
			return nil, err
		}
	}
	v.f.mu.Lock()
	defer v.f.mu.Unlock()
	var marks []mark
	if tl := v.st.tail[l.path]; tl != nil {
		l.ends, marks = tl.ends, tl.marks
		for len(l.ends) > 0 && l.ends[len(l.ends)-1] > v.pos {
			l.ends = l.ends[:len(l.ends)-1]
		}
	}
	if l.removed, err = v.f.removedItems(v.st, l.path, l.e.marks, marks, v.pos); err != nil {
		return nil, err
	}
	if n := len(l.removed); n > 0 && l.removed[n-1] >= l.Count() {
		return nil, formatErr(v.pos, "index: %s has no item %d to remove", l.path, l.removed[n-1])
	}
	return l, nil
}

// Field returns the list's field.
func (l *List) Field() *Field { return l.field }

// Path returns the list's path.
func (l *List) Path() string { return l.path }

// Count returns how many items were ever added: the next item's number.
func (l *List) Count() uint64 { return l.indexed + uint64(len(l.ends)) }

// Len returns the number of items, without the removed ones.
func (l *List) Len() uint64 { return l.Count() - uint64(len(l.removed)) }

// Removed reports whether item m is removed.
func (l *List) Removed(m uint64) bool { return contains(l.removed, m) }

// Number returns the item number of a row: the row-th item that isn't removed.
func (l *List) Number(row uint64) uint64 {
	// The answer is row + r, where r removed items come before it.
	lo, hi := 0, len(l.removed)
	for lo < hi {
		if mid := (lo + hi) / 2; l.removed[mid]-uint64(mid) <= row {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return row + uint64(lo)
}

// After returns the row of the first item appended after the given version, so
// that rows After to Len are the items written since then. It is Len if there
// are none. It reads only the index, not the items, whatever the list's size.
func (l *List) After(version uint64) (uint64, error) {
	if version >= l.v.version {
		return l.Len(), nil
	}
	if version == 0 {
		return 0, nil
	}
	a, err := l.v.f.Record(version)
	if err != nil {
		return 0, err
	}
	m, err := l.v.f.countBefore(l.e, a.End) // items in the index up to it
	if err != nil {
		return 0, err
	}
	m = min(m, l.indexed)
	m += uint64(sort.Search(len(l.ends), func(i int) bool { return l.ends[i] > a.End }))
	return m - uint64(sort.Search(len(l.removed), func(i int) bool { return l.removed[i] >= m })), nil
}

// Item returns item m: an *Object or a Leaf. Removed items are there too. A
// negative m counts back from the last item that isn't removed.
func (l *List) Item(m int64) (any, error) {
	if m < 0 {
		if uint64(-m) > l.Len() {
			return nil, notFound("item %d of %s, which has %d", m, l.path, l.Len())
		}
		m = int64(l.Number(l.Len() - uint64(-m)))
	}
	if uint64(m) >= l.Count() {
		return nil, notFound("item %d of %s, which has %d", m, l.path, l.Count())
	}
	it, err := l.entry(uint64(m), nil)
	if err != nil {
		return nil, err
	}
	return l.itemAt(uint64(m), it)
}

// entry finds item m. page, if given, keeps the last index page read.
func (l *List) entry(m uint64, page *cachedPage) (itemEnt, error) {
	if m >= l.indexed {
		if m >= l.Count() {
			return itemEnt{}, formatErr(l.v.pos, "index: %s has no item %d", l.path, m)
		}
		return itemEnt{end: l.ends[m-l.indexed]}, nil
	}
	if page == nil {
		return l.v.f.indexItem(l.e, m)
	}
	if page.items == nil || page.n != m/fanout {
		items, err := l.v.f.page(l.e, m)
		if err != nil {
			return itemEnt{}, err
		}
		page.n, page.items = m/fanout, items
	}
	if m%fanout >= uint64(len(page.items)) {
		return itemEnt{}, formatErr(l.v.pos, "index: item %d of %s is missing", m, l.path)
	}
	return page.items[m%fanout], nil
}

type cachedPage struct {
	n     uint64
	items []itemEnt
}

func (l *List) itemAt(m uint64, it itemEnt) (any, error) {
	path := l.path + "." + strconv.FormatUint(m, 10)
	if l.field.Item.Kind == KindObject {
		t := l.field.Item.Type
		return &Object{v: l.v, typ: t, item: t, path: path, end: it.end, node: it.node, removed: l.Removed(m)}, nil
	}
	r, err := l.v.f.record(it.end)
	if err != nil {
		return nil, err
	}
	if len(r.leaves) != 1 {
		return nil, formatErr(r.Footer, "%s should be a value", path)
	}
	p := r.leaves[0]
	return Leaf{f: l.v.f, Field: l.field.Item, Path: path, Present: true, off: r.Start + p.off, Len: p.n, end: r.End}, nil
}

// Range calls fn for rows lo ≤ i < hi: the items that aren't removed, in order. m
// is the item's number.
func (l *List) Range(lo, hi uint64, fn func(m uint64, item any) error) error {
	if hi = min(hi, l.Len()); lo >= hi {
		return nil
	}
	m := l.Number(lo)
	next := rank(l.removed, m) // the next removed item to step over
	return l.walk(hi-lo, fn, func() uint64 {
		for next < len(l.removed) && l.removed[next] == m {
			m++
			next++
		}
		m++
		return m - 1
	})
}

// RangeAll calls fn for items lo ≤ m < hi, removed ones included.
func (l *List) RangeAll(lo, hi uint64, fn func(m uint64, item any) error) error {
	if hi = min(hi, l.Count()); lo >= hi {
		return nil
	}
	m := lo
	return l.walk(hi-lo, fn, func() uint64 { m++; return m - 1 })
}

func (l *List) walk(n uint64, fn func(m uint64, item any) error, next func() uint64) error {
	var page cachedPage
	for ; n > 0; n-- {
		m := next()
		it, err := l.entry(m, &page)
		if err != nil {
			return err
		}
		item, err := l.itemAt(m, it)
		if err != nil {
			return err
		}
		if err := fn(m, item); err != nil {
			return err
		}
	}
	return nil
}

// current returns a list of values' current one, or its default.
func (l *List) current() (Leaf, error) {
	if l.Len() > 0 {
		x, err := l.Item(-1)
		if err != nil {
			return Leaf{}, err
		}
		return x.(Leaf), nil
	}
	leaf := Leaf{f: l.v.f, Field: l.field.Item, Path: l.path}
	f := l.v.defaults.Field(l.path)
	if f == nil {
		f = l.field // newer than this moment
	}
	if f.HasDefault {
		leaf.setDefault(f.Default)
	}
	return leaf, nil
}

// Leaf is one value.
type Leaf struct {
	f       *File
	Field   *Field
	Path    string
	Present bool  // false: an opt left out, or a list with no items and no default
	Default bool  // nothing was written, so it is the schema's default; the writer leaves out a value equal to it
	Len     int64 // in bytes

	off int64
	end int64 // the append that wrote it
	def string
}

func (l *Leaf) setDefault(s string) {
	l.Present, l.Default, l.def, l.Len = true, true, s, int64(len(s))
}

// Bytes reads the value, nil if it's absent.
func (l Leaf) Bytes() ([]byte, error) { return l.Head(int(l.Len)) }

// Head reads at most the first n bytes of the value.
func (l Leaf) Head(n int) ([]byte, error) {
	n = int(min(int64(max(n, 0)), l.Len))
	switch {
	case !l.Present:
		return nil, nil
	case l.Default:
		return []byte(l.def[:n]), nil
	}
	return l.f.read(l.off, int64(n))
}

// String reads the value as a string, "" if it's absent or can't be read.
func (l Leaf) String() string {
	b, _ := l.Bytes()
	return string(b)
}

// Num reads the value as a number.
func (l Leaf) Num() (float64, error) {
	if !l.Present {
		return 0, notFound("%s is absent", l.Path)
	}
	b, err := l.Bytes()
	if err != nil {
		return 0, err
	}
	return strconv.ParseFloat(string(b), 64)
}

// Bool reads a bool, or any value that is true or false.
func (l Leaf) Bool() (bool, error) {
	if !l.Present {
		return false, notFound("%s is absent", l.Path)
	}
	b, err := l.Head(6)
	if err != nil {
		return false, err
	}
	switch string(b) {
	case "true":
		return true, nil
	case "false":
		return false, nil
	}
	return false, valueErr("%s is %q, not true or false", l.Path, b)
}

// Created describes the append that wrote the value.
func (l Leaf) Created() (Append, error) {
	if l.end == 0 {
		return Append{}, notFound("%s was never written", l.Path)
	}
	r, err := l.f.record(l.end)
	if err != nil {
		return Append{}, err
	}
	return r.Append, nil
}

// Dump returns a value as plain data, for tests and tools: an object is a map of
// its fields, a list a slice of its items without the removed ones, a leaf its
// string, or nil if absent.
func Dump(x any) (any, error) {
	switch x := x.(type) {
	case Leaf:
		if !x.Present {
			return nil, nil
		}
		b, err := x.Bytes()
		return string(b), err
	case *List:
		out := []any{}
		err := x.Range(0, x.Len(), func(_ uint64, item any) error {
			d, err := Dump(item)
			out = append(out, d)
			return err
		})
		return out, err
	case *Object:
		out := map[string]any{}
		for _, f := range x.typ.Fields {
			c, err := x.Get(f.Name)
			if err != nil {
				return nil, err
			}
			if out[f.Name], err = Dump(c); err != nil {
				return nil, err
			}
		}
		return out, nil
	}
	return nil, fmt.Errorf("trak: can't dump a %T", x)
}
