package trak

import (
	"fmt"
	"strings"
)

// Kind is what a field holds (SPEC §1).
type Kind uint8

const (
	KindStr    Kind = iota // str: one line of text
	KindText               // text: written as a block
	KindNum                // num
	KindEnum               // enum(a, b, …)
	KindPath               // path
	KindObject             // a nested object, named or inline
	KindList               // list(T)
)

func (k Kind) String() string {
	return [...]string{"str", "text", "num", "enum", "path", "object", "list"}[k]
}

// Field is one member of an object type.
type Field struct {
	Name       string
	Desc       string
	Kind       Kind
	Optional   bool     // opt(T)
	Words      []string // enum words
	Bool       bool     // bool: an enum of false and true
	Type       *Type    // an object: its type; a list of objects: the item type
	Item       *Field   // a list: the item, named like the list
	HasDefault bool     // a leaf, or a list of leaves, with a default
	Default    string
}

// IsLeaf reports whether the field holds a single value.
func (f *Field) IsLeaf() bool { return f.Kind < KindObject }

// Type is an object type. Inline objects have an empty Name.
type Type struct {
	Name   string
	Desc   string
	Fields []*Field

	lists []ListRef // in slot order: a list's place here is its slot in the index
}

// ListRef is a list an object holds, directly or in a nested object.
type ListRef struct {
	Rel   string // its path from the object, such as "watchdog.w1"
	Field *Field
}

// Field returns the named field, or nil.
func (t *Type) Field(name string) *Field {
	for _, f := range t.Fields {
		if f.Name == name {
			return f
		}
	}
	return nil
}

// Lists returns every list an object of this type holds, nested objects' included.
func (t *Type) Lists() []ListRef { return t.lists }

func (t *Type) slot(rel string) int {
	for i := range t.lists {
		if t.lists[i].Rel == rel {
			return i
		}
	}
	return -1
}

// Schema is a parsed schema (SPEC §2).
type Schema struct {
	Text  string
	Desc  string // the file's description: a comment block at the start, then a blank line
	Root  *Type
	Types map[string]*Type // named object types, the root included
	Order []*Type          // named types in definition order
}

// ParseSchema parses schema text.
func ParseSchema(text string) (*Schema, error) {
	p := &schemaParser{src: text, line: 1, col: 1}
	s, err := p.parse()
	if err != nil {
		return nil, err
	}
	s.Text = text
	return s, nil
}

type token struct {
	kind      byte // 'n' name, 'd' number, 's' string, 'p' punctuation, 'c' comment, 'e' end
	text      string
	line, col int
	lineStart bool // the first token on its line
}

type schemaParser struct {
	src       string
	pos       int
	line, col int
	toks      []token
	i         int
}

func (p *schemaParser) errAt(t token, format string, args ...any) error {
	return &SchemaError{Msg: fmt.Sprintf(format, args...), Line: t.line, Column: t.col}
}

func (p *schemaParser) lex() error {
	lineStart := true
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		start := token{line: p.line, col: p.col, lineStart: lineStart}
		switch {
		case c == '\n':
			p.pos++
			p.line++
			p.col = 1
			lineStart = true
			continue
		case c == ' ' || c == '\t' || c == '\r':
			p.pos++
			p.col++
			continue
		case c == '#':
			end := strings.IndexByte(p.src[p.pos:], '\n')
			if end < 0 {
				end = len(p.src) - p.pos
			}
			start.kind, start.text = 'c', strings.TrimSpace(p.src[p.pos+1:p.pos+end])
			p.pos += end
			p.col += end
		case isNameStart(c):
			j := p.pos + 1
			for j < len(p.src) && isNameChar(p.src[j]) {
				j++
			}
			start.kind, start.text = 'n', p.src[p.pos:j]
			p.col += j - p.pos
			p.pos = j
		case c == '-' || c >= '0' && c <= '9':
			j := p.pos + 1
			for j < len(p.src) && (isNameChar(p.src[j]) || strings.IndexByte(".+-", p.src[j]) >= 0) {
				j++
			}
			start.kind, start.text = 'd', p.src[p.pos:j]
			p.col += j - p.pos
			p.pos = j
		case c == '"':
			text, err := p.str()
			if err != nil {
				return err
			}
			start.kind, start.text = 's', text
		case strings.IndexByte("{}(),:=", c) >= 0:
			start.kind, start.text = 'p', string(c)
			p.pos++
			p.col++
		default:
			return &SchemaError{Msg: fmt.Sprintf("unexpected character %q", c), Line: p.line, Column: p.col}
		}
		p.toks = append(p.toks, start)
		lineStart = false
	}
	p.toks = append(p.toks, token{kind: 'e', text: "end of schema", line: p.line, col: p.col, lineStart: true})
	return nil
}

