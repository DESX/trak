# Migrating to trak 1.2: one global file

This guide is for a system written against trak 1.0 or 1.1 that keeps **one trak file per session**. It moves that system to trak 1.2, where all of the system's state, every session included, lives in **one file**. [Sophie](sophie.md) is the reference for that layout.

## 1. Which version to use

| Use | For |
|---|---|
| `github.com/desx/trak/go@v1.1.1-0.20261115130908-26afae9fa403` | The Go library: writer, reader and `check` |
| `go install github.com/desx/trak/go/cmd/trak@26afae9` | The `trak` command: `check`, `stat`, `schema`, `get`, `serve` |

trak 1.2 is not tagged yet, so pin that commit. A plain `go get github.com/desx/trak/go` still gives v1.1.0, which writes the old format. When v1.2.0 is tagged, switch to `@v1.2.0`.

Language support in 1.2:

- **Go:** writer and reader.
- **JavaScript:** reader only (`js/`, package `trak-log` 1.2.0, not on npm; install it from a checkout with `npm install path/to/trak/js`).
- **Python and C++** were in 1.1 and are not in 1.2 yet. A Python system has to write through Go: either a small Go service the system sends its events to, or a Go importer it runs.

**To find which version a system uses now,** read the first line of one of its files: `trak 1.0`, `trak 1.1` or `trak 1.2`. Also check `go.mod`, `requirements.txt` or `package.json` for `desx/trak` or `trak-log`. A string such as `8921941.0.0982194` is not a trak release or commit; find where it comes from before trusting it.

## 2. What changes

trak 1.2 is a different format, not an upgrade of 1.1. A 1.2 reader refuses 1.0 and 1.1 files, and there is no compatibility layer. Existing files are converted once (section 5).

| 1.0 / 1.1 | 1.2 |
|---|---|
| Typed event streams, grouped into families | One tree, defined by one schema |
| One file per session | One file; each session is an item of the `sessions` list |
| Settings repeated in each session file | Settings once, in the root's `defaults`, with their history |
| Cross-session links are file names | Links are paths, such as `sessions.12.turns.40` |
| Any process could own its session's file | One writer for the whole file |

The model, in short (full rules in [SPEC.md](../SPEC.md)):

- **Every append is a new version** of the whole tree. Any field of any version can be read.
- **Event lists are the only thing that changes.** A plain field is written once, with the item that holds it. Anything that changes later, such as a session's name or state, is an event list. Its latest item is its current value.
- **Item numbers never change.** `sessions.12.turns.40` names the same turn forever, and a path can name one exact value, such as `defaults.prompts.base.3`.
- **One writer.** The file is locked while a `Writer` is open (`trak.ErrLocked` otherwise). If sessions ran as separate processes, that's the main structural change: route their events to one process that owns the writer.
- **Timestamps never decrease,** and a path value must name something that already exists when it is written.

## 3. Design the schema

Start from [go/internal/sophie/sophie.schema](../go/internal/sophie/sophie.schema). The steps:

1. **Root.** Global state goes in the root: version, `defaults`, any global logs (logins, quota), and `sessions: event session`.
2. **Session.** Fields fixed at creation (its setup) are plain fields. Fields that change, such as a name or state, are `event` lists. A session's streams (turns, messages, …) are `event` lists of objects.
3. **Turn and the like.** Whatever is known when the item is written is a plain field. Whatever arrives later, such as a script's launch and exit, is an `event` list on the item.
4. **Settings.** Make each setting an `event` list in `defaults`. A session's setup copies the values it used. For large values, such as prompts, it stores a `path` to the exact version instead.
5. **References.** Replace file names and IDs that point at other sessions with `path` fields.
6. **Descriptions.** Use `#` comments: the viewer shows them. A comment block followed by a blank line at the top of the schema describes the file.

Check the schema with `trak.ParseSchema(text)`.

## 4. Write the file

```go
import trak "github.com/desx/trak/go"

w, err := trak.Create("sophie.trak", schema, map[string]any{
	"version":  "2.0.0",
	"defaults": map[string]any{}, // event lists start empty
}, time.Now(), &trak.Options{Policy: trak.Delta})
// Later runs: w, err := trak.OpenWriter("sophie.trak", &trak.Options{Policy: trak.Delta})

w.Append("defaults.model", "model-a", time.Now())
a, _ := w.Append("sessions", map[string]any{"setup": setup}, time.Now())
// a.Path is "sessions.N": keep it, it's the session's address
w.Append(a.Path+".turns", turn, time.Now())
w.Append(a.Path+".turns.0.exit", exit, time.Now())
w.Close()
```

- Values are `map[string]any` for objects (nested maps for nested objects), strings or `[]byte` for text, numbers or strings for `num`. Leave an optional field out to make it absent.
- Use `trak.Delta`: it writes about half the footer bytes of `trak.Reference` ([bench/README.md](../bench/README.md)).
- Set `Sync: true` if a crash must not lose the last append. On open, a torn tail is truncated.
- Read with `trak.Open(name)` and `f.Get("sessions.-1.turns.-1.reply", f.Version())`. A negative index counts from the end.

## 5. Convert the old files

1. **Export** each old file with the 1.1 command, installed under another name:

   ```sh
   GOBIN=$HOME/trak11 go install github.com/desx/trak/go/cmd/trak@v1.1.0
   $HOME/trak11/trak export old/session-17.trak --format jsonl > old/session-17.jsonl
   ```

   Each line is `{"type", "n", "timestamp", "families", "value"}`. Leaves are strings, and absent values are `null`.
2. **Merge** every file's events into one stream, sorted by timestamp. Use a stable sort, so that events with the same timestamp keep their file order.
3. **Replay** the stream into a new 1.2 file with a small Go program. For each event: map its type to a path, such as a session's first event becoming a `sessions` item, a turn event becoming `<session>.turns`, and so on. Then map its fields, drop `null` fields, and append it with its original timestamp. Keep a map from old session files and event numbers to new paths, for the `path` fields.
4. **Verify:** `trak check new.trak` must report `ok`. Compare counts per session against the old files.
5. **Look at it:** `trak serve DIR` and open `http://127.0.0.1:8765/` to browse the result.

Keep the old files until the converted file has been checked.

## 6. Done when

- [ ] One process owns the writer. Nothing else opens the file for writing.
- [ ] The schema parses, and every changing field is an `event` list.
- [ ] Old files are converted, `trak check` passes, and counts match.
- [ ] The system reads current state from the file (latest items) rather than from its own copies.
- [ ] `trak serve` shows the sessions in the viewer.
