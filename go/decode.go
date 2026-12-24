package trak

import (
	"math"
	"reflect"
	"strconv"
	"strings"
	"sync"
)

// Go structs, read from objects and written as them.
//
// A struct field goes with the schema field of the same name, ignoring case, or
// with the one its tag names: `trak:"name"`. `trak:"-"` leaves it out, as does a
// field without a tag that matches nothing. Three tags fill a field from the item
// rather than from its values: `trak:",path"` (a string), `trak:",created"` (an
// Append: its version and time) and `trak:",removed"` (a bool). Writing skips them.
//
// A value goes into a string, []byte, bool, any int, uint or float kind, or a
// pointer to one, which is nil when the value is absent. Writing leaves out a nil
// pointer, and an enum that is "", so that they take their defaults. An object goes into a
// struct, or a pointer to one for opt. A list of values goes into what its
// current value would: its latest item that isn't removed, or its default. Any
// list goes into a *List. Writing leaves lists out; append their items separately.

// Decode fills the struct dst points to from the object, reading its append once.
func (o *Object) Decode(dst any) error {
	rv := reflect.ValueOf(dst)
	if rv.Kind() != reflect.Pointer || rv.IsNil() || rv.Elem().Kind() != reflect.Struct {
		return valueErr("Decode needs a pointer to a struct, not %T", dst)
	}
	d := &decoder{o: o}
	if o.end != 0 {
		r, err := o.v.f.record(o.end)
		if err != nil {
			return err
		}
		if d.body, err = o.v.f.read(r.Start, r.Footer-r.Start); err != nil {
			return err
		}
		d.r = r
	}
	return d.object(o.typ, "", rv.Elem())
}

// Items reads rows lo ≤ i < hi of a list, the items that aren't removed, each
// into a T: a struct as Decode fills it for a list of objects, or a value for a
// list of values.
func Items[T any](l *List, lo, hi uint64) ([]T, error) {
	out := make([]T, 0, min(hi, l.Len())-min(lo, hi, l.Len()))
	err := l.Range(lo, hi, func(m uint64, item any) error {
		var x T
		switch it := item.(type) {
		case *Object:
			if err := it.Decode(&x); err != nil {
				return err
			}
		case Leaf:
			b, err := it.Bytes()
			if err != nil {
				return err
			}
			if err := setLeaf(reflect.ValueOf(&x).Elem(), b, true, it.Path); err != nil {
				return err
			}
		}
		out = append(out, x)
		return nil
	})
	return out, err
}

type decoder struct {
	o    *Object
	r    *record // nil for the root
	body []byte
}