// str reads a quoted string, which may span lines.
func (p *schemaParser) str() (string, error) {
	at := &SchemaError{Msg: "a string has no closing quote", Line: p.line, Column: p.col}
	var b strings.Builder
	for i := p.pos + 1; i < len(p.src); i++ {
		c := p.src[i]
		p.col++
		switch c {
		case '"':
			p.pos = i + 1
			p.col++
			return b.String(), nil
		case '\n':
			p.line++
			p.col = 0
			b.WriteByte(c)
		case '\\':
			i++
			p.col++
			if i == len(p.src) {
				return "", at
			}
			switch p.src[i] {
			case '"', '\\':
				b.WriteByte(p.src[i])
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			default:
				return "", &SchemaError{Msg: fmt.Sprintf("unknown escape \\%c", p.src[i]), Line: p.line, Column: p.col}
			}
		default:
			b.WriteByte(c)
		}
	}
	return "", at
}

// Quote writes s as a schema string.
func Quote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

func isNameStart(c byte) bool { return c == '_' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' }
func isNameChar(c byte) bool  { return isNameStart(c) || c >= '0' && c <= '9' }

// IsName reports whether s matches [A-Za-z_][A-Za-z0-9_]*.
func IsName(s string) bool {
	if s == "" || !isNameStart(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if !isNameChar(s[i]) {
			return false
		}
	}
	return true
}

func (p *schemaParser) peek() token { return p.toks[p.i] }

func (p *schemaParser) next() token {
	t := p.toks[p.i]
	if t.kind != 'e' {
		p.i++
	}
	return t
}

// comments collects the comment lines at the cursor, joined by spaces.
func (p *schemaParser) comments() string {
	var parts []string
	for p.peek().kind == 'c' {
		if t := p.next(); t.text != "" {
			parts = append(parts, t.text)
		}
	}
	return strings.Join(parts, " ")
}

// fileDesc takes the comment lines at the start of the schema if a blank line follows
// them. Without the blank line they describe the first type.
func (p *schemaParser) fileDesc() string {
	j := 0
	for p.toks[j].kind == 'c' && (j == 0 || p.toks[j].line == p.toks[j-1].line+1) {
		j++
	}
	if j == 0 || p.toks[j].line <= p.toks[j-1].line+1 {
		return ""
	}
	var parts []string
	for _, t := range p.toks[:j] {
		if t.text != "" {
			parts = append(parts, t.text)
		}
	}
	p.i = j
	return strings.Join(parts, " ")
}

// trailing returns a comment on the same line as the previous token.
func (p *schemaParser) trailing() string {
	if t := p.peek(); t.kind == 'c' && !t.lineStart {
		p.next()
		return t.text
	}
	return ""
}

func (p *schemaParser) expect(text string) (token, error) {
	t := p.next()
	if t.text != text || t.kind != 'p' {
		return t, p.errAt(t, "expected %q, found %q", text, t.text)
	}
	return t, nil
}

func (p *schemaParser) name(what string) (token, error) {
	t := p.next()
	if t.kind != 'n' {
		return t, p.errAt(t, "expected %s, found %q", what, t.text)
	}
	return t, nil
}

// pending is a reference to a named type, resolved after parsing.
type pending struct {
	f   *Field
	tok token
}

func (p *schemaParser) parse() (*Schema, error) {
	if err := p.lex(); err != nil {
		return nil, err
	}
	s := &Schema{Types: map[string]*Type{}}
	var refs []pending
	s.Desc = p.fileDesc()
	for {
		desc := p.comments()
		t := p.next()
		if t.kind == 'e' {
			break
		}
		if t.text != "object" && t.text != "root" || t.kind != 'n' {
			return nil, p.errAt(t, "expected object or root, found %q", t.text)
		}
		nt, err := p.name("a type name")
		if err != nil {
			return nil, err
		}
		if s.Types[nt.text] != nil || isBuiltin(nt.text) {
			return nil, p.errAt(nt, "type %s is already defined", nt.text)
		}
		typ := &Type{Name: nt.text, Desc: desc}
		if t.text == "root" {
			if s.Root != nil {
				return nil, p.errAt(t, "a schema has exactly one root")
			}
			s.Root = typ
		}
		s.Types[nt.text] = typ
		s.Order = append(s.Order, typ)
		if _, err := p.expect("{"); err != nil {
			return nil, err
		}
		if typ.Desc == "" {
			typ.Desc = p.trailing()
		}
		if err := p.fields(typ, &refs); err != nil {
			return nil, err
		}
	}
	if s.Root == nil {
		return nil, &SchemaError{Msg: "the schema has no root"}
	}
	for _, r := range refs {
		typ := s.Types[r.tok.text]
		if typ == nil {
			return nil, p.errAt(r.tok, "unknown type %s", r.tok.text)
		}
		if typ == s.Root {
			return nil, p.errAt(r.tok, "the root type %s can't be used as a field", r.tok.text)
		}
		r.f.Type = typ
	}
	for _, typ := range s.Order {
		linkItems(typ)
	}
	for _, typ := range s.Order {
		if err := checkCycles(typ, nil); err != nil {
			return nil, err
		}
	}
	done := map[*Type]bool{}
	for _, typ := range s.Order {
		if err := derive(typ, done); err != nil {
			return nil, err
		}
	}
	if leaf := plainLeaf(s.Root, ""); leaf != "" {
		return nil, &SchemaError{Msg: fmt.Sprintf("the root holds only lists, and %s is a plain value: write %s: list(…)", leaf, leaf)}
	}
	return s, nil
}

func isBuiltin(name string) bool {
	switch name {
	case "str", "text", "num", "bool", "enum", "path", "list", "opt", "object", "root":
		return true
	}
	return false
}

// fields parses members up to the closing brace.
func (p *schemaParser) fields(typ *Type, refs *[]pending) error {
	for {
		desc := p.comments()
		if p.peek().text == "}" && p.peek().kind == 'p' {
			p.next()
			return nil
		}
		nt, err := p.name("a field name or }")
		if err != nil {
			return err
		}
		if typ.Field(nt.text) != nil {
			return p.errAt(nt, "field %s is defined twice", nt.text)
		}
		if _, err := p.expect(":"); err != nil {
			return err
		}
		f := &Field{Name: nt.text, Desc: desc}
		typ.Fields = append(typ.Fields, f)
		if err := p.typeExpr(f, refs, ""); err != nil {
			return err
		}
		if t := p.peek(); t.kind == 'p' && t.text == "=" {
			p.next()
			if err := p.defaultValue(f); err != nil {
				return err
			}
		}
		if t := p.peek(); t.kind == 'p' && t.text == "," {
			p.next()
		} else if !(t.kind == 'p' && t.text == "}") && !(t.kind == 'c') {
			return p.errAt(t, "expected , or }, found %q", t.text)
		}
		if c := p.trailing(); c != "" && f.Desc == "" {
			f.Desc = c
		}
	}
}

// typeExpr parses a field's type into f.
// The wrapper it sits in, if any, is "list" or "opt".
func (p *schemaParser) typeExpr(f *Field, refs *[]pending, in string) error {
	t := p.next()
	switch {
	case t.kind == 'p' && t.text == "{":
		inline := &Type{}
		if c := p.trailing(); c != "" && f.Desc == "" {
			f.Desc = c
		}
		if err := p.fields(inline, refs); err != nil {
			return err
		}
		f.Kind, f.Type = KindObject, inline
	case t.kind == 'n' && (t.text == "list" || t.text == "opt"):
		if in != "" {
			return p.errAt(t, "%s can't hold %s directly", in, t.text)
		}
		if _, err := p.expect("("); err != nil {
			return err
		}
		inner := f
		if t.text == "list" {
			inner = &Field{Name: f.Name}
			f.Kind, f.Item = KindList, inner
		} else {
			f.Optional = true
		}
		if err := p.typeExpr(inner, refs, t.text); err != nil {
			return err
		}
		if _, err := p.expect(")"); err != nil {
			return err
		}
	case t.kind == 'n' && t.text == "str":
		f.Kind = KindStr
	case t.kind == 'n' && t.text == "text":
		f.Kind = KindText
	case t.kind == 'n' && t.text == "num":
		f.Kind = KindNum
	case t.kind == 'n' && t.text == "path":
		f.Kind = KindPath
	case t.kind == 'n' && t.text == "bool":
		f.Kind, f.Words, f.Bool = KindEnum, []string{"false", "true"}, true
	case t.kind == 'n' && t.text == "enum":
		if _, err := p.expect("("); err != nil {
			return err
		}
		for {
			w, err := p.name("an enum word")
			if err != nil {
				return err
			}
			for _, x := range f.Words {
				if x == w.text {
					return p.errAt(w, "enum word %s is repeated", w.text)
				}
			}
			f.Words = append(f.Words, w.text)
			sep := p.next()
			if sep.kind == 'p' && sep.text == ")" {
				break
			}
			if sep.kind != 'p' || sep.text != "," {
				return p.errAt(sep, "expected , or ), found %q", sep.text)
			}
			if p.peek().kind == 'p' && p.peek().text == ")" {
				p.next()
				break
			}
		}
		f.Kind = KindEnum
	case t.kind == 'n' && !isBuiltin(t.text):
		f.Kind = KindObject
		*refs = append(*refs, pending{f: f, tok: t})
	default:
		return p.errAt(t, "expected a type, found %q", t.text)
	}
	return nil
}

// defaultValue parses the default after =.
func (p *schemaParser) defaultValue(f *Field) error {
	t := p.next()
	leaf := f
	if f.Kind == KindList {
		leaf = f.Item
	}
	ok := false
	switch leaf.Kind {
	case KindStr, KindText:
		ok = t.kind == 's'
	case KindNum:
		ok = t.kind == 'd' && ValidNum([]byte(t.text))
	case KindEnum:
		ok = t.kind == 'n' && hasWord(leaf.Words, t.text)
	default:
		return p.errAt(t, "%s can't have a default", leaf.Kind)
	}
	if f.Optional {
		return p.errAt(t, "%s can't be both opt and have a default", f.Name)
	}
	if !ok {
		return p.errAt(t, "%q is not a default for %s", t.text, typeExprOf(leaf))
	}
	f.HasDefault, f.Default = true, t.text
	return nil
}

func hasWord(words []string, w string) bool {
	for _, x := range words {
		if x == w {
			return true
		}
	}
	return false
}

// typeExprOf writes a field's type as the schema does.
func typeExprOf(f *Field) string {
	var s string
	switch {
	case f.Kind == KindList:
		return "list(" + typeExprOf(f.Item) + ")"
	case f.Bool:
		s = "bool"
	case f.Kind == KindEnum:
		s = "enum(" + strings.Join(f.Words, ", ") + ")"
	case f.Kind == KindObject && f.Type != nil && f.Type.Name != "":
		s = f.Type.Name
	case f.Kind == KindObject:
		s = "{ … }"
	default:
		s = f.Kind.String()
	}
	if f.Optional {
		return "opt(" + s + ")"
	}
	return s
}

// TypeString returns the field's type as written in a schema: "list(num)".
func (f *Field) TypeString() string { return typeExprOf(f) }

// checkCycles rejects a type that contains itself.
func checkCycles(t *Type, stack []*Type) error {
	for _, s := range stack {
		if s == t {
			return &SchemaError{Msg: fmt.Sprintf("type %s contains itself", t.Name)}
		}
	}
	stack = append(stack, t)
	for _, f := range t.Fields {
		if f.Type != nil {
			if err := checkCycles(f.Type, stack); err != nil {
				return err
			}
		}
	}
	return nil
}

// linkItems sets each object list's Type to its item type.
func linkItems(t *Type) {
	for _, f := range t.Fields {
		if f.Kind == KindList && f.Item.Kind == KindObject {
			f.Type = f.Item.Type
		}
		if f.Type != nil && f.Type.Name == "" {
			linkItems(f.Type)
		}
	}
}

// derive fills in each type's lists, children first.
func derive(t *Type, done map[*Type]bool) error {
	if done[t] {
		return nil
	}
	done[t] = true
	for _, f := range t.Fields {
		if f.Type != nil {
			if err := derive(f.Type, done); err != nil {
				return err
			}
		}
		switch {
		case f.Kind == KindList:
			t.lists = append(t.lists, ListRef{f.Name, f})
		case f.Kind == KindObject:
			if f.Optional && len(f.Type.lists) > 0 {
				return &SchemaError{Msg: fmt.Sprintf("%s: an opt object can't contain lists", f.Name)}
			}
			for _, l := range f.Type.lists {
				t.lists = append(t.lists, ListRef{f.Name + "." + l.Rel, l.Field})
			}
		}
	}
	return nil
}

// plainLeaf returns the path of a plain value in t, or "".
func plainLeaf(t *Type, prefix string) string {
	for _, f := range t.Fields {
		if f.IsLeaf() {
			return prefix + f.Name
		}
		if f.Kind == KindObject {
			if l := plainLeaf(f.Type, prefix+f.Name+"."); l != "" {
				return l
			}
		}
	}
	return ""
}

// Field finds the field a path names, or nil. Item numbers and * both stand
// for an item: "sessions.12.name" and "sessions.*.name" are the same field.
func (s *Schema) Field(path string) *Field {
	var f *Field
	t := s.Root
	for _, seg := range segments(path) {
		switch {
		case f != nil && f.Kind == KindList:
			if seg != "*" && !isIndex(strings.TrimPrefix(seg, "-")) {
				return nil
			}
			f = f.Item
		case t == nil:
			return nil
		default:
			if f = t.Field(seg); f == nil {
				return nil
			}
		}
		t = nil
		if f.Kind == KindObject {
			t = f.Type
		}
	}
	return f
}

// extend checks that s can follow old in a file (SPEC §3), and gives old's
// lists the same slots in s, with new lists after them.
func (s *Schema) extend(old *Schema) error {
	if s.Root.Name != old.Root.Name {
		return &SchemaError{Msg: fmt.Sprintf("the root is %s in the file, not %s", old.Root.Name, s.Root.Name)}
	}
	return extendType(s.Root, old.Root, s.Root.Name, map[[2]*Type]bool{})
}

func extendType(t, old *Type, path string, seen map[[2]*Type]bool) error {
	if seen[[2]*Type{t, old}] {
		return nil
	}
	seen[[2]*Type{t, old}] = true
	for _, of := range old.Fields {
		f := t.Field(of.Name)
		if f == nil {
			return &SchemaError{Msg: fmt.Sprintf("%s.%s is in the file's schema and can't be dropped", path, of.Name)}
		}
		if err := extendField(f, of, path+"."+f.Name, seen); err != nil {
			return err
		}
	}
	for _, f := range t.Fields {
		if old.Field(f.Name) == nil && !canBeAbsent(f) {
			return &SchemaError{Msg: fmt.Sprintf("%s.%s is new: old items have no value for it, so it needs opt or a default", path, f.Name)}
		}
	}
	var lists []ListRef
	for _, l := range old.lists {
		lists = append(lists, t.lists[t.slot(l.Rel)])
	}
	for _, l := range t.lists {
		if old.slot(l.Rel) < 0 {
			lists = append(lists, l)
		}
	}
	t.lists = lists
	return nil
}

func extendField(f, old *Field, path string, seen map[[2]*Type]bool) error {
	changed := func() error {
		return &SchemaError{Msg: fmt.Sprintf("%s is %s in the file's schema and can't become %s", path, typeExprOf(old), typeExprOf(f))}
	}
	isText := func(k Kind) bool { return k == KindStr || k == KindText }
	if f.Kind != old.Kind && !(isText(f.Kind) && isText(old.Kind)) {
		return changed()
	}
	if old.Optional && !f.Optional && !f.HasDefault {
		return changed()
	}
	for _, w := range old.Words {
		if !hasWord(f.Words, w) {
			return changed()
		}
	}
	switch f.Kind {
	case KindList:
		return extendField(f.Item, old.Item, path, seen)
	case KindObject:
		if f.Type.Name != old.Type.Name {
			return changed()
		}
		return extendType(f.Type, old.Type, path, seen)
	}
	return nil
}

// canBeAbsent reports whether an object written before f existed can be read.
func canBeAbsent(f *Field) bool {
	switch {
	case f.Optional || f.HasDefault || f.Kind == KindList:
		return true
	case f.Kind != KindObject:
		return false
	}
	for _, x := range f.Type.Fields {
		if !canBeAbsent(x) {
			return false
		}
	}
	return true
}

// segments splits a path into its dotted parts.
func segments(path string) []string {
	if path == "" {
		return nil
	}
	return strings.Split(path, ".")
}
