// Package convert rewrites a trak 1.2 file as trak 2.0. Every append keeps its
// path and time. Plain values of the 1.2 root become lists of one item, since the
// 2.0 root holds only lists.
package convert

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	trak "github.com/desx/trak/go"
)

// Result says what a conversion did.
type Result struct {
	Appends uint64 // written to the new file
	Torn    int64  // bytes of an unfinished append at the end of the old file, left out
}

// Version names what File makes. Change it whenever File writes something else for
// the same 1.2 file, so that copies kept by an earlier one, as trak serve keeps them,
// are made again.
const Version = 1

// File converts the 1.2 file old to a new file. It refuses a file that is damaged
// before its end, rather than leave out the appends after the damage.
func File(old, name string) (Result, error) {
	n, torn, err := file(old, name)
	return Result{n, torn}, err
}

func file(old, name string) (n uint64, torn int64, err error) {
	in, err := os.Open(old)
	if err != nil {
		return 0, 0, err
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil {
		return 0, 0, err
	}
	if _, err := os.Stat(name); err == nil {
		return 0, 0, fmt.Errorf("%s exists", name)
	}
	r := &reader{in: &blocks{in: in, size: st.Size()}, size: st.Size()}
	if err := r.header(); err != nil {
		return 0, 0, err
	}
	if err := r.walk(); err != nil {
		return 0, 0, err
	}
	now := time.Time{}
	w, err := trak.OpenWriter(name, r.schema, &trak.Options{Now: func() time.Time { return now }})
	if err != nil {
		return 0, 0, err
	}
	err = w.Bulk(func() error {
		for i := len(r.ends) - 1; i >= 0; i-- {
			if err := r.copy(w, r.ends[i]); err != nil {
				return err
			}
		}
		return nil
	})
	n = w.Version()
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(name)
	}
	return n, r.size - r.ends[0], err
}

// blocks reads a file in large blocks and keeps the last two, so walking a
// file back in small steps costs few reads.
type blocks struct {
	in   io.ReaderAt
	size int64
	kept [2]struct {
		at int64
		b  []byte
	}
	old int // the one to replace next
}

const blockSize = 1 << 20

func (c *blocks) ReadAt(p []byte, off int64) (int, error) {
	if len(p) > blockSize {
		return c.in.ReadAt(p, off)
	}
	n := 0
	for n < len(p) {
		if off+int64(n) >= c.size {
			return n, io.EOF
		}
		b, err := c.block((off + int64(n)) / blockSize * blockSize)
		if err != nil {
			return n, err
		}
		n += copy(p[n:], b[(off+int64(n))%blockSize:])
	}
	return n, nil
}

func (c *blocks) block(at int64) ([]byte, error) {
	for i := range c.kept {
		if k := &c.kept[i]; k.b != nil && k.at == at {
			c.old = 1 - i
			return k.b, nil
		}
	}
	k := &c.kept[c.old]
	c.old = 1 - c.old
	if k.b == nil {
		k.b = make([]byte, 0, blockSize)
	}
	k.at, k.b = at, k.b[:min(blockSize, c.size-at)]
	if n, err := c.in.ReadAt(k.b, at); n < len(k.b) {
		k.b = nil
		if err == nil || err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return nil, err
	}
	return k.b, nil
}

type reader struct {
	in     io.ReaderAt
	size   int64
	start  int64  // where the first append starts
	schema string // translated
	leaves []rootLeaf
	ends   []int64 // of every append, last first
}

type footer struct {
	start, body int64
	path        string
	version     uint64
	time        time.Time
	vals        []uint64 // from the leaf lengths on
}

