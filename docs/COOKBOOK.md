# trak cookbook

Short recipes for trak 2.0, from Go, the shell and JavaScript. Every block here is run by a test, so what it shows is what you get: the Go blocks are lines of [go/cookbook_test.go](../go/cookbook_test.go), the shell blocks run in `go/cmd/trak`'s tests, and the JavaScript blocks in [js/test/cookbook.test.js](../js/test/cookbook.test.js).

Three things first:

- **The `trak` command only reads.** It checks, prints and searches files, and serves the viewer. Files are made and appended to through the Go library; there is no `trak append`.
- **A setting is a list.** `status: list(enum(running, ok, failed)) = running` is a value that changes: each change is an item, and the current value is the last item that isn't removed, or the default if there is none. A field that isn't a list is written once, with its object, and never changes.
- **Paths** name everything: `builds.1.status.0` is item 0 of the `status` list of item 1 of `builds`. In lookups, `-1` is the last item that isn't removed.

The Go recipes use the schema from [What a file looks like](../README.md#what-a-file-looks-like) in the README, as the constant `schema`. Their clock is fixed, so that times print the same every run; leave `Options` out, or pass `nil`, for the real one.

## Go

### Make a file, append, read a setting

`OpenWriter` creates the file, or opens it and cuts off a torn end. Append to a list by its path; the returned `Append` says the new item's path and the version.

```go
w, err := trak.OpenWriter(name, schema, &trak.Options{Now: clock()}) // leave out Options for the real clock
if err != nil {
	log.Fatal(err)
}
defer w.Close()

b, err := w.Append("builds", map[string]any{"user": "ann", "log": "Compiling core..."})
if err != nil {
	log.Fatal(err)
}
fmt.Println(b.Path, b.Version, b.Time.Format(time.RFC3339))

v := w.Latest()
status, _ := v.Value(b.Path + ".status") // a list(...) with a default is a setting
fmt.Println(status, status.Default)

w.Append(b.Path+".status", "failed") // change it: append to its list
w.Append("name", "nightly")
v = w.Latest()
status, _ = v.Value(b.Path + ".status")
name, _ := v.Text("name")
fmt.Println(status, status.Default, name)

_, err = w.Append(b.Path+".status", "broken")
var ve *trak.ValueError
fmt.Println(errors.As(err, &ve), err)
// Output:
// builds.0 1 2026-11-13T09:00:01Z
// running true
// failed false nightly
// true builds.0.status: "broken" is not one of running, ok, failed
```

`Value` on a list of values gives its current value; `Text` is the same as a string. A new object's lists start empty: append to `builds.0.status` after `builds.0` exists, not inside the map. A second `OpenWriter` on the same file, in any process, gets `trak.ErrLocked`.

The next recipes start from a file with three versions: `builds.0` by ann (version 1), its status set to `failed` (2), and `builds.1` by bob (3).

### Appends that belong together

`Together` writes its appends as one: after a crash the file has all of them or none, and readers see them at once. If `fn` returns an error, nothing it appended is kept.

```go
w, err := trak.OpenWriter(name, "", nil) // "" keeps the file's schema
if err != nil {
	log.Fatal(err)
}
defer w.Close()

// Both appends, or after a crash neither.
err = w.Together(func(g *trak.Group) error {
	if _, err := g.Append("builds.1.status", "ok"); err != nil {
		return err
	}
	_, err := g.Remove("builds.0")
	return err
})
fmt.Println(err, w.Version())

// An error from fn keeps nothing.
err = w.Together(func(g *trak.Group) error {
	g.Append("builds.1.status", "failed")
	return errors.New("changed my mind")
})
s, _ := w.Latest().Text("builds.1.status")
fmt.Println(err, w.Version(), s)
// Output:
// <nil> 5
// changed my mind 5 ok
```

Each append in a group still has its own version: the group made versions 4 and 5. `Remove` hides an item from then on; it stays readable by its path, and in every earlier version. `Restore` brings it back.

### History: a version, a time, what changed

A `View` is the whole state at one moment. `Latest`, `At(version)` and `AsOf(time)` give one, and everything reads the same through each.

```go
f, err := trak.Open(name) // read only; works while another process writes
if err != nil {
	log.Fatal(err)
}
defer f.Close()

then, _ := f.At(1) // right after version 1
s, _ := then.Text("builds.0.status")
fmt.Println(then.Version(), s)

then, _ = f.AsOf(time.Date(2026, 11, 13, 9, 0, 2, 500e6, time.UTC)) // the last version at or before
s, _ = then.Text("builds.0.status")
fmt.Println(then.Version(), s)

// Every append after version 1, under one path ("" for all).
f.Changes(1, f.Version(), "builds", func(a trak.Append) error {
	fmt.Println(a.Version, a.Op, a.Path, a.Time.Format("15:04:05"))
	return nil
})

// The rows of a list, each with the append that made it.
builds, _ := f.Latest().List("builds")
builds.Range(0, builds.Len(), func(m uint64, item any) error {
	b := item.(*trak.Object)
	c, _ := b.Created()
	user, _ := b.Text("user")
	fmt.Println(m, user, c.Version)
	return nil
})
fmt.Println(builds.After(2)) // the first row appended after version 2
// Output:
// 1 running
// 2 failed
// 2 added builds.0.status.0 09:00:02
// 3 added builds.1 09:00:03
// 0 ann 1
// 1 bob 3
// 1 <nil>
```

`Range` goes by row, over the items that aren't removed, and gives each item's number `m`; `RangeAll` goes by number, removed ones included. `Len` counts the rows, `Count` every item ever added. Times are UTC in the file; `AsOf` takes any `time.Time`. To read rows into structs, see `Decode` and `Items` in [INTERFACE.md](INTERFACE.md#read-a-view).

### Follow a growing file

A subscription is a place in the log: `Next` waits for appends under a path and returns all of them since the last call, so a slow reader misses nothing.

```go
// Everything under "builds" after the version we have read.
sub := f.Subscribe("builds", f.Version())

go func() { // another program, or another goroutine, writes
	w, err := trak.OpenWriter(name, "", nil)
	if err != nil {
		log.Fatal(err)
	}
	defer w.Close()
	w.Append("builds.1.status", "ok")
	w.Append("name", "nightly") // not under "builds"
	w.Append("builds", map[string]any{"user": "cy", "log": ""})
}()

ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
defer cancel()
for seen := 0; seen < 2; {
	appends, err := sub.Next(ctx) // waits; returns everything new since the last call
	if err != nil {
		log.Fatal(err)
	}
	for _, a := range appends {
		fmt.Println(a.Version, a.Path)
		seen++
	}
}
// Output:
// 4 builds.1.status.0
// 6 builds.2
```

`f` here is a reader from `trak.Open`. In the writer's own process `Next` wakes at once; a reader elsewhere looks every quarter of a second. Read what an append wrote with `f.Latest().Get(a.Path)`.

### A crash: a torn end

A crash during an append leaves part of it at the end of the file. Readers leave it out, `Damage` is nil, and the next `OpenWriter` cuts it off. Nothing that was finished is lost.

```go
// A crash in the middle of an append leaves part of it at the end.
fh, _ := os.OpenFile(name, os.O_APPEND|os.O_WRONLY, 0)
fh.WriteString("user: cy\n--[ log ]--\nCompil")
fh.Close()

f, _ := trak.Open(name)
fmt.Println(f.Version(), f.Damage()) // a reader leaves the torn end out; that is no damage
f.Close()

w, err := trak.OpenWriter(name, "", nil) // a writer cuts it off
fmt.Println(err)
w.Close()
// Output:
// 3 <nil>
// <nil>
```

### Damage: recover what comes before it

Damage is different: whole records follow bytes that aren't one, as when a byte is changed or a block of the disk is lost. A reader shows the state up to the damage and `Damage` says why. `OpenWriter` refuses the file with a `*trak.FormatError` and leaves it as it is, since cutting it would throw away the records after the damage. `Offset` is where the damage starts, and everything before it is a valid file.

```go
// Damage in the middle: a byte changed, a block of the disk lost.
b, _ := os.ReadFile(name)
os.WriteFile(name, []byte(strings.Replace(string(b), "status: failed", "status: fai!ed!", 1)), 0o644)

// A reader shows what comes before the damage, and says so.
f, _ := trak.Open(name)
fmt.Println(f.Version(), f.Damage())
f.Close()

// A writer refuses the file and leaves it as it is.
_, err := trak.OpenWriter(name, "", nil)
var fe *trak.FormatError
fmt.Println(errors.As(err, &fe), fe.Offset)

// To go on writing, keep the damaged file and start a copy of its first part.
// What follows the damage is in the old file only.
os.Rename(name, name+".damaged")
old, _ := os.ReadFile(name + ".damaged")
os.WriteFile(name, old[:fe.Offset], 0o644)
w, err := trak.OpenWriter(name, "", nil)
fmt.Println(err, w.Version())
w.Close()
// Output:
// 1 the file is damaged here: a record follows at byte 331 (at byte 316)
// true 316
// <nil> 1
```

The records after the damage can't be put back into the copy: their versions and item numbers would no longer follow on. They stay readable as text in the old file. A changed byte that keeps the record's shape, such as `status: ox` for `status: ok`, isn't seen by readers at all; only `trak check` finds it.

## The shell

Build the command as in the README's [quick start](../README.md#quick-start), and put it on your `PATH`. The shell recipes run from the repository's root on a copy of one of its sample files, a CI log with six builds, settings, a removal and a group:

```console
$ cp conformance/valid/011-group.trak ci.trak
$ trak check ci.trak
ci.trak: ok, 16 versions, 2441 bytes, checked in ...
$ trak get ci.trak .
name: 0 items
builds: 5 items, 1 removed
config.retries: 1 items
config.motto: 1 items
```

`.` is the root. `trak schema ci.trak` prints the schema, and `less ci.trak` shows the whole file: it is text.

### Read values and settings

`get` prints a value, an object's fields, or a list's count. For a setting's current value, ask for its last item, `-1`:

```console
$ trak get ci.trak builds.1
builds.1.user: u1
builds.1.log: line 1… (26 bytes)
builds.1.host.name: h
builds.1.host.cores: 1
builds.1.host.os: linux
builds.1.status: 2 items
builds.1.steps: 0 items
$ trak get ci.trak builds.1.status
builds.1.status: 2 items
$ trak get ci.trak builds.1.status.-1
ok
$ trak get ci.trak config.retries.-1
3
```

A setting that was never set, like `name` here, has no items, so `get` can't show its default (`"ci"`, in `trak schema`); the Go and JavaScript readers give it. A long text is cut short in an object's listing; ask for it by its path to get all of it.

### History: at a version or a time

`--at` takes a version, or a time. A time with `Z` or an offset is exact; one without, such as `"2026-11-13 09:00"`, is in your local time zone, while the file's times are UTC.

```console
$ trak get ci.trak builds.1.status.-1 --at 8
running
$ trak get ci.trak builds --at 2026-11-13T09:00:06Z
builds: 3 items
```

Don't pass a time in the file's own form, `20261113T090006.000Z`: `--at` reads it as local time, not UTC. Use `2026-11-13T09:00:06Z`.

A removed item is still there by its path. `builds.2` was removed at version 15:

```console
$ trak get ci.trak builds.2.status.-1
running
$ trak get ci.trak builds.2 --at 14 | head -1
builds.2.user: u2
```

### Search

`search` finds text in values, ignoring case, newest first, and prints the path of each value it is in:

```console
$ trak search ci.trak "BUILD 1"
builds.1.log: line 1 --[ log ]-- build 1
$ trak search ci.trak line --under builds.3
builds.3.log: line 1 --[ log ]-- build 3
```

That log really holds a line `--[ log ]--`. A value may hold anything, the file's own marks included: lengths, not marks, say where it ends.

### Follow a growing file

There is no `trak follow`: each command reads the file as it is when it runs. For each append as it comes, use `Subscribe` in Go, or the viewer's **Follow** button.

### A torn end, and damage

A torn end is what a crash leaves. Readers leave it out; `check` reports it and exits 1:

```console
$ head -c 2400 ci.trak > torn.trak
$ trak check torn.trak || echo "exit $?"
trak: 68 bytes after the last valid append (at byte 2332)
exit 1
$ trak get torn.trak config.motto.-1
Together.
```

The next Go writer to open the file cuts those bytes off. From the shell, `head -c 2332 torn.trak > mended.trak` does the same.

A damaged file is one with whole records after bytes that aren't one. Every command warns that it shows only the part before the damage:

```console
$ sed 's/^retries: 3$/retries: 33/' ci.trak > bad.trak
$ trak check bad.trak || echo "exit $?"
trak: the file is damaged here: a record follows at byte 1655 (at byte 1643)
exit 1
$ trak get bad.trak builds
trak: warning: bad.trak is read only up to version 9: the file is damaged here: a record follows at byte 1655 (at byte 1643)
builds: 4 items
```

The last number, `at byte 1643`, is where the damage starts. Everything before it is a valid file, which a writer can go on with; keep the damaged one, since it alone holds what came after:

```console
$ head -c 1643 bad.trak > first.trak
$ trak check first.trak
first.trak: ok, 9 versions, 1643 bytes, checked in ...
```

## The browser

### The viewer

`trak serve DIR` serves the viewer for the `.trak` files under `DIR`, on `127.0.0.1:8765` unless `--addr` says otherwise. Open the address it prints, press **+**, choose "On the server…" and pick a file; or choose a file from your own computer, which the browser reads without sending it anywhere. Right-click a list to open it as a table. Each view's URL can be bookmarked. The viewer reads a file as it was when opened; press **Follow** in the toolbar to check for new appends every 2 seconds. The README's [viewer section](../README.md#the-viewer) has the rest.

### The JavaScript reader

[js/src](../js/src) reads files in browsers and in Node, with no dependencies. Everything is async. Byte sources: `BytesSource` over memory, `BlobSource` over a `Blob` or a browser `File`, `HttpSource` over HTTP Range, `ServeSource` over `trak serve`, and, in Node, `NodeFileSource` from `js/src/node.js`. Run this from the repository's root, as `node recipe.mjs`:

```js
import { readFileSync } from "node:fs";
import { BlobSource, TrakFile } from "./js/src/index.js";
import { NodeFileSource } from "./js/src/node.js";

const f = await TrakFile.open(await NodeFileSource.open("conformance/valid/011-group.trak"));
const builds = await f.get("builds");
console.log(f.version, builds.length, builds.count);
for (const b of await builds.range(0, builds.length)) {
  const status = await (await b.get("status")).current(); // a setting's current value
  console.log(b.path, await (await b.get("user")).text(), await status.text());
}

// History: a path at a version, and the version at a time (in ms since 1970, UTC).
const v = await f.versionAsOf(Date.UTC(2026, 10, 13, 9, 0, 6));
console.log(v, (await f.get("builds", v)).length);
console.log(await (await f.get("builds.1.status.-1", 8)).text());

// A setting with no items reads as its default.
const name = await (await f.get("name")).current();
console.log(await name.text(), name.isDefault);

// When an item was made, and whether the file is damaged (null if not).
const made = await (await f.get("builds.3")).created();
console.log(made.version, new Date(made.ms).toISOString(), await f.damage());

// In a browser, a File from <input type="file"> is a Blob.
const g = await TrakFile.open(new BlobSource(new Blob([readFileSync("conformance/valid/011-group.trak")])));
console.log(g.version);
// Output:
// 16 5 6
// builds.0 u0 running
// builds.1 u1 ok
// builds.3 u3 failed
// builds.4 x running
// builds.5 u5 ok
// 6 3
// running
// ci true
// 7 2026-11-13T09:00:07.000Z null
// 16
```

`f.get(path, version)` reads at a version; leave the version out for the latest. `range(lo, hi)` reads rows by the same rule as Go's `Range`, `item(m)` an item by number, removed or not. `Date.UTC` counts months from 0, so `10` is November. In a browser, import from wherever you serve `js/src`; `TrakFile.open(await ServeSource.open("api/read", "ci.trak"))` reads a file through `trak serve`, as the viewer does.