func (d *decoder) object(t *Type, rel string, sv reflect.Value) error {
	o := d.o
	for _, gf := range goFields(sv.Type()) {
		fv, ok := fieldAt(sv, gf.index)
		if !ok {
			continue
		}
		if err := gf.check(fv.Type()); err != nil {
			return err
		}
		switch gf.special {
		case "path":
			p := o.child(strings.TrimSuffix(rel, "."))
			if rel == "" {
				p = o.path
			}
			fv.SetString(p)
			continue
		case "created":
			if d.r != nil {
				fv.Set(reflect.ValueOf(d.r.Append))
			}
			continue
		case "removed":
			fv.SetBool(o.removed)
			continue
		}
		f := fieldNamed(t, gf)
		if f == nil {
			if gf.tagged {
				return valueErr("%s has no field %s%s", o.describe(), rel, gf.name)
			}
			continue
		}
		path := rel + f.Name
		if fv.Type() == listType {
			l, err := o.List(path)
			if err != nil {
				return err
			}
			fv.Set(reflect.ValueOf(l))
			continue
		}
		switch {
		case f.Kind == KindList && f.Item.Kind == KindObject:
			return valueErr("%s is a list of objects: read it into a *trak.List", o.child(path))
		case f.Kind == KindList:
			l, err := o.Value(path)
			if err != nil {
				return err
			}
			b, err := l.Bytes()
			if err != nil {
				return err
			}
			if err := setLeaf(fv, b, l.Present, l.Path); err != nil {
				return err
			}
		case f.Kind == KindObject:
			if fv.Kind() == reflect.Pointer && fv.Type().Elem().Kind() == reflect.Struct {
				if d.r == nil || f.Optional && d.gone(o.prefix+path+".") {
					fv.SetZero()
					continue
				}
				fv.Set(reflect.New(fv.Type().Elem()))
				fv = fv.Elem()
			}
			if fv.Kind() != reflect.Struct {
				return valueErr("%s is an object: it can't go into a %s", o.child(path), fv.Type())
			}
			if err := d.object(f.Type, path+".", fv); err != nil {
				return err
			}
		default:
			var b []byte
			present := false
			if d.r != nil {
				l := o.leafOf(d.r, f, path)
				switch {
				case l.Default:
					b, present = []byte(l.def), true
				case l.Present:
					b, present = d.body[l.off-d.r.Start:l.off-d.r.Start+l.Len], true
				}
			}
			if err := setLeaf(fv, b, present, o.child(path)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (d *decoder) gone(prefix string) bool {
	for _, g := range d.r.gone {
		if strings.HasPrefix(prefix, g) {
			return true
		}
	}
	return false
}

var (
	listType   = reflect.TypeOf((*List)(nil))
	appendType = reflect.TypeOf(Append{})
)

// check checks a special field's type.
func (gf goField) check(t reflect.Type) error {
	ok := true
	switch gf.special {
	case "":
	case "path":
		ok = t.Kind() == reflect.String
	case "created":
		ok = t == appendType
	case "removed":
		ok = t.Kind() == reflect.Bool
	default:
		return valueErr("unknown tag option ,%s", gf.special)
	}
	if !ok {
		return valueErr("a ,%s field can't be a %s", gf.special, t)
	}
	return nil
}

// setLeaf puts a value into fv. An absent value makes it its zero value.
func setLeaf(fv reflect.Value, b []byte, present bool, path string) error {
	if fv.Kind() == reflect.Pointer {
		if !present {
			fv.SetZero()
			return nil
		}
		fv.Set(reflect.New(fv.Type().Elem()))
		fv = fv.Elem()
	}
	if !present {
		fv.SetZero()
		return nil
	}
	s := string(b)
	bad := func() error { return valueErr("%s is %q: it can't go into a %s", path, s, fv.Type()) }
	switch fv.Kind() {
	case reflect.String:
		fv.SetString(s)
	case reflect.Slice:
		if fv.Type().Elem().Kind() != reflect.Uint8 {
			return bad()
		}
		fv.SetBytes(append([]byte{}, b...)) // empty, not nil: nil is absent
	case reflect.Bool:
		switch s {
		case "true":
			fv.SetBool(true)
		case "false":
			fv.SetBool(false)
		default:
			return bad()
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			x, ferr := strconv.ParseFloat(s, 64)
			if ferr != nil || x != math.Trunc(x) || x < -(1<<63) || x >= 1<<63 {
				return bad()
			}
			n = int64(x)
		}
		if fv.OverflowInt(n) {
			return bad()
		}
		fv.SetInt(n)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		n, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			x, ferr := strconv.ParseFloat(s, 64)
			if ferr != nil || x < 0 || x != math.Trunc(x) || x >= 1<<64 {
				return bad()
			}
			n = uint64(x)
		}
		if fv.OverflowUint(n) {
			return bad()
		}
		fv.SetUint(n)
	case reflect.Float32, reflect.Float64:
		x, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return bad()
		}
		fv.SetFloat(x)
	case reflect.Interface:
		if fv.NumMethod() != 0 {
			return bad()
		}
		fv.Set(reflect.ValueOf(s))
	default:
		return bad()
	}
	return nil
}

// structMap turns a struct into the map Append takes, by the schema's names.
func structMap(t *Type, sv reflect.Value, prefix string) (map[string]any, error) {
	m := map[string]any{}
	for _, gf := range goFields(sv.Type()) {
		if gf.special != "" {
			continue
		}
		f := fieldNamed(t, gf)
		if f == nil {
			if gf.tagged {
				return nil, valueErr("there is no field %s%s", prefix, gf.name)
			}
			continue
		}
		fv, err := sv.FieldByIndexErr(gf.index)
		if err != nil {
			continue // in an embedded struct pointer that is nil: absent
		}
		if f.Kind == KindList {
			if !fv.IsZero() {
				return nil, valueErr("%s%s is a list; append its items separately", prefix, f.Name)
			}
			continue
		}
		if fv.Kind() == reflect.Pointer {
			if fv.IsNil() {
				continue
			}
			fv = fv.Elem()
		}
		if f.Kind == KindObject {
			if fv.Kind() != reflect.Struct {
				return nil, valueErr("%s%s needs a struct, not %s", prefix, f.Name, fv.Type())
			}
			sub, err := structMap(f.Type, fv, prefix+f.Name+".")
			if err != nil {
				return nil, err
			}
			m[f.Name] = sub
			continue
		}
		if f.Kind == KindEnum && fv.Kind() == reflect.String && fv.String() == "" {
			continue // never a word: left out, so it takes its default
		}
		m[f.Name] = fv.Interface()
	}
	return m, nil
}

// fieldAt returns a field of a struct being filled, making the embedded struct
// pointers on the way to it.
func fieldAt(sv reflect.Value, index []int) (reflect.Value, bool) {
	for i, x := range index {
		if i > 0 && sv.Kind() == reflect.Pointer {
			if sv.IsNil() {
				if !sv.CanSet() {
					return reflect.Value{}, false // an unexported embedded pointer
				}
				sv.Set(reflect.New(sv.Type().Elem()))
			}
			sv = sv.Elem()
		}
		sv = sv.Field(x)
	}
	return sv, true
}

// asStruct returns v as a struct value, if it is a struct or points to one.
func asStruct(v any) (reflect.Value, bool) {
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.Pointer && !rv.IsNil() {
		rv = rv.Elem()
	}
	return rv, rv.Kind() == reflect.Struct
}

type goField struct {
	index   []int
	name    string // the tag's name, or the Go name
	tagged  bool
	special string // "path", "created" or "removed"
}

var goFieldCache sync.Map // reflect.Type → []goField

func goFields(t reflect.Type) []goField {
	if c, ok := goFieldCache.Load(t); ok {
		return c.([]goField)
	}
	var out []goField
	for _, sf := range reflect.VisibleFields(t) {
		if !sf.IsExported() || sf.Anonymous {
			continue
		}
		gf := goField{index: sf.Index, name: sf.Name}
		if tag, ok := sf.Tag.Lookup("trak"); ok {
			name, opt, _ := strings.Cut(tag, ",")
			if name == "-" && opt == "" {
				continue
			}
			if name != "" {
				gf.name, gf.tagged = name, true
			}
			gf.special = opt
		}
		out = append(out, gf)
	}
	goFieldCache.Store(t, out)
	return out
}

// fieldNamed finds a Go field's schema field: by its tag exactly, otherwise by
// its name in any case.
func fieldNamed(t *Type, gf goField) *Field {
	if gf.tagged {
		return t.Field(gf.name)
	}
	if f := t.Field(gf.name); f != nil {
		return f
	}
	for _, f := range t.Fields {
		if strings.EqualFold(f.Name, gf.name) {
			return f
		}
	}
	return nil
}
