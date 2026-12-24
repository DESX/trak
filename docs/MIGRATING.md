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
