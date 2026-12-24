# Simplify: what each part costs, what overlaps, what went

An architecture pass made on 2026-12-24 by reading: three fresh reviewers read the Go reader, the Go writer and tools, and the JavaScript, each without the others' notes, and checked every "unused" claim by grep over trak, Bittle and Sophie. Static checks agreed: `staticcheck -checks U1000` finds no unused Go code, and `deadcode -test` finds only `Group.Restore`, which is public API no test called.

The file format and the public API are unchanged.

## The short answer

trak has little dead code. What it had was duplication: the same path walk written three times in Go and twice in JS, the same fsync block three times, the same file opening twice in the server, the same number box three times in the viewer. Merging those is the gain, more in readability than in lines.

The "8,000 lines of JavaScript" is about 3,900 written by hand. The rest is `go/cmd/trak/ui`, a copy that `go generate` makes so the Go binary can embed the viewer; `go:embed` can't reach above the module root `go/`, and moving the module would change its import path. A test fails when the copy is stale. That stays as it is, and is left out of the counts below.

## What each part does and costs

Lines of code without tests, before this pass (plateau-1 at 5409790). The Go library's 5,855 counts the lock files and doc comments; `cat go/*.go` without tests gives 5,582.

### Go library, 5,855

| File | Lines | What it does |
|---|---:|---|
| file.go | 925 | The reader: the File and its state (the last index line and the appends after it), reading a line backwards, the schema chain, finding the end (`advance`, `moveTo`), applying appends, removals, versions by time, the caches, and telling damage from a torn tail. The core; no fat. |
| writer.go | 885 | OpenWriter, Append, Remove and Restore, Bulk, Together and Group, value encoding, the output buffer, value checks. |
| schema.go | 767 | The schema language: lexer, parser, type checks, slots, and the rules for changing a schema. |
| index.go | 700 | The index line: parsing its nodes, reading the 16-way tree, writing a new line. |
| view.go | 634 | View, Object, List, Leaf: paths, Range, Values, defaults, Dump. |
| follow.go | 477 | Refresh, Wait, Changes with the skip through the index, Subscribe, Search. |
| decode.go | 408 | Go structs in and out, and Items. |
| format.go | 280 | Footer lines, the layout of an append's leaves, the framing of texts. |
| check.go | 182 | Check: replays the file and requires each index line to match byte for byte. |
| timestamp.go, vlq.go, errors.go, jump.go, lock_*.go | 337 | Small helpers. |

### Go commands and internal packages, 1,842

| Part | Lines | What it does | Keep? |
|---|---:|---|---|
| cmd/trak main.go | 282 | `check`, `stat`, `schema`, `get`, `search`, `convert` | yes |
| cmd/trak serve.go | 325 | The read-only viewer server with the embedded viewer | yes |
| internal/convert | 534 | Reads a 1.2 file and writes it as 2.0 | yes: the migration path the docs promise while 1.2 files exist; self-contained and tested. Dropping it after 2.0 ships is the owner's call |
| internal/sophie + cmd/sophie-gen | 961 | A deterministic generator of large synthetic logs | yes: the only source of big files for CI's 200 MB check, the viewer end-to-end test and every measurement in STATUS |

### JavaScript, 3,857 by hand

