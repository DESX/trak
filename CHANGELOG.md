# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).
The format has its own version, in the first line of every file. The libraries' version
is separate since trak 2.0.

## [Unreleased]

### Fixed

- The JS reader reads a damaged file as the Go reader does. It read whole index lines it
  only walked over, so a damaged one failed earlier versions that Go reads; it now reads
  only their headers. And it accepted, and showed wrong values for, versions Go refuses:
  it now checks, as Go does, that a stretch between index lines holds no index line and
  only consecutive versions, that a removed item exists, and that a list's item is one
  value. Found by `js/test/random-damage.sh`, which compares the two readers on files
  spoiled at random, also while they grow.
- `TestRandomDamage` takes `TRAK_SEED`, and a failure names it.
- `File.Damage` and the JS `damage()` read what follows the last record in pieces, with
  one buffer. A line longer than 8 MiB is looked at for what is left of a record before
  all but its last 4 MiB are let go, and a file that ends in such a line, whole and
  starting like a record's line, is damaged, not torn: a writer never cuts it. A tail of 80 MB
  without LF made Go allocate 80 MB at once; now 31 MB in all, and no more for a longer
  one (DECISIONS E44). `trak serve` keeps each file's description until it changes, so
  listing a folder doesn't look for damage each time.
- `trak serve`, on 1.2 files: a conversion that fails for a reason outside the file, such
  as a full disk, is tried again after 30 s, and the viewer keeps waiting; only a damaged
  file gets the refusal. The converter's version is part of a copy's name, so a newer one
  makes the copies again. Servers sharing a cache each convert in a folder of their own.
  A copy is opened and deleted under one lock, so a request never gets one that is gone.
  A server deletes only copies older than its own, and makes its copy again if it is
  deleted, or uses the copy another server made. What a conversion left when its
  server stopped is removed while servers run; a conversion at work, even one only
  reading, keeps its folder.
  The listing keeps no error that may pass, nor the description of a file's old state.
- The browser test fails when no browser starts, where it cancelled its tests and passed.

## [2.0.0] - 2026-12-24

The JS reader and the viewer are 2.0.0. The Go module keeps its path,
`github.com/desx/trak/go`, and has no tag of its own: take it by commit. A Go tag
`v2.0.0` would need the path `.../go/v2`. Moving from 1.2, and for Bittle from the
build it pinned: [docs/MIGRATING.md](docs/MIGRATING.md).

A new format, trak 2.0. `trak convert` rewrites 1.2 files. See
[docs/ASSESSMENT.md](docs/ASSESSMENT.md) for why, and [SPEC.md](SPEC.md).

### Added

- **Removal.** An item can be removed from a list, and restored. The past keeps it.
- **Defaults** in the schema, for values and for lists of values.
- **Schema changes.** `OpenWriter` can give a file a newer schema.
- **Views**: the state now, at a version, or as of a time, all read alike. A view never
  changes, and many goroutines can read while one writes.
- **Subscriptions**: `Subscribe`, `Wait` and `Changes`, in the writer's process or another.
- **Search**: `File.Search`, and `trak search`.
- `Writer.Bulk`, for writing a great many events at once.
- A `bool` type, `true` or `false`. The writer takes a Go `bool`, and `Leaf.Bool` reads one.
- Go structs: `Object.Decode` fills one from an item, `Append` takes one, and `Items`
  reads rows of a list into a slice.
- `Writer.Together`, for appends that belong together: after a crash the file holds all of
  them or none. Each line of a group but the last starts with `=&[`.
- `trak convert`, and `trak get --at` with a time.
- The JS reader and the viewer (UI 2.0.0) read the same things: removed items, defaults,
  and the state at any version.
- **The viewer still shows trak 1.2 files**: `trak serve` converts each one, once and in
  the background, into a cache (`--cache`), and serves the copy (DECISIONS E37).

### Changed

- **Each event's line** holds only its path, version, time and lengths: about 70 bytes, down
  from about 280 (reference) or 180 (delta) on the same kind of small log, and from more in
  large ones. The copied tree paths are gone.
- **An index line** after 4000 events or 1 MiB takes their place. With many small lists it
  was as large as the events at 1000 (DECISIONS E31).
- **Type syntax**: `list(T)`, `opt(T)` and `text`, for `event T`, `T?` and `|str`.
- The root holds only lists, and version 0 is the empty file.
- `OpenWriter` creates the file if it isn't there. `Create` is gone.
- A clock that steps back no longer makes an append fail: it gets the last event's time.
- **Memory stays bounded** in a long-running writer or reader: about 80 MB after 3 million
  appends over 2,000 lists, where it grew past 1.3 GB (DECISIONS E36).
- **`List.After(version)`**: the first row appended after a version, from the index alone, so
  a reader that starts again can read only what is new since a point.
- **A value equal to its default isn't written** in an object; it reads the same. With
  defaults on an often-written object's fields, its appends are much smaller (DECISIONS E33).
- **Type syntax decided:** `list` for settings and logs, `str` and `text`, `opt(T)`
  (DECISIONS E15, E16, E32). The event line stays as it is (E34).
- A simplification pass: duplicated code merged in the Go and JS readers, the writer and
  the viewer, with no change to the format or the Go API. Reading a long list the first time
  is about a fifth faster. See [docs/SIMPLIFY.md](docs/SIMPLIFY.md).

### Fixed

Found by an independent review; the first four could lose data.

