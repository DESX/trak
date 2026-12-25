# trak: the interface

What Bittle codes against.

## 1. Type syntax

The schema is a tree. Braces hold fields. Everything else is a word, or a word with its arguments in parentheses. There is nothing else to learn.

| Type | Means |
|---|---|
| `str` | Short text, written on its name's line |
| `text` | Long text, written as a block |
| `num` | A number |
| `bool` | `true` or `false` |
| `path` | A link to another value in the file |
| `enum(a, b)` | One of these words |
| `list(T)` | Any number of T, with their whole history |
| `opt(T)` | T, or nothing |
| `name` | An object type defined elsewhere in the schema |
| `{ … }` | An object written in place |
| `… = value` | The default, after a type |

```
# The engine's state.
root engine {
  defaults: settings,
  sessions: list(session),
}

# Used for the global defaults and for each session.
object settings {
  model: list(str) = "model-a",
  approve: list(enum(on, off)) = off,    # ask before each script
  watchdog: {                            # seconds
    w1: list(num) = 10,
    w2: list(num) = 30,
  },
  prompt: list(text) = "You reply with bash.
Nothing else.",
}

object session {
  parent: opt(path),
  name: list(str) = "untitled",
  settings: settings,
  turns: list(turn),
}

object turn {
  kind: enum(user, auto, watchdog, timeout, resume),
  prompt: text,
  reply: text,
  exit: list({ code: opt(num), output: text }),
}
```

**`list` is the one annotation for history.** A setting and a log are the same thing to trak: `model: list(str)` is a setting, because you read its latest item; `turns: list(turn)` is a log, because you read them all. Anything that changes over time is a list. A plain field is set when its object is written and never changes.

**Defaults.**

- On a list of values: what the list reads as while it has no items. So a fresh file is usable.
- On a plain value: what it is when the writer leaves it out.
- A string is in double quotes and may span lines; `\"`, `\\`, `\n` and `\t` are the escapes. `trak.Quote` writes one.

**Grammar.**

```
schema  = { ("root" | "object") name "{" { field "," } "}" }
field   = name ":" type [ "=" default ]
type    = "str" | "text" | "num" | "bool" | "path" | name | "{" { field "," } "}"
        | "enum" "(" name { "," name } ")" | "list" "(" type ")" | "opt" "(" type ")"
default = string | number | name
```

`#` starts a comment, and a comment beside a field or a type describes it in every UI. A list can't hold a list directly, or an `opt`. The root holds only lists, or objects of lists: everything in it changes over time.

**Decided** on 2026-12-24 (docs/DECISIONS.md): `list` is the one word for settings and logs (E15); `str` and `text` stay two words, since they look different in the file (E16); `opt(T)`, not `T?` (E32).

**A value equal to its default isn't written** (E33). In an object, a field left out and a field given its default read the same, so the writer leaves it out. To make an often-repeated object small, give its fields defaults: `busy: bool = false`, `state: enum(idle, running) = idle`, `retries: num = 0`.

## 2. Go API

```go
import trak "github.com/desx/trak/go"
```

Standard library only. Everything below is safe for use by many goroutines at once.

### Open

```go
// OpenWriter opens the file for writing, and creates it if it doesn't exist. If
// schema differs from the file's, the new one takes effect from here on (below).
// An empty schema keeps the file's.
func OpenWriter(name, schema string, opt *Options) (*Writer, error)

type Options struct {
	Now  func() time.Time // the clock; time.Now if nil
	Sync bool             // fsync every append
}

// Open opens the file for reading only, in any process, while another writes.
func Open(name string) (*File, error)

// Damage is not nil if whole records follow a damaged one, so that f shows less than
// the file holds. A torn append at the end is no damage.
func (f *File) Damage() error
```

What a crash leaves depends on what stops:

- **The process** (a panic, `kill -9`, an out-of-memory kill): what an append wrote is with the system already, so every append that returned is in the file, `Sync` or not. The one being written may be cut off; the next writer cuts it. Appends made during a `Bulk` are the exception: see `Bulk`.
- **The machine** (power, a kernel crash): with `Sync`, every append that returned is in the file, if its fsync succeeded. The one being written may make the next `OpenWriter` refuse the file as damaged, or be kept with zeros in its text.
- **The machine, without `Sync`**: what was written since the system last wrote it back, usually some seconds, may be lost, and not only at the end. The system writes pages in any order, so a lost page can leave a gap: the next `OpenWriter` refuses the file as damaged, or an older append reads with zeros in its text, which nothing reading the file notices. Use `Sync` for a file that must come through a power loss whole; it costs an fsync for each append.