| File | Lines | What it does |
|---|---:|---|
| js/src/file.js | 785 | The JS reader's core: opening and tail recovery, the index tree, moments (versions by time, next change), and the view classes |
| js/src/schema.js | 403 | The schema language again, for the browser |
| js/src/source.js | 233 | Byte sources (bytes, blob, HTTP Range, the server's batched read) and the block cache |
| js/src/format.js, nodes.js, vlq.js, errors.js, node.js, index.js | 365 | Lines, nodes, VLQs, errors, a Node file source, the exports |
| viewer/table.js | 707 | The virtual table: column groups, fit, resize, drag, hide, saved layout |
| viewer/app.js | 453 | Panes, file picker, routing, tabs, breadcrumbs, follow |
| viewer/tree.js | 337 | The object tree over versions or items |
| viewer/util.js, schema.js, log.js, scroll.js, version.js | 574 | Helpers, the schema page, the raw log, the scrollbar |

The two readers, Go and JS, are the one deliberate duplication: the viewer reads files in the browser straight from byte ranges, with no server logic. The conformance vectors in `testdata/` hold them to the same answers.

## Public API that no user calls

Bittle and Sophie are the users; Sophie imports trak only through Bittle. Grep of their current source finds no call to these. They stay: removing public API needs Bittle's agreement, and most are small, documented, and used by trak's own commands or tests.

- Go, used only inside trak: `Dump`, `View.Root`, `Object.Leaves`, `Leaf.Bytes`, `Leaf.Num`, `Leaf.Bool`, `CheckReport`, `Report`, `CheckOptions`, `FooterStats`, `TimestampLayout`, `ParseTimestamp`, `FormatTimestamp`, `DecodeVLQs`, `AppendVLQ`, `Jump`, `Magic`, `NewFile`, `File.Record`, `File.Refresh`, `List.Number`, `Type.Lists`, `ListRef`, `IsLeaf`, `IsName`, `TypeString`, `ValidNum`.
- Go, not yet used by Bittle but asked for or about to be: `Together`, `Group`, `Items`, `Object.Decode`.
- Go error types: only `ErrClosed` is compared by Bittle. The others are documented and stay.
- JS: the package is private and neither user imports it. `HttpSource` (with the server's `/viewer/files/` Range endpoint) and `NodeFileSource` have no user in the repo; they are what the README offers for reading a file over plain HTTP or from Node, so they stay. `isName` had no caller anywhere and went.

## What was changed

Each in its own commit on plateau-1, between 9d714c9 and 8980bcc.

**Go reader**
- *One walk from a path to its lists.* `findList`, `indexKey` and the index writer each turned a path into list slots and item numbers by hand, parsing an item number with `splitItem("x."+seg)`. Now `nextList` and `itemNumber` do it once.
- *`firstIndex` takes a predicate that can fail.* Two callers had smuggled an error out of a `bool` predicate through a captured variable.
- *`lastLine`.* `lineAt` and the read window both found the last line of their bytes; now one function does.
- *`Search` in named parts.* A 95-line function became about 50 lines, with `passUnchanged` (the skip under a path) and `prefilter` (the raw-byte test) named.
- *`moveTo` on a fork.* It used to change the state in place and, on failure, rebuild it by calling itself from the start; that rebuild ignored its own error and could leave the state nil. It now applies new records to a copy and publishes it only if all of them hold. A refresh that finds new appends costs a little more (about 50 µs at the worst point between index lines, against 12); one with nothing new costs the same.
- *Check* reads backwards through the window and builds its view with `viewOf`, like the rest.
- `appendVLQs` folded into `DecodeVLQs`, its only caller.

**Go writer and server**
- One `sync` instead of three copies of fsync-then-fail, and a test that runs it (`TestSync`); no test had set `Options.Sync`.
- One `objectValue` for "a map, or a struct made into one", which `add` and `object` each wrote out.
- `serve.go` opens a file in one place for its two handlers.
- `slices.Contains` for `hasWord`; `setLeaf` checks presence once.

**JavaScript**
- One async `firstIndex` instead of a sync and an async copy.
- `State.clone()` for the copy `moveTo` writes out; a simpler `TLeaf.present`.
- Viewer: one `gotoInput` for the row, version and item boxes, which were written three times; `kindOf` asks `Schema.field` instead of walking the schema itself; `findCol` (never called), `leafCols` and `fmtBytesShort` gone.
- `isName` export gone.

**Lines, before and after**

| | Before | After |
|---|---:|---|
| Go library (`go/*.go`, no tests) | 5,582 | 5,644 |
| cmd/trak | 607 | 606 |
| js/src | 1,786 | 1,770 |
| viewer (`*.js`) | 2,071 | 2,031 |

The Go library grew by 62 lines: the merged code is a little shorter, and the named helpers that replace it carry doc comments. That was the choice asked for: readability over count. The parts that read hardest before, `moveTo`'s rebuild and `Search`, are the ones that changed most.

**Checks run:** `go vet`, all Go tests, the race detector on the group, follow, torn-tail and damage tests, 20 s of fuzzing, the JS tests, the viewer end-to-end test on a 40 MB file (all targets met). Search output byte-identical before and after on a 300 MB file. A kill test, 40 SIGKILLs of a writer in the middle of groups, half with fsync on: every group whole or absent, nothing lost, `check` clean after the next writer opens it. A kill is not a power cut: the operating system still writes what it was given, so this shows the reader's and writer's recovery, not the disk's.

## Left alone, and why

- **Three backward line scanners in JS** (`back`, `advance`, `Blocks.lineBefore`): each serves a different purpose.
- **Schema walkers** in format, view and schema: they differ in what they do at an absent optional object.
- **A base class for the viewer's four views:** their `show` differ enough that it would hide more than it shares.
- **`appendStamp` beside `FormatTimestamp`:** a deliberate fast path, tested against the slow one.
- **The converter's own leaf framing:** it is the 1.2 framing, not 2.0's.
- **`maxOf` in cmd/trak:** a local variable there is called `max`.
- **bench/README.md:** already marked as 1.2 history.
