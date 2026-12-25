# trak

trak is an append-only, human-readable text file that holds one tree of structured data and its whole history. This repository has the format's [specification](SPEC.md), a Go library that reads and writes it, a JavaScript reader, a command-line tool and a browser viewer.

> **This branch, `plateau-1`, is trak 2.0. `main` is trak 1.2,** a different file format. Neither reads the other's files; `trak convert` rewrites a 1.2 file as 2.0. 2.0 is not tagged or released, and its type syntax may still change.

## Quick start

You need Git and Go 1.22 or later. This builds the tool, writes a 5 MB synthetic log, and reads it:

```sh
git clone -b plateau-1 https://github.com/DESX/trak.git
cd trak/go
go build -o trak ./cmd/trak
mkdir demo
go run ./cmd/sophie-gen -q --size 5MB demo/demo.trak

./trak check demo/demo.trak
./trak get demo/demo.trak defaults
./trak get demo/demo.trak defaults.model.-1 --at 100   # a setting: its last item
./trak search demo/demo.trak "syntax error" --max 3
./trak serve demo
```

The last command prints an address. Open it in a browser, press **+**, choose "On the server…" and pick `demo.trak`. Ctrl-C stops it.

## What a file looks like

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

After every few thousand events, or every MiB, the file has an **index line**, which says where each item is. It repeats what the events already say, and makes three things fast in a file of any size: opening it, jumping to any row of any list, and going back to any moment.

[docs/DECISIONS.md](docs/DECISIONS.md) records why the format is as it is, and [docs/EVENT_SIZE.md](docs/EVENT_SIZE.md) what each event costs in bytes.

## With Bittle and Sophie

- [Bittle](https://github.com/DESX/bittle) is a kernel and engine for agent harnesses. Its engine keeps settings, sessions and turns in one trak file through the Go library.
- [Sophie](https://github.com/DESX/sophie) is an application built on Bittle's engine. All its sessions and settings are in one trak file.

trak depends on neither, and knows nothing about their schemas. `sophie-gen` writes synthetic logs in the shape of [an earlier Sophie design](docs/sophie.md), for tests.

## Go

In a new folder:

```sh
go mod init example
go get github.com/desx/trak/go@plateau-1
```

Without `@plateau-1`, Go fetches the released 1.1. Save this as `main.go`, then `go run .`:

```go
package main

import (
	"fmt"
	"log"

	trak "github.com/desx/trak/go"
)

const schema = `
root ci {
  builds: list(build),
}

object build {
  user: str,
  status: list(enum(running, ok, failed)) = running,
  log: text,
}
`

func main() {
	w, err := trak.OpenWriter("ci.trak", schema, nil) // opens the file, or creates it
	if err != nil {
		log.Fatal(err)
	}
	defer w.Close()

	build, err := w.Append("builds", map[string]any{"user": "ann", "log": "Compiling core..."})
	if err != nil {
		log.Fatal(err)
	}
	if _, err := w.Append(build.Path+".status", "failed"); err != nil {
		log.Fatal(err)
	}

	before, err := w.At(build.Version) // the state right after the build was added
	if err != nil {
		log.Fatal(err)
	}
	was, _ := before.Text(build.Path + ".status")
	is, _ := w.Latest().Text(build.Path + ".status")
	fmt.Printf("%s was %s, is %s\n", build.Path, was, is) // builds.0 was running, is failed
}
```

There is also `Remove`, `AsOf` for a time, `Subscribe` for what changes, `Search`, `Together` for appends that must all be there after a crash or none, and `Decode` and `Items` to read items into Go structs. The whole API is in [docs/INTERFACE.md](docs/INTERFACE.md), and [docs/COOKBOOK.md](docs/COOKBOOK.md) has tested recipes for groups, history, following a file and recovering from damage.

## The CLI

```sh
go install github.com/desx/trak/go/cmd/trak@plateau-1
```

| Command | Does |
|---|---|
| `trak check FILE` | Validates every record, value and index line |
| `trak stat FILE` | Sizes, and bytes per thousand appends |
| `trak schema FILE` | Prints the schema |
| `trak get FILE PATH [--at V]` | A value, a list's length, or an object's fields, now, at a version or at a time |
| `trak search FILE TEXT [--under PATH] [--max N]` | Finds text in values, ignoring case, newest first; 100 hits unless `--max` says otherwise |
| `trak convert OLD NEW` | Rewrites a trak 1.2 file as 2.0 |
| `trak serve DIR [--addr A] [--prefix /p]` | The viewer, for the `.trak` files under DIR |

The command only reads: files are made and appended to through the Go library. `.` is the root's path. `get` on a list prints how many items it has, so for a setting's current value ask for its last item: `trak get ci.trak builds.0.status.-1`. A setting with no items reads as its default, which `get` can't show; `trak schema` has it. `--at` takes a version, or a time such as `2026-11-13T09:00:06Z`; a time without `Z` or an offset is local. `check` fails on a file whose end a crash tore off, which readers and writers take in their stride. [docs/COOKBOOK.md](docs/COOKBOOK.md) has these, and recovering from damage, worked through.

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

`trak serve DIR` prints the address to open. It has no login: by default only your own computer can reach it.

- **Files.** A pane on the left lists the files you have opened, with their full paths; **+** opens one from the server or from your computer. The server's picker shows each file's description.
- **Tabs.** The first tab is the root, as a tree. Right-click any list to open it as a **table**: one row per item, one column per leaf, nested objects as collapsible spanning headers. Or open it as a **tree** whose scrollbar steps through its items. An object's tree steps through the versions that changed it.
- **Removed items** are left out of trees, and struck out in tables.
- **Log.** The file as text, from any version.
- **Follow.** A file is shown as it was when opened. The **Follow** button checks for new appends every 2 seconds.

Every view has a URL. The viewer knows nothing about any schema: everything comes from the file, descriptions included. Its own version is in the status bar.

The debug panel, the request counter at the bottom right, lists every byte range read.

## What has been run

On 2026-12-19, on one Linux machine, with 2.0:

- The Go tests, the JavaScript tests, and `go vet` for Linux and Windows pass.
- A generated file of 2.4 GB and 2 million events: written, reopened after a torn write, and checked whole. Cold, any past row took 42 to 81 ms; the current state took 11 ms.
- The viewer's test passes in headless Chromium on that file. Its slowest jumps and steps miss the test's own speed targets.
- `trak convert` on parts of two generated 1.2 files; the result was compared with what the 1.2 library reads.

Since 2026-12-24 the CI workflow also runs for this branch: the Go tests on Linux, macOS and Windows, the JavaScript tests on Node 18, 20 and 22, and the viewer's test. The viewer's test also passed on a generated 400 MB file on this machine, within all its speed targets.

Not run: other browsers, files over 2.4 GB, and the whole of a multi-gigabyte conversion. [docs/STATUS.md](docs/STATUS.md) has the numbers and the known weak spots. [bench/README.md](bench/README.md) is about 1.2.

## Tests

From the repository's root:

```sh
(cd go && go test ./...)      # library, CLI, converter, generator, conformance files
(cd js && npm test)           # the JavaScript reader, against the same files; Node 18 or later
```

The viewer's test needs a Chromium that Playwright installs:

```sh
cd viewer/test && npm ci && npx playwright install chromium && TRAK_STRICT=0 npm test
```

`TRAK_STRICT=0` reports the speed targets instead of failing on them. The files in [conformance](conformance) are written by `go test -run TestVectors -update`.

## License

[MIT](LICENSE)