func (r *reader) header() error {
	head, err := r.read(0, min(r.size, 64<<10))
	if err != nil {
		return err
	}
	lines := bytes.SplitN(head, []byte("\n"), 3)
	if len(lines) < 3 || !bytes.HasPrefix(lines[0], []byte("trak 1.")) {
		return fmt.Errorf("not a trak 1.2 file")
	}
	if v := string(lines[0]); v == "trak 1.0" || v == "trak 1.1" {
		return fmt.Errorf("%s is an older format; docs/MIGRATING.md says how to move it", v)
	}
	const tag = "##[ schema ]##"
	if !bytes.HasPrefix(lines[1], []byte(tag)) {
		return fmt.Errorf("no schema header")
	}
	vals, err := trak.DecodeVLQs(lines[1][len(tag):], 0)
	if err != nil {
		return err
	}
	at := int64(len(lines[0]) + len(lines[1]) + 2)
	if len(vals) < 3 || vals[0] > uint64(r.size-at) {
		return fmt.Errorf("bad schema header")
	}
	text, err := r.read(at, int64(vals[0]))
	if err != nil {
		return err
	}
	r.start = at + int64(vals[0])
	r.schema, r.leaves, err = Schema(string(text))
	return err
}

func (r *reader) read(off, n int64) ([]byte, error) {
	b := make([]byte, n)
	if m, err := r.in.ReadAt(b, off); int64(m) < n {
		if err == nil || err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return nil, err
	}
	return b, nil
}

// walk finds where every append ends, from the last back. It skips a torn append at
// the end, and refuses a file with whole appends after the last one that follows
// from the start: those would be lost.
func (r *reader) walk() error {
	dead := map[int64]bool{}
	var after *footer // the skipped append with the latest version
	chunk := int64(blockSize)
	for hi := r.size; hi > r.start; {
		lo := max(hi-chunk, r.start)
		b, err := r.read(lo, hi-lo)
		if err != nil {
			return err
		}
		e := bytes.LastIndexByte(b, '\n') + 1
		if e == 0 {
			hi = lo
			continue
		}
		for e > 0 {
			s := bytes.LastIndexByte(b[:e-1], '\n') + 1
			if s == 0 && lo > r.start {
				break // the line may start before this piece
			}
			end := lo + int64(e)
			if bytes.HasPrefix(b[s:e], []byte("==[ ")) {
				f, err := r.parse(b[s:e], end)
				switch {
				case err != nil && end == r.size:
					return fmt.Errorf("the last append is damaged: %w", err) // a whole line isn't torn
				case err != nil:
				case !dead[end] && r.chain(end, dead):
					if after != nil && after.version > f.version {
						return fmt.Errorf("the file is damaged at byte %d, after version %d: version %d follows at byte %d", end, f.version, after.version, after.start)
					}
					return nil
				case after == nil || f.version > after.version:
					after = f
				}
			}
			e = s
		}
		if e == len(b) && lo > r.start {
			chunk *= 4 // one line fills the piece
			continue
		}
		hi = lo + int64(e)
	}
	if after != nil {
		return fmt.Errorf("the file is damaged near its start: version %d is at byte %d, and nothing leads to it", after.version, after.start)
	}
	return fmt.Errorf("no appends found")
}

// chain follows the appends back from end, and reports whether they reach the
// schema. If they don't, it adds their ends to dead: no chain through them does.
func (r *reader) chain(end int64, dead map[int64]bool) bool {
	r.ends = r.ends[:0]
	var after uint64
	for end > r.start && !dead[end] {
		f, err := r.footer(end)
		if err != nil || after != 0 && f.version != after-1 {
			break
		}
		r.ends = append(r.ends, end)
		after, end = f.version, f.body
	}
	if end == r.start && after == 1 {
		return true
	}
	for _, e := range r.ends {
		dead[e] = true
	}
	return false
}

func (r *reader) footer(end int64) (*footer, error) {
	for n := int64(4 << 10); ; n *= 8 {
		lo := max(end-n, r.start)
		b, err := r.read(lo, end-lo)
		if err != nil {
			return nil, err
		}
		i := bytes.LastIndexByte(b[:len(b)-1], '\n')
		if i < 0 && lo > r.start && n < 64<<20 {
			continue
		}
		return r.parse(b[i+1:], end)
	}
}

