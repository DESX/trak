# trak

**trak is an append-only, human-readable file holding one tree of structured data and its whole history.** Every event adds to the end of the file, and the state at any past moment is a few small reads away. You can scroll, scan and grep the file. A program never mistakes content for structure, because every boundary comes from lengths.

```
trak 2.0
# A CI server.
root ci {
  name: list(str) = "ci",
  builds: list(build),
}

# One build.
object build {
  user: str,                   # who started it
  status: list(enum(running, ok, failed)) = running,
  log: text,
}
##[ schema ]##iNA
user: ann
--[ log ]--
Compiling core...
ld: undefined symbol main
--[ /log ]--
==[ builds.0 1 20261113T090001.000Z ]==dBDbR
status: failed
==[ builds.0.status.0 2 20261113T090002.000Z ]==PG
==[ -builds.0 3 20261113T090003.000Z ]==A
```

Each `==[ … ]==` line names the item its event wrote, such as `builds.0.status.0`, and when. The trailing letters are only lengths. A removal is an event too: the item leaves the current state and stays in the past.

After every 1000 events or so the file has an **index line**, which says where each item is. It repeats what the events already say, and makes three things fast in a file of any size: opening it, jumping to any row of any list, and going back to any moment.

The format is specified in [SPEC.md](SPEC.md), and [docs/DECISIONS.md](docs/DECISIONS.md) records why it is as it is. Files in an older format: see [docs/MIGRATING.md](docs/MIGRATING.md).

This repository holds:

- the spec
- the Go library: writer, reader, subscriptions, search, and check
- a JavaScript reader
- `trak serve` and a browser viewer
- `sophie-gen`, which writes synthetic logs of [Sophie](docs/sophie.md) of any size

## Go

```sh
go get github.com/desx/trak/go
```

```go
w, err := trak.OpenWriter("ci.trak", schema, nil) // opens it, or creates it
if err != nil {
	log.Fatal(err)
}
build, _ := w.Append("builds", map[string]any{"user": "ann", "log": "Compiling core..."})
w.Append(build.Path+".status", "failed")
w.Remove(build.Path)

now := w.Latest()                                  // the state now
then, _ := w.AsOf(time.Now().Add(-24 * time.Hour)) // the same, a day ago
status, _ := then.Text("builds.-1.status")         // the last build's status, or its default

sub := w.Subscribe("builds", now.Version())
events, _ := sub.Next(ctx) // blocks until something under builds changes
```

The whole API is in [docs/INTERFACE.md](docs/INTERFACE.md).

## The CLI

```sh
go install github.com/desx/trak/go/cmd/trak@latest
```

| Command | Does |
|---|---|
| `trak check FILE` | Validates every record, value and index line |
| `trak stat FILE` | Sizes, and bytes per thousand appends |
| `trak schema FILE` | Prints the schema |
| `trak get FILE PATH [--at V]` | A value, a list's length, or an object's fields, now, at a version or at a time |
| `trak search FILE TEXT [--under PATH]` | Finds text in values, newest first |
| `trak convert OLD NEW` | Rewrites a trak 1.2 file as 2.0 |
| `trak serve DIR [--addr A] [--prefix /p]` | The viewer, for the `.trak` files under DIR |

## JavaScript

[js/](js) is a reader for browsers and Node with no dependencies. It reads over byte sources: memory, a `File`, HTTP Range, or `trak serve`. A block cache batches every read made in one turn of the event loop into one request.

```js
import { ServeSource, TrakFile } from "./js/src/index.js";

const f = await TrakFile.open(await ServeSource.open("api/read", "sophie.trak"));
const turns = await f.get("sessions.12.turns");
const rows = await turns.range(150000, 150050); // one index page per 16 rows
const before = await f.get("sessions.12.turns", await f.versionAsOf(Date.now() - 86400e3));
```

## The viewer

```sh
trak serve ~/logs
```

Then open the address it prints.

- **Files.** A pane on the left lists the files you have opened, with their full paths; **+** opens one from the server or from your computer. The server's picker shows each file's description.
- **Tabs.** The first tab is the root, as a tree. Right-click any list to open it as a **table**: one row per item, one column per leaf, nested objects as collapsible spanning headers. Or open it as a **tree** whose scrollbar steps through its items. An object's tree steps through the versions that changed it.
- **Removed items** are left out of trees, and struck out in tables.
- **Log.** The file as text, from any version.

Every view has a URL. The viewer knows nothing about any schema: everything comes from the file, descriptions included. Its own version is in the status bar.

The debug panel, the request counter at the bottom right, lists every byte range read.

## Sophie logs at scale

```sh
go run ./cmd/sophie-gen --size 5GB --seed 1 sophie.trak
go run ./cmd/trak check sophie.trak
```

Output depends only on `--size` and `--seed`. Generated files are test data and aren't committed.

[viewer/test](viewer/test) times the viewer in headless Chromium on such files. [bench/README.md](bench/README.md) has the results for trak 1.2; 2.0 hasn't been measured at that size yet.

## Tests

```sh
cd go && go test ./...                      # library, CLI, generator, conformance vectors
cd js && npm test                           # the JS reader against the same vectors
cd viewer/test && npm ci && npm test        # the viewer end to end, timing every target
```

The vectors in [conformance](conformance) are written by `go test -run TestVectors -update`.

## License

MIT
