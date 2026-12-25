# Moving older files to trak 2.0

Read the first line of a file to see which format it has.

| First line | Do |
|---|---|
| `trak 2.0` | Nothing |
| `trak 1.2` | Convert it (below) |
| `trak 1.0`, `trak 1.1` | Export and replay (below) |

## From 1.2

```sh
trak convert old.trak new.trak
trak check new.trak
```

Every event keeps its path and time, and the schema is translated with its comments:

| 1.2 | 2.0 |
|---|---|
| `event T` | `list(T)` |
| `T?` | `opt(T)` |
| `\|str` | `text` |
| A plain value in the root | A list with one item |
| A type named `text`, `list` or `opt` | The same name with `_` after it |

Version numbers move: the first 1.2 version wrote the root, and in 2.0 it becomes one event per value the root had, or none. The old file isn't touched.

An unfinished append at the end, which a crash leaves, is left out, and the command says how many bytes it was. A file that is damaged before its end is refused, with the place of the damage: converting it would lose the events after it.

**In Go code:**

| 1.2 | 2.0 |
|---|---|
| `Create`, `OpenWriter` | `OpenWriter(name, schema, opt)`, which creates the file if it isn't there |
| `w.Append(list, v, time.Now())` | `w.Append(list, v)`, or `AppendAt` with a time |
| `f.Get(path, f.Version())` | `f.Latest().Get(path)` |
| `f.Get(path, v)` | `f.At(v)`, then `Get(path)` |
| `f.VersionAt(t)` | `f.AsOf(t)`: the last state at or before t |
| `Object.K`, `Object.At` | `f.Changes(after, upTo, path, fn)` lists what changed under a path |
| `Options.Policy` | Gone: there is one way to write |

## From 1.0 or 1.1

These hold typed event streams, often one file per session. 2.0 holds everything in one file. There is no converter, since the new tree has to be designed.

1. **Design the schema.** Global state goes in the root, and `sessions: list(session)` holds the rest. What is known when an item is written is a plain field. What changes or arrives later is a list. Links between sessions are `path` fields. [docs/sophie.md](sophie.md) is an example.
2. **Export** each old file with the 1.1 command, installed under another name:

   ```sh
   GOBIN=$HOME/trak11 go install github.com/desx/trak/go/cmd/trak@v1.1.0
   $HOME/trak11/trak export old/session-17.trak --format jsonl > old/session-17.jsonl
   ```

   Each line is `{"type", "n", "timestamp", "families", "value"}`. Values are strings, and absent ones are `null`.
3. **Merge** the events of every file into one stream, sorted by timestamp with a stable sort.
4. **Replay** it with a small Go program: turn each event into a list and a value, and call `AppendAt` with its time, inside one `Bulk`. Keep a map from old files and event numbers to new paths, for the `path` fields.
5. **Check:** `trak check new.trak` must say `ok`. Compare the counts, and look at the file with `trak serve`.

Keep the old files until the new one has been checked.

## Bittle: from the build of 2026-12-24 to 2.0.0

Bittle pins `341c3cd`. Moving to 2.0.0 changes no call it makes: the Go API only gains
`File.Damage`. What changes is what happens to a damaged file, and a few corners that
the review fixed.

**The import.** The path stays `github.com/desx/trak/go`, with no tag:

```sh
go get github.com/desx/trak/go@main   # once 2.0.0 is on main; a commit before that
go mod tidy
```

`go.mod` then holds a version like `v1.1.1-0.<date>-<commit>`, as now.

**`OpenWriter` refuses a damaged file.** A torn append at the end, which a crash
leaves, is still cut off without a word: nothing finished is lost. But when whole
records follow bytes that aren't one, the writer used to cut them off as if torn,
and now refuses the file and leaves it as it is (DECISIONS E38, E42). The error is
a `*trak.FormatError`, whose `Offset` is where the damage starts. The writer can't
mend it: versions and item numbers would no longer follow each other.

For Bittle that means `host.Open` fails on such a file, and it should say so in
words a person can act on rather than start over:

```go
w, err := trak.OpenWriter(o.File, schema(o.Modules), &trak.Options{Now: o.Now})
var fe *trak.FormatError
if errors.As(err, &fe) {
	return nil, fmt.Errorf("%s is damaged at byte %d, so it can't be written to: %v. "+
		"Its first part can still be read; move it aside to start a new record", o.File, fe.Offset, err)
}
```

Don't cut the file automatically at `Offset`: what follows the damage is still there
and may be recovered by hand.

**Readers say what they leave out.** `trak.Open` still opens a damaged file, and shows
what comes before the damage. `f.Damage()` tells you that is so; it is nil for a whole
file and for a torn end. Where Bittle reads a file it didn't just write
(`Settings.load` in `settings`), check it once after opening:

```go
if d := f.Damage(); d != nil {
	logf("%s is damaged, so only its first part is read: %v", file, d)
}
```

The `trak` commands warn the same way, and the viewer shows a notice over a damaged file.

**Smaller changes in behaviour.**

- `Together` drops the whole group if one of its appends could not be written, even if
  `fn` passes over the error. Bittle's loop returns that error already, so nothing changes
  for it.
- `Bulk` ends as usual when `fn` panics, so what it appended is written; it used to stay
  in memory, reported as written.
- A schema that drops a field's default no longer takes it from older items (E40). An
  `opt` object added by a newer schema is absent from older items, defaults and all (E41).
- A schema that `OpenWriter` refuses leaves the file as it was, a torn end included.
- `trak convert` refuses a damaged 1.2 file instead of dropping what follows the damage.