One writer at a time: a second one gets `trak.ErrLocked`. A `Writer` is also a `File`, so the engine opens the file once and reads and writes through it.

**Changing the schema.** A new release passes its new schema to `OpenWriter`. It may add types, fields, lists and enum words, and change or drop defaults, and change comments. A new plain field needs `opt` or a default, so that old items can be read. Anything else (removing or retyping a field) is a `*SchemaError`, and the file is untouched.

### Write

```go
func (w *Writer) Append(list string, value any) (Append, error)
func (w *Writer) AppendAt(list string, value any, t time.Time) (Append, error)
func (w *Writer) Remove(item string) (Append, error)
func (w *Writer) Restore(item string) (Append, error)
func (w *Writer) Bulk(fn func() error) error
func (w *Writer) Batch(fn func(b *Batch) error) error
func (w *Writer) Together(fn func(g *Group) error) error
func (w *Writer) Close() error

func (g *Group) Append(list string, value any) (Append, error)

func (b *Batch) Append(list string, value any) (Append, error) // and AppendAt, Remove, Restore, Together, View
func (g *Group) Remove(item string) (Append, error)
func (g *Group) Restore(item string) (Append, error)
func (g *Group) View() *View // as it will be if the group ends now

type Append struct {
	Version uint64 // 1 for the file's first event, then +1 each
	Path    string // the item: "sessions.12.turns.40"
	Op      Op     // trak.Added, trak.Removed or trak.Restored
	Time    time.Time
	Start, Footer, End int64 // where it is in the file
	More    bool   // another append of the same group follows; true on every append g returns, since the last is only known when fn returns
}
```

```go
a, _ := w.Append("sessions", map[string]any{})                    // a.Path == "sessions.12"
w.Append(a.Path+".name", "Fix the build")
w.Append(a.Path+".turns", map[string]any{"kind": "user", "prompt": p, "reply": r})
w.Append("defaults.watchdog.w1", 15)                              // a setting changed
w.Remove("sessions.12")                                           // hidden now, still in the past
w.Restore("sessions.12")
```

- An object is a `map[string]any`, nested maps for nested objects. Text is a `string` or `[]byte`, a `num` any Go number or a string. Leave out what is optional or has a default. Append lists inside a new item separately.
- Item numbers never change or get reused, so a path is an address for good. A removed item can still be read by its path and appended to.
- If the clock steps back, the event gets the time of the one before it.
- `Bulk` runs fn with writes held in memory and written in large pieces, for generators. Nothing is on disk for certain until it returns. It ends the same way if fn fails or panics: what was appended stays. This holds for every append made while it runs, from any goroutine, even with `Sync`: an `Append` that returns meanwhile is not on disk yet.
- `Batch` is `Bulk` for a writer that other goroutines append to: fn appends through `b`, and other appends wait until it returns, so each one that returns is on disk with `Sync`, as outside it.
- `Together` makes several appends one: after a crash the file has all of them or none, and readers, here or in another process, see them all at once. They share one time and keep one version each. Other appends wait until it returns, and fn must append only through `g`. If fn returns an error, or an append in it could not be written, nothing it made is kept and the file is as before.

```go
w.Together(func(g *trak.Group) error {
	e, err := g.Append(s+".events", event)  // the event
	if err != nil {
		return err
	}
	_, err = g.Append(s+".state", map[string]any{"after": e.Path}) // and the state after it
	return err
})
```

### Read: a view

A `View` is the whole state at one moment. It never changes, costs almost nothing to make, and everything is read through it, so the live UI and the time warp are the same code with a different view.

```go
func (f *File) Latest() *View
func (f *File) AsOf(t time.Time) (*View, error) // after the last event at or before t
func (f *File) At(version uint64) (*View, error) // 0 is the empty file

func (v *View) Version() uint64
func (v *View) Time() time.Time                 // of its last event
func (v *View) Get(path string) (any, error)    // *Object, *List or Leaf; "" is the root
func (v *View) Object(path string) (*Object, error)
func (v *View) List(path string) (*List, error)
func (v *View) Value(path string) (Leaf, error) // a value, or a list's current value
func (v *View) Text(path string) (string, error) // the same, as a string
```