- A writer no longer cuts whole records off after a damaged one: it refuses the file
  (DECISIONS E38). `File.Damage` tells a reader that a file holds more than it shows, and
  the `trak` commands warn. Finding the damage takes one walk, not one per later record.
- The writer also refuses when two schemas follow the damage, when the LF before a removal
  is damaged, and when the last line of a group is (E42). When it refuses a schema, it no
  longer cuts off a torn end first.
- `File.Damage` no longer panics when another goroutine's `Refresh` runs at the same time,
  and reading a file with a damaged index line returns an error where it could panic.
- Opening is fast again after a torn text of many lines like records, and in JS after
  damage with many records behind it or a long unfinished group: one walk each.
- `trak convert` refuses a damaged 1.2 file, where it dropped every event after the damage
  without a word, and reports the bytes of an unfinished append it leaves out (E39).
- `Bulk` ends when fn panics. Appends after it were held in memory and reported as written.
- `Together` drops the group when a write in it failed, even if fn passes over the error.
- JS: a slow read from before a refresh no longer puts the old end of the file in the cache.
- Items keep the default of a field when a later schema drops it (E40).
- An `opt` object newer than an item is absent from it, also if its fields have defaults (E41).
- A first append dated before 1970 keeps its time.
- JS: finding the end of a damaged file takes one walk, as in Go: 18 s to 0.2 s at most on
  3,000 appends. `TrakFile.damage()` says what is wrong, as `File.Damage` does. The viewer
  shows a notice on a damaged file, with how much of it is shown, and marks it in the
  picker. A damaged 1.2 file gets a plain refusal instead of a wait (DECISIONS E43).

### Removed

- Writer policies, and per-object version numbers.
- The JS export `isName`, which nothing used.

## [1.2.0] - Unreleased

A new format: trak 1.2 holds one versioned tree, not a table per type. It
doesn't read or write 1.0 or 1.1 files, and the libraries that did are gone.

### Added

- **SPEC.md**, trak 1.2: one root object whose event lists are append-only, every
  append a full version written by path copying, any field of any version in
  O(log n) reads. [docs/DECISIONS.md](docs/DECISIONS.md) records where it differs
  from the draft it started from.
- **Go**: writer with two policies (reference and delta), reader, and check, which
  verifies every version as an exact path copy of the one before.
- **JavaScript reader** over memory, `File`, HTTP Range and `trak serve`, batching
  every read in one turn of the event loop into one request.
- **sophie-gen**: synthetic logs of [Sophie](docs/sophie.md) at any size, from a
  seed and a policy.
- **trak serve** and a new viewer: a pane of open files, and tabs of tree, table
  and log views. Every view has a URL, and a debug panel lists every byte range
  read. The viewer has its own version, shown in the status bar: UI 1.2.1.
  The schema has its own structured view, and lists of values, such as
  settings, show their current value in the tree.
- A file description: comment lines at the start of the schema, followed by a
  blank line. `sophie-gen` writes its flags and policy there.
- Conformance vectors, written by the Go tests and read by the Go and JS tests.
- A browser test that times the viewer's responsiveness targets on each file, and
  bench/README.md with the policy comparison.

### Removed

- The Python and C++ libraries, the 1.1 JavaScript reader and viewer, families,
  lists and maps as values, and `@` annotations.

## [1.1.0] - 2026-11-10

The first release. Version 1.0.0 was never released; its changes are folded in
here.

### Added

- **SPEC.md**, trak 1.1. It includes the clarifications D1 to D6 and the event
  families of D7 in [docs/DECISIONS.md](docs/DECISIONS.md):
  - D1: how type prefixes and suffixes bind
  - D2: raw map keys in paths
  - D3: map entries with no leaves
  - D4: repeated map keys
  - D5: no leading zeros in VLQs
  - D6: `{}` as an empty object or the map prefix
  - D7: event families: `build.step` is a child of `build`, every event
    records its row in each enclosing family, and a family's row `m` is found
    in O(k log n). Seeks by any non-decreasing key are O(log n).
- **Python library** `trak-log` (import `trak`), Python 3.10 or later, with no
  dependencies. It includes a reader, writer and `check`.
- **Go library** `github.com/desx/trak/go`, Go 1.22 or later, with no
  dependencies outside the standard library. It includes a reader, writer and
  `check`, plus native fuzz targets.
- **C++17 library**, the CMake target `trak::trak`, with no dependencies. It
  includes a reader, writer and `check`, plus a libFuzzer target.
- **JavaScript reader** for browsers and Node.js 18 or later, with no
  dependencies, reading through byte sources (File, HTTP Range, memory).
- In every library: family tables, `prev()`, file-order paging with cursors
  (`before` and `after`), write positions (`n` and offset), and directory
  fsync on create with `sync`.
- **`trak` command line tool**, with `types`, `schema`, `cat` (and
  `cat --family`), `export`, `tail -f`, `check` and `serve`.
- **Web viewer**, served by `trak serve`: a log view and virtual-scrolling
  tables for types and families, reading only the byte ranges it shows.
- **Conformance suite** with 41 valid, 23 invalid and 30 write vectors, shared by
  all four libraries.
- **Cross-implementation property tests:** every writer produces identical bytes,
  and every reader decodes every writer's files, families included.
- **Navigation bound tests** on 1M-event files, browser end-to-end tests of the
  viewer, and benchmarks in [bench/](bench).

[Unreleased]: https://github.com/desx/trak/compare/v1.1.0...HEAD
[1.1.0]: https://github.com/desx/trak/releases/tag/v1.1.0