func (r *reader) parse(line []byte, end int64) (*footer, error) {
	start := end - int64(len(line))
	bad := fmt.Errorf("no footer at byte %d", start)
	i := bytes.Index(line, []byte(" ]=="))
	if !bytes.HasPrefix(line, []byte("==[ ")) || i < 4 {
		return nil, bad
	}
	head := strings.Split(string(line[4:i]), " ")
	if len(head) != 3 {
		return nil, bad
	}
	f := &footer{start: start, path: head[0]}
	var err error
	if f.version, err = strconv.ParseUint(head[1], 10, 64); err != nil {
		return nil, bad
	}
	if f.time, err = trak.ParseTimestamp(head[2]); err != nil {
		return nil, bad
	}
	vals, err := trak.DecodeVLQs(line[i+4:len(line)-1], start+int64(i)+4)
	if err != nil {
		return nil, err
	}
	// The body length, the version jump, the extensions, then the leaf lengths.
	if len(vals) < 3 || vals[0] > uint64(start-r.start) || vals[2] > uint64(len(vals)-3) {
		return nil, bad
	}
	f.body = start - int64(vals[0])
	f.vals = vals[3+vals[2]:]
	return f, nil
}

// copy appends one 1.2 append to the new file.
func (r *reader) copy(w *trak.Writer, end int64) error {
	f, err := r.footer(end)
	if err != nil {
		return err
	}
	body, err := r.read(f.body, f.start-f.body)
	if err != nil {
		return err
	}
	b := &body12{f: f, body: body}
	if f.version == 1 {
		for _, l := range r.leaves {
			if v, ok := b.leaf(l.path, l.text, l.opt); ok {
				if _, err := w.AppendAt(l.path, v, f.time); err != nil {
					return err
				}
			}
		}
		return b.err
	}
	dot := strings.LastIndexByte(f.path, '.')
	if dot < 0 {
		return fmt.Errorf("version %d: bad path %q", f.version, f.path)
	}
	list := f.path[:dot]
	fld := w.Schema().Field(list)
	if fld == nil || fld.Kind != trak.KindList {
		return fmt.Errorf("version %d: %s is not a list", f.version, list)
	}
	var val any
	if fld.Item.Kind == trak.KindObject {
		val = b.object(fld.Item.Type, "")
	} else {
		val, _ = b.leaf(fld.Name, fld.Item.Kind == trak.KindText, false)
	}
	if b.err != nil {
		return fmt.Errorf("version %d: %w", f.version, b.err)
	}
	a, err := w.AppendAt(list, val, f.time)
	if err == nil && a.Path != f.path {
		err = fmt.Errorf("it became %s", a.Path)
	}
	if err != nil {
		return fmt.Errorf("version %d (%s): %w", f.version, f.path, err)
	}
	return nil
}

// body12 reads the leaves of a 1.2 body in order.
type body12 struct {
	f    *footer
	body []byte
	i    int
	off  int
	err  error
}

func (b *body12) next() uint64 {
	if b.i >= len(b.f.vals) {
		b.err = fmt.Errorf("the footer ends early")
		return 0
	}
	b.i++
	return b.f.vals[b.i-1]
}

func (b *body12) leaf(rel string, text, opt bool) ([]byte, bool) {
	if opt && b.next() == 0 {
		return nil, false
	}
	n := b.next()
	open, close := len(rel)+2, 1
	if text {
		open, close = len(rel)+9, len(rel)+11
	}
	if b.err != nil || n > uint64(len(b.body)) || b.off+open+int(n)+close > len(b.body) {
		b.err = fmt.Errorf("the lengths don't fit the body")
		return nil, false
	}
	v := b.body[b.off+open : b.off+open+int(n)]
	b.off += open + int(n) + close
	return v, true
}

func (b *body12) object(t *trak.Type, prefix string) map[string]any {
	out := map[string]any{}
	for _, f := range t.Fields {
		rel := prefix + f.Name
		switch {
		case f.IsLeaf():
			if v, ok := b.leaf(rel, f.Kind == trak.KindText, f.Optional); ok {
				out[f.Name] = v
			}
		case f.Kind == trak.KindObject:
			if f.Optional && b.next() == 0 {
				continue
			}
			out[f.Name] = b.object(f.Type, rel+".")
		}
	}
	return out
}