`Value("defaults.model")` is the setting's latest value, or its default, with `Leaf.Default` set. Removing a setting's last value undoes the change. In paths, `-1` is the latest item that isn't removed: `sessions.-1.turns.-1.reply`.

```go
func (o *Object) Path() string
func (o *Object) Type() *Type
func (o *Object) Get(path string) (any, error)   // and Object, List, Value, Text, as on View
func (o *Object) Leaves() ([]Leaf, error)        // its plain values, nested ones included
func (o *Object) Values() (map[string]string, error) // the same, read at once: "exit.code" → "0"
func (o *Object) Created() (Append, error)       // when it was written
func (o *Object) Removed() bool

func (l *List) Path() string
func (l *List) Field() *Field
func (l *List) Len() uint64      // items now: not the removed ones
func (l *List) Count() uint64    // items ever: the next item's number
func (l *List) Range(lo, hi uint64, fn func(m uint64, item any) error) error // rows lo ≤ i < hi of Len; m is the item's number
func (l *List) After(version uint64) (uint64, error)  // the first row appended after version: rows After to Len are the newer ones
func (l *List) RangeAll(lo, hi uint64, fn func(m uint64, item any) error) error // by number, removed ones included
func (l *List) Number(row uint64) uint64         // a row's item number
func (l *List) Item(m int64) (any, error)        // by number; negative counts back from the last row
func (l *List) Removed(m uint64) bool

type Leaf struct {
	Field   *Field
	Path    string
	Present bool  // false: an opt that was left out
	Default bool  // the value is the schema's default
	Len     int64 // in bytes
}
func (l Leaf) String() string
func (l Leaf) Bytes() ([]byte, error)
func (l Leaf) Head(n int) ([]byte, error)  // at most the first n bytes
func (l Leaf) Num() (float64, error)
func (l Leaf) Bool() (bool, error)
func (l Leaf) Created() (Append, error)    // the event that wrote it
```

**Go structs.** `Decode` fills a struct from an object, reading its append once, and `Append` takes a struct where it takes a map. `Items` reads rows of a list into a slice.

```go
func (o *Object) Decode(dst any) error
func Items[T any](l *List, lo, hi uint64) ([]T, error) // rows lo ≤ i < hi, as Range

type Turn struct {
	Path    string       `trak:",path"`    // "sessions.12.turns.40"
	Created trak.Append  `trak:",created"` // its version and time
	Kind    string
	Prompt  string
	Exit    *trak.List   // a list of objects stays a list
}
turns, err := trak.Items[Turn](l, 0, l.Len())

var s struct{ Model string; Approve bool; Watchdog struct{ W1, W2 float64 } }
v.Object("defaults").Decode(&s) // a list of values gives its current value
```

- A struct field goes with the schema field of the same name in any case, or the one its tag names: `trak:"exit_code"`. `trak:"-"` leaves it out, and so does a field without a tag that matches nothing. A tag that matches nothing is an error.
- Values go into strings, `[]byte`, bools, ints, uints and floats, named types such as `type Kind string` included. A pointer is nil when the value is absent, and writing leaves a nil pointer out, as it does an enum that is `""`.
- Writing leaves lists out: their items are appended separately.

A table is `Len` for the scrollbar and `Range(top, top+rows, …)` for what shows. Any page of any list costs a handful of small reads.

**One kind of item under one session, as text.** Keep each kind in its own list under the session (`sessions.3.inbox`, `sessions.3.replies`), and a history command needs nothing more:

- *A range, or the last n:* `Range(lo, hi, …)` or `Range(l.Len()-n, l.Len(), …)`. Only that list's pages are read, wherever its items lie in the file.
- *What came after version v:* `Range(l.After(v), l.Len(), …)`. `After` reads only the index, about 0.2 ms however long the list.
- *Turn and time on each line:* a `trak:",created"` field, or `Created()` on the item, gives its version and time.
- *All kinds in order:* range over each list and merge by `Created().Version`; versions are the file's order.
- *One line per item:* `Value("text")` then `Head(n)` reads only the start of a long text.
- *As it grows:* `Subscribe("sessions.3", after)`, or `Wait` then `Changes(after, upTo, "sessions.3", …)`.

Measured on a 385 MB file of 50 interleaved sessions, one with 10,000 turns (Go, in one fresh process): open 0.5 ms; the last 50 items, or any 100 in the middle, under 1 ms; all 10,000 of one list, one line each, 230 ms the first time and 30 ms after; four lists merged, 40,000 lines, under 0.5 s. A first pass costs about one index line per 16 items, which is the format's own cost when sessions interleave.

### Follow

```go
// Subscribe follows everything under a path ("" for all) after a version.
func (f *File) Subscribe(under string, after uint64) *Subscription
func (s *Subscription) Next(ctx context.Context) ([]Append, error) // blocks; never empty, never misses

func (f *File) Wait(ctx context.Context, after uint64) (uint64, error) // until Version() > after
func (f *File) Changes(after, upTo uint64, under string, fn func(Append) error) error
func (f *File) Record(version uint64) (Append, error)
func (f *File) Version() uint64
func (f *File) Size() int64    // the end of the last event
func (f *File) Refresh() (bool, error) // a reader in another process; Wait and Next do it themselves
```

A subscription is a position in the log, not a queue. A slow reader holds nothing up and loses nothing: its next `Next` returns everything since the last one. In the writer's process it wakes at once; in another process within a quarter of a second.

### Search

```go
func (f *File) Search(ctx context.Context, q Query, fn func(Hit) bool) error // newest first; return false to stop

type Query struct {
	Text   string
	Fold   bool   // ignore case
	Under  string // only under this path
	Before uint64 // only versions before this one, to continue; 0 for all
}
type Hit struct {
	Append
	Leaf    string // the value's path
	Offset  int64  // of the first match in it
	Context string // the text around the match, about 160 bytes
}
```

### Schema

`File.Schema()` gives the parsed tree for schema-driven editors: `Schema.Root`, `Type.Fields`, and per `Field` its `Name`, `Desc`, `Kind`, `Words`, `Optional`, `Default`, `Type` and `Item`. `Schema.Field("sessions.*.name")` finds one by path; item numbers and `*` are both accepted.

### Errors

`trak.ErrNotFound`, `trak.ErrLocked`, `trak.ErrClosed`, `trak.ErrCutBack` (from `Refresh`: appends it read were cut off, after a failed fsync, or the file was replaced; open it again), `*trak.ValueError` (a value that doesn't fit the schema), `*trak.SchemaError`, `*trak.FormatError`. Use `errors.Is` and `errors.As`.

## 3. The smaller header

**The file header** becomes the magic line. The schema text follows it directly, and its length comes after it:

```
trak 2.0
# The engine's state.
root engine {
…
}
##[ schema ]##tLA
```

**Each event's line** keeps what a person reads, and only the lengths of its values:

```
1.2   ==[ sessions.53.state.0 2683 20260302T143238.352Z ]==OwdQAGBbwomWBIcCACBdfZCIADBtPDbWBEAEDibKEbbmYEbbmYBibKEEBAFABAG
2.0   ==[ sessions.53.state.0 2683 20260302T143238.352Z ]==OI
```

What goes: the version jump, the extension count, and the copied path of tree nodes.

## 4. Fast go-back

**The idea.** Items never move or change. So the state at a past moment is the current state with everything after that moment left out. There is no need to store old versions of the tree at all: one index that says where each item is answers every moment, by comparing positions.

**The index** is one line, written now and then: after 4000 events or 1 MiB, whichever comes first.

```
##[ index 4000 20260302T151500.120Z ]##<letters>
```

- It holds only what changed since the index line before it, and points back at the rest.
- It is redundant. Every byte of it follows from the events, `trak check` recomputes each line and compares, and a file without any is still valid.
- It says its version and time, so finding a moment is a short walk over index lines.

**What things cost.**

| Operation | Work |
|---|---|
| Open the file | Read back from the end to the last index line: 1 MiB at most |
| Any row of a list of a million | 5 index nodes, then the row |
| State at a past time | About 2 log₂ of the number of index lines, then at most one stretch between two of them |

**Bytes per thousand events,** measured on generated logs. In 1.2, most of each event line was the copied path.

| | Event lines | Index |
|---|---:|---:|
| 1.2, 5 MB and 5 GB logs | 180,000–510,000 | |
| 2.0, 5 MB log | 68,000 | 7,900 |
| 2.0, 40 MB log | 70,600 | 10,600 |
| 2.0, 2.4 GB log | 74,900 | 14,700 |

## 5. Older files

2.0 is a new format. `trak convert OLD.trak NEW.trak` rewrites a 1.2 file, schema included, keeping paths and times. 1.2 readers refuse 2.0 files, and the other way round.