// rootLeaf is a plain value of the 1.2 root.
type rootLeaf struct {
	path      string
	text, opt bool
}

// Schema translates a 1.2 schema to 2.0, keeping its layout and comments. It
// also returns the root's plain values, which became lists.
func Schema(src string) (string, []rootLeaf, error) {
	t := &translator{in: bufio.NewReader(strings.NewReader(src))}
	for {
		t.space()
		kw := t.word()
		if kw == "" {
			break
		}
		t.out.WriteString(kw)
		t.space()
		t.out.WriteString(typeName(t.word()))
		t.space()
		t.out.WriteString(t.braces(kw == "root", ""))
	}
	if c := t.peek(); c != 0 && t.err == nil {
		t.err = fmt.Errorf("unexpected %q", c)
	}
	if t.err != nil {
		return "", nil, fmt.Errorf("the 1.2 schema: %w", t.err)
	}
	return t.out.String(), t.leaves, nil
}

type translator struct {
	in     *bufio.Reader
	out    strings.Builder
	leaves []rootLeaf
	err    error
}

func (t *translator) peek() byte {
	b, _ := t.in.Peek(1)
	if len(b) == 0 {
		return 0
	}
	return b[0]
}

func (t *translator) take() byte {
	c, _ := t.in.ReadByte()
	return c
}

func (t *translator) space() { t.out.WriteString(t.blank()) }

// blank takes white space and comments.
func (t *translator) blank() string {
	var b strings.Builder
	for {
		switch c := t.peek(); c {
		case ' ', '\t', '\r', '\n':
			b.WriteByte(t.take())
		case '#':
			s, _ := t.in.ReadString('\n')
			b.WriteString(s)
		default:
			return b.String()
		}
	}
}

func (t *translator) word() string {
	var b strings.Builder
	for {
		c := t.peek()
		if c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
			b.WriteByte(t.take())
			continue
		}
		return b.String()
	}
}

func (t *translator) expect(c byte) bool {
	if got := t.take(); got != c {
		if t.err == nil {
			t.err = fmt.Errorf("expected %q, found %q", c, got)
		}
		return false
	}
	return true
}

// typeName renames types whose names 2.0 took.
func typeName(s string) string {
	if s == "text" || s == "list" || s == "opt" {
		return s + "_"
	}
	return s
}

func (t *translator) braces(root bool, prefix string) string {
	var b strings.Builder
	if !t.expect('{') {
		return ""
	}
	b.WriteByte('{')
	for t.err == nil {
		b.WriteString(t.blank())
		if t.peek() == '}' {
			t.take()
			b.WriteByte('}')
			break
		}
		name := t.word()
		b.WriteString(name + t.blank())
		if name == "" || !t.expect(':') {
			t.err = fmt.Errorf("expected a field")
			break
		}
		b.WriteString(":" + t.blank() + t.typ(root, prefix+name))
		b.WriteString(t.blank())
		if t.peek() == ',' {
			b.WriteByte(t.take())
		}
	}
	return b.String()
}

func (t *translator) typ(root bool, path string) string {
	var s string
	leaf := true
	switch c := t.peek(); c {
	case '|':
		t.take()
		t.word()
		s = "text"
	case '{':
		s, leaf = t.braces(root, path+"."), false
	default:
		switch w := t.word(); w {
		case "event":
			t.blank()
			return "list(" + t.typ(false, path) + ")"
		case "enum":
			t.blank()
			arg, _ := t.in.ReadString(')')
			s = "enum" + arg
		case "str", "num", "path":
			s = w
		default:
			s, leaf = typeName(w), false
		}
	}
	opt := t.peek() == '?'
	if opt {
		t.take()
	}
	if root && leaf {
		t.leaves = append(t.leaves, rootLeaf{path, s == "text", opt})
		return "list(" + s + ")"
	}
	if opt {
		return "opt(" + s + ")"
	}
	return s
}
