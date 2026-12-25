# Decisions

What was chosen, and why, where the plan or the spec left it open. The entries for 2.0 come first. Those for 1.2 follow, for the record: where the two disagree, 2.0 holds.

# trak 2.0

Started from [ASSESSMENT.md](ASSESSMENT.md): what 1.2 lacked for Bittle and Sophie.

## Format

**E1. A major version.** 1.2 readers read any newer 1.x by 1.2's rules, so a 1.3 would have been misread, not refused. The format is 2.0, and 1.2 files go through `trak convert`. Reading both would have kept the whole 1.2 reader alive in Go and JS for files that are converted once. The library keeps its own version number: a Go module tagged v2 would need a new import path.

**E2. One index instead of a tree copy per event.** 1.2 wrote a new copy of every tree node on the path with each event, so that each version had its own tree. But items never move or change, so a past state is the newest one without what came later. One index, written now and then, with a position per item, answers for every moment. That replaces 180 to 510 bytes per event with about 10.

Considered and left out: an index only at the end of the file (it would have to be rewritten), an index held only in memory (opening would read the whole file), and full snapshots (they grow with the file).

**E3. The index is redundant, and its bytes are fixed.** `check` recomputes each line and compares. A second writer can be checked the same way. A file without index lines is valid, only slower to open.

**E4. An index line after 1000 appends or 1 MiB** (4000 since E31). Opening reads back to the last one, so this bounds the work of opening, and of finding a version or a time. A smaller number costs more bytes and saves little.

**E5. No version count per object.** 1.2 objects had their own version numbers, for stepping through one object's history. They cost about a third of every footer. `Changes(after, upTo, path)` and the viewer's ◂ ▸ find the same versions by reading event lines.

**E6. The schema's length comes after it,** as every body's does. So the file opens with the schema as a person would write it, and a later schema is one more record.

**E7. A schema can change, by addition only.** 1.2 fixed it for good, and one global file can't live with that. Old items are never rewritten, so a new field needs `opt` or a default. Fields can't be renamed or dropped. To retire a field, say so in its comment.

**E8. Defaults of past moments.** A setting nobody had changed reads, as of last month, as the default of last month's schema. A setting newer than that moment reads as its present default, since there is nothing else to say.

**E9. Removal is a mark on an item, and can be undone.** Bittle and Sophie hide sessions and unhide them, so there is a restoration too. Numbers don't shift, since paths are addresses. A removed item can still be read and added to: a hidden session's script may finish.

**E10. Removing a setting's last value undoes the change.** It follows from the rule that the current value is the last item that isn't removed.

**E11. The root holds only lists.** A plain value there would need an event of its own to write it, which 1.2 had as a special first append. A default on a list does the job.

**E12. A clock that steps back** gives the event the last event's time, rather than an error. An engine must not stop because the machine's clock was corrected.

**E13. Opt and defaults share one number:** 0 for absent, else the length + 1. 1.2 wrote a flag and then a length.

**E14. No reserved extension fields.** 1.2 had a count of extra numbers in each footer, always 0. A change that needs room can change the minor version.

**E26. A group is marked on its lines, not by a record of its own.** `Together` writes `=&[` instead of `==[` on each line of a group but the last. A reader stops before an unfinished group, as it does before a torn append, so a crash leaves all of it or none. A commit record would have cost a line per group; the mark costs nothing, since the writer turns the last line's `&` into `=` when the group ends, the same length. Each append keeps its own version, so `At`, `Record` and the index are unchanged; the versions inside a group can still be opened. Considered: one version for the whole group, which would have changed every place a version names one append.

**E27. A group is made on a copy of the writer's state.** Readers in the writer's process see the group when it ends, and an error in fn drops it without a trace. Other appends wait: a group's lines must follow each other.

## Type syntax (decided 2026-12-24, INTERFACE.md §1)

The three questions left for review were settled on 2026-12-24 by the build agent, on the owner's standing rule that it decides such things itself. Each choice is what the existing code and schemas already use.

**E15. `list(T)` for everything with a history, settings included.** A setting and a log differ only in how they are read: the latest item, or all of them. Two words would have to be explained, a schema could choose wrong, and changing one's mind would mean changing the type of a field that already has items. Every schema written so far, Bittle's and Sophie's, uses `list` for both, and readers already have the two ways to read one (`List.Range`, and the current value of a list of values). `hist` or `track` would be a second name for the same storage.

**E16. `text` beside `str`, two words.** They hold the same thing and differ in how they look in the file: `str` on its name's line, `text` as a block between marks. That difference is the point of the format: a file read with `less` shows a short value where its name is and a long one as a paragraph, and one word would make the writer guess which. A field can change from one to the other. A `str` may hold a line break, as it always could, since the lengths frame it; the docs call `str` "short text", and say to use `text` for anything with lines. Refusing line breaks in a `str` would have made files already written invalid, for no reader's benefit.

**E32. `opt(T)`, not `T?`.** Every type is a word, a word with arguments in parentheses, or braces, and `opt` is one of them, so there is nothing else to learn and nothing to parse differently. 2.0 dropped 1.2's `T?` for that reason, Bittle's schemas use `opt(` 26 times and `T?` nowhere, and `opt(list(T))` reads as what it is where `list(T)?` would not.

**E28. `bool` is `enum(false, true)`** under a name of its own, so the file and the JS reader need nothing new. `true` and `false` over `yes` and `no`, since that is what Go and JSON call them.

## Library

**E17. `OpenWriter` creates, opens and upgrades.** An application passes the schema it was built with, every time. An empty schema keeps the file's.

**E18. A subscription is a place in the log, not a queue.** A slow reader can't hold the writer up or miss an event, and there is nothing to size.

**E19. Readers in another process look four times a second.** File notifications differ per system and need dependencies. The writer's own process is woken at once.

**E20. Search ignores case for A to Z only.** Full Unicode folding changes the lengths of text, and then the offsets would be wrong.

**E21. A writer refuses a damaged file.** A partial append at the end is cut off. A whole record that doesn't fit is damage, and cutting there would throw away everything after it.

**E22. `Bulk` writes 1 MiB at a time,** and wakes subscribers when it ends. It isn't a transaction: if fn fails, what it appended stays. For all or nothing, there is `Together` (E26).

**E29. Structs are matched to fields by name in any case, or by a tag.** Lists stay out of a written struct, since their items are separate appends; read, a list of values gives its current value and any list can be a `*List`. An enum that is `""` is left out when written, so it takes its default: `""` is never a word, and the zero value of a Go string would otherwise be an error.

**E45. The cookbook's examples are run from the Markdown itself.** [COOKBOOK.md](COOKBOOK.md) is for a newcomer, so each block in it must be what you get. A test reads each kind of block from the file: a ```go block must be a run of lines of `go/cookbook_test.go`, whose examples go test runs and checks; a ```console block is run with sh, the test binary standing in for `trak`, and its output compared; a ```js block is run with Node and what it logs compared with its `// Output:`. Generating the Markdown from the tests was the other way, but then the prose and the code would live in two files that a reader of either can't see together. Go blocks are excerpts rather than whole programs, so that a recipe shows its point and not its setup; the setup is in the test file, a click away. The shell blocks use a sample already in the repository, `conformance/valid/011-group.trak`, because the command can't write a file; they skip on Windows. A line ending in ` ...` matches by its start, for the time `check` prints.

**E46. Tests reach a failing disk through the writer's file, not through a seam in the library.** The mutation audit of December 2026 (tools/mutation) found faults no test noticed: a dropped fsync error, a failed index write in a Bulk, and other checks. go/unseen_test.go catches them without changing the library. It points the writer's `*os.File` at /dev/zero, which takes writes and refuses fsync (Linux only, skipped elsewhere), or at a read-only handle of the same file, whose writes fail. Seven of the planted faults can't change what a user sees, so no test catches them: f3 (`lastLine` checks the LF again), f6 (`layout` refuses a record without an item path), fmt3 (a version of 0 also starts with "0"), w18 (cutting exactly at the disk size does the same either way), fo1 (`advance` at an unchanged size reads nothing), d1 (a nil pointer's element isn't a struct either) and c4 (a file opens only if it starts with its schema). The gap check that f9 removes can't be reached from a file, since records are found back from where the next starts. It does stop a writer whose held bytes it doesn't know, as after w15, so a test calls it directly.

## Viewer

**E23. `tree:PATH@v` counts the file's versions,** for every object, since objects have none of their own now. ◂ and ▸ go to the nearest version that changed something in it.

**E24. Tables keep removed rows,** struck out, and number rows by item. The viewer is for looking at the file, and a row's number is then its address. Trees show the state at their moment, so they leave removed items out, and say how many.

**E25. No search box yet.** `trak search` covers it, and Bittle has its own widgets.

**E30. Stepping to the next change skips through the index.** A path's entry in an index line changes whenever anything under it does, and never changes back, since nodes are only ever written anew and counts only grow. So a binary search over index lines finds the stretch with the next change, and only that stretch is read. An entry may change when nothing under the path did; that costs a read, never a missed change.

**E33. A value equal to its default isn't written.** In an object, a plain field whose value is the field's default is left out, as if the writer had not given it, and the reader gives the default. This was already a valid way to write it, so the format is the same and every reader reads it the same, even after a later schema changes the default: an absent value takes the default of the schema its append is laid out by (SPEC §3). It is the part of "smaller events" that costs nothing to read by eye or with `grep`: what is written is what differs from the schema, and `grep 'inference: compaction'` still finds every such state. Two things see the difference: `Leaf.Default` is true for such a value, and `Search` doesn't find a value nobody wrote. An item of a list of values is always written, since a default isn't an item. On Bittle's shape, with defaults in its kernel schema, a kernel item's names go from 280 bytes to 44, and the file is 14% smaller. A schema without defaults writes what it always did.

**E34. The event line stays as it is.** EVENT_SIZE.md §5 would save about 48 bytes per event, from a line of 67, by giving lists short codes, times relative to the event before, and counting versions and item numbers instead of writing them. Each of those is what makes a line say, alone, what it is: `grep sessions.8` finds a session's events, the time can be read off the line, and a missing event shows at once. That is the readability cost §7 asked about, and it is real. What the line could lose without it is small: shorter marks and no lengths for `str` values, about 8 bytes per event, 3% of a Bittle file, for a new format version that every reader, the viewer and the converter would need. With E31 and E33 a Bittle-shaped file is already 31% smaller than on 2026-12-23. So no 3.0 for this.

**E35. `List.After(version)` is added.** A host that starts again wants what came after a point: the messages, notes and ends since its last prompt. Without it the only way was to read every item and compare versions, which is how Bittle's host did it; on 50 sessions and 108,000 turns that start-up read 756,000 items in 5.7 s. Items lie in file order and the index holds where each ends, so a binary search over the index answers it, as `countBefore` already did inside. It is one method on List, returning a row for `Range` and `Items`, so it adds no new way of reading.

**E37. The viewer shows trak 1.2 files through 2.0 copies the server makes.** The deployed viewer serves 1.2 files, and the browser reader reads only 2.0. Teaching the browser 1.2 as well would mean a second reader in JavaScript with its own model, behind every view; the Go converter already exists and is tested on the 1.2 vectors. So `trak serve` converts a 1.2 file, in the background and one file at a time, into a cache of its own (`--cache`, by default the user's cache directory, never the served one), and serves the copy at the same path. Until the copy is ready it answers 503 with what is happening; the viewer says so and asks again, 1 s at first, then up to every 10 s. Listing a directory starts the conversion of its 1.2 files, so they are usually ready when picked. A copy is named by the file's path, size and time: a 1.2 file that changes is converted again, the old copy served until the new one is ready, then deleted. Converting the 4.5 GB 1.2 file of the deployed viewer takes 4.4 minutes and 300 MB, once; the copy is 3.9 GB. A 1.2 file still being written to is converted again after each change, which is slow for a big one, but 1.2 files are no longer written by anything that follows them.

**E44. Damage is found with a bounded part of the file at once.** The last review saw that `File.Damage` read everything after the last valid record in one piece, and that `trak serve` asked for it on every listing: a large file damaged near its start would cost its size, again and again. Reading in pieces alone didn't do: with no LF in the tail, every piece was copied onto all the ones before, and an 80 MB tail of zeros cost 820 MB. Now one buffer holds the line being read, and a line longer than 8 MiB is held in part: before all but its last 4 MiB are let go, what is left of a record is looked for in what is held. Cutting without that look lost data: a record whose LF and the 9 MB after it were zeroed ended a long line at its start, not its end, and the writer cut it off (the next review found it). No record's own line is 4 MiB long, an index line of a file with very many lists is about 1 MiB, so a record is seen whole in one part or the next. That assumes a record's line is under 4 MiB, which the writer's lines are by far. The rule that a file ending in a whole line isn't torn holds for a long line too: if its start is like a record's line and it ends in the file's last LF, the file is damaged, not torn (the second review found the writer cutting such a 9.4 MB file to 2 KB). The listing keeps each file's answer until the file's size or time changes, and only an answer about what the file holds: not one made while its 1.2 copy is being made again, nor an error in opening or reading it, which may pass.

The cache of 1.2 copies may be shared by several servers. A server deletes only copies older than the one it just made, by the file's time in their names, and makes a copy again when the one it had is gone. What a conversion left when its server stopped, a folder or an earlier server's `.part` file, is removed once nothing has written to it for 10 minutes; a conversion writes all the time. The copy of a file that is gone is removed at the next conversion. A server whose copy is gone first looks for a copy of the file as it is now, which another server may have made, before it converts again. A conversion marks its folder's time while it runs, also while the converter only reads, so that no server's clean takes it for a leftover. A server of 2.0.0 or older on the same cache loses its copies to a newer one, whose names it doesn't read as newer, and makes them again: sharing a cache across versions is not worth more. The cache has no limit: its copies are about the size of the 1.2 files served, which the person running the server chose.

**E43. The viewer says when a file is damaged, and what it shows.** The JS reader finds the end of a damaged file as the Go one does since E38: when a record can't be the last, every record that chains back to it can't be either, so it walks back to the damage once, not once per later record. On 3,000 appends with one damaged line near the start, opening went from 18 s to 0.2 s at most. `TrakFile.damage()` is `File.Damage`, by the rules of E42: it reads the tail after the last record it could read in pieces of 1 MiB, and stops at the first sign of a record after the damage. On 400 files spoiled at random, the JS and Go readers agree on every one, on the version shown and on whether it is damaged. The viewer then shows a notice above the views: the byte where the damage is, how many versions are shown, and how much of the file is not. A torn append at the end gets no notice, only its byte count in the status bar, as before. The picker marks a damaged file before it is opened. A damaged 1.2 file isn't shown at all: `trak convert` refuses it (E39), and a copy of its first part made only for the viewer would be a second rule for the same file. The server answers 422, not 503, so the viewer stops asking and says why.

**E36. A long-running process holds about 100 MB, not gigabytes.** A writer making 3 million appends across 2,000 lists, with a reader following it, grew to 1.3 GB. The cache of index lines was bounded by count, 256 lines in each of two generations, and a parsed line took five times its size: with 400 KB lines that is a gigabyte. Every cache fills to its bound in a process that runs for weeks, so the bound has to be small in bytes. Three changes, no change to the file:

- Cached index lines keep their letters and where each node starts, about their size in the file, and are bounded at 32 MB of them. A line is still checked whole when it is read; a node is read from the letters when asked for, and the 16,384 most recent nodes are kept decoded.
- Walking over index lines to find a version or a time reads only their headers, kept in a cache of their own.
- The newest index line, which every lookup starts from, is kept apart from the cache.

The same run now stays at about 80 MB. Reads at Bittle's scale take the same time. A writer touching 2,000 lists between two index lines is about 10% slower, and one shaped like Bittle's is as fast and peaks 35% lower. A walk that only passes over a line checks its letters and header, not its nodes, so on a damaged file the damage shows when that line is read, and in `check`, rather than in the walk.

**E38. When in doubt, a file is damaged, not torn.** A writer used to look only at the record right after the last valid one. If that record's line no longer parsed, nothing chained on, and every good record after it was cut off as if torn. Now any later line that parses as a record with a later version makes the writer refuse the file. A crash leaves the first part of a write, so it can't leave whole records behind broken bytes. A torn append's text can hold such a line, and copied from this same file its version is an earlier one, so it doesn't count; from another file it may, and then a person has to cut the tail. That is a rare nuisance against losing appends. The writer doesn't try to skip or mend a damaged record: versions and item numbers would no longer follow each other. A damaged last index line could be rebuilt, but the file is refused too: one rule, and the damage is seen. `Open` still reads what comes before the damage, since that is how one looks at a damaged file; `File.Damage` says that there is more, and the `trak` commands warn. Finding the last valid record takes one walk back, not one from each later record.

**E42. What is left of a damaged line is damage too.** The rule of E38 missed three things. A schema counted only if it linked to the last valid one, but with two after the damage the second links to the first; now any schema's line counts whose link isn't 0. A record without a body, behind a line whose LF is damaged, sits in the middle of a line; now a record is looked for there too. And a group whose last line is damaged looks like a group a crash cut short, so one bad byte in `==[` cost all of it. So a line counts if it has a later version and a time with a mark on either side of them, or ends like a record's and doesn't parse: one bad byte can't take away all of these. What still can't be told from a crash is a last line that lost only its LF, or got a letter in its place, and a group whose last `==[` became `=&[`; those are cut, with their group. The price is that a torn text is refused more often: one that holds a copy of a file with two schemas, or that stops right after a copied line. It loses nothing, as in E38. A test spoils random files anywhere and checks that the writer refuses, or keeps every record that is whole; its first runs also found that reading a damaged index could panic. A writer now also checks the new schema before it cuts a torn end, so a refused open changes nothing.

**E39. `trak convert` refuses a damaged 1.2 file.** It used to take the first chain of appends that reached the schema, however much it had passed over, so one bad byte near the start dropped nearly every event without a word, and `check` passed the result. It now refuses when an append with a later version lies in what it would leave out, by the rule of E38, and says how many bytes a torn end held. Converting the good part with a warning was the other way; but a warning is easy to miss in a script, and the new file looks whole forever after.

**E40. Dropping a default takes nothing from old items.** With a field added as `lvl: num = 1` and later written `lvl: num`, items from before the field read 1, then nothing, though the field isn't `opt`. They now keep the default of the last schema that gave one. Refusing such a schema was the other way. That would have made files that already hold one unreadable, and would have kept a field that began with a default from ever becoming required. A list's default is different: it is the value of an empty list at a moment, from the schema of that moment, so dropping it does say that there is none now.

**E41. A new `opt` object is absent from old items, whole.** Its fields' defaults used to show through, so an old item had `ctx.n = 5` and no `ctx.s`, an object nobody wrote and the writer couldn't write, while a new item without `ctx` had none. What counts is the schema that brought the object in: if it wasn't `opt` there, old items have it with its defaults, and they keep it if it becomes `opt` later, as in E40.

**E31. An index line after 4000 appends, not 1000** (still at most 1 MiB). An index line rewrites the nodes of every list that changed since the one before. In a file of 50 sessions with eight lists each and small events, Bittle's shape, that made the index 78 bytes per event, as much as the payload. At 4000 it is 23, and the file is 21% smaller. Files with large events, such as Sophie's, are unchanged: 1 MiB comes first there. The cost is a longer stretch after the last index line for a reader to read when it opens: at worst 4000 small appends, 11 ms in Go and 33 ms in the JS reader after making its line parsing cheaper. Readers don't depend on where index lines are, so files written either way read the same everywhere.

# trak 1.2

The spec handed over on 2026-11-12 was the starting point of 1.2.

**Design changes** are marked: they change what the format can do, not only how it's written down.

## Format

### D1. The version is 1.2

The handover called the format "trak 1.1", but v1.1.0 is a tag of the old per-type format. Joel named this one 1.2.0. The magic line is `trak 1.2`. Readers refuse a minor below 2, since 1.0 and 1.1 are a different format, and read newer minors.

### D2. Nodes are numbered from 1, root first

The spec numbered nodes from 0 with the item first, and gave d = 0, i = 0 the meaning "none". Then a trie node couldn't point at the new item in its own footer, since that pointer is (0, 0).

There was also an ordering problem. A footer's nodes carry no type tags, so a reader lays them out from the path. Each list's trie depth follows from its count, and the count sits in the parent's slot. With the item first, the reader meets trie nodes before it knows how many there are.

So nodes are numbered from 1, root first:

| Pointer | Means |
|---|---|
| (0, 0) | none |
| (0, i) | node i of this footer |
| (d, i) | node i of an earlier append |

A pointer within a footer always points forward.

### D3. Nested objects with event lists have nodes (design change)

The spec's object node had one slot per event field, which left no way to reach `defaults.watchdog.w1`: `watchdog` is a plain nested object.

A nested object that contains event lists now gets its own object node and a slot in its parent that points to it. That slot is none until one of its lists first changes. It also gives such an object a version history of its own. Without one, scrubbing `defaults` through its versions would step through every append in the file.

Nested objects without event lists, such as `setup` or `context`, have no node; their leaves are part of their item's.

An optional object can't contain event lists, since a slot can't be absent.

### D4. Version 1 writes the root's leaves

The spec never appended the root, so leaves of the root, such as Sophie's `version`, had nowhere to be written. Version 1 is now the root append: its path is the root's name, and its only node is the root.

### D5. The schema is one header at the start (design change)

The spec put the schema in a body followed by a footer, and allowed later schemas that add fields. But nothing pointed at the schema: a reader would have had to scan forward for `##[`, and a `#` description can contain that text.

The schema is now a header line followed by the text:

```
##[ schema ]##<text length><root append length><E>…
```

A file has one schema, which never changes. The root append's length is in the header too, so a reader reaches the root's leaves in one read, where a jump walk to version 1 took about 22 reads on the 5 GB file.

Adding fields to a schema later is left out of 1.2. It needs a per-append schema reference, about 8 bytes on every append, and nothing in the Sophie demo uses it.

### D6. A delta's base is a full node (design change)

The spec allowed delta chains up to ⌈log₂(v + 1)⌉ + 1 long. That makes reads grow with the file's age, and a 5 GB file has 3.3 million versions.

A delta's base must now be a full node of the same kind, so any node is at most two reads. check enforces it.

### D7. Full forms carry their entry count

A full trie node at the end of a list is partial. A delta read later may use it as a base, by which time the list has grown, so the reader can't work out the node's size from the count it sees. Every full form is now `0, n, n entries`.

Slots take the same two forms, with the same form marker. The spec mentioned slot deltas but gave them no marker.

### D8. Trie depth is exact

The spec said "at most ⌈log₁₆ count⌉ + 1 deep", but readers compute the depth from the count, so a writer can't choose it. A list of c items has depth h, the smallest h ≥ 1 with 16^h ≥ c.

### D9. The item of a leaf list has an empty node

A trie entry must point at a node. An item of a leaf list, such as `defaults.model`, has an empty node; its value is its append's body.

### D10. Append references are one VLQ

The version jump and an item's leaves name a whole append, not a node, so they are one VLQ d: 0 is none. d = 1 is the append just before: d counts from the end of the footer to the start of the body that refers to it.

### D11. The root node has only slots

The root's version count, previous version and jump would repeat the footer's own version, the append before it, and the footer's version jump. They are left out, which saves about 20 bytes on every append.

### D12. check verifies every version as a path copy

The spec's bounds ("a footer holds only the nodes on the changed path") can't be checked node by node. check instead re-plans each append from the version before and requires every entry it didn't change to be equal, and every count, version and jump to be what the writer must write. By induction, every version of the tree is right. It runs at about 30,000 appends a second.

### D13. Leaf types and path values

- `path` is a leaf kind. A stored path must name a value that exists before the append: an item, a list, an object or a present leaf. Paths with negative numbers are lookups only.
- An unknown type name is a schema error. The spec said to read it as `str`, but with one schema per file there are no newer leaf types to meet, and the error catches typos.
- Event list items can't be optional, and an event list can't hold event lists directly.
- Descriptions are the comment lines before a type or field, or a comment on the field's first line, joined with spaces.

### D14. Recovery

The last valid footer is the last line that parses, whose body walks, and whose previous footer has the version before it. Its version must also fit in the bytes before it (at least 30 bytes per append): fuzzing found that a forged version number could otherwise make check allocate without bound.

Values can't forge a valid footer anywhere but in a torn tail, where a crafted value could look like a footer.

## Writer policies

### P1. Two policies: reference and delta

- **Reference** writes every node in full.
- **Delta** writes a trie node or slots as a delta against the full base of its previous version, when that delta is less than half the full form's size. Otherwise it writes the node in full, and that becomes the next base.

The handover suggested a "generations" policy too. It was left out to keep the work on the demo, and because delta already brings footers down to about 260 bytes. See bench/README.md for the comparison.

### P2. sophie-gen sizes by content

`--size` is the size of the file under the reference policy. The generator stops once the bodies reach 73% of it, measured on generated files. So the same seed writes the same content under every policy, and the policies' sizes can be compared directly.

## Viewer

### V1. Joel's layout

- A pane of open files on the left, each with its absolute path. "+" opens a file on the server, in a picker that shows absolute paths and each file's description, or one from this computer, through the browser's own picker. Browsers don't reveal a local file's path. The server picker stays inside the directory `trak serve` serves.
- Tabs on the right. The first tab is the root as a tree.
- Right-clicking an event list opens it in a table view or a tree view.
- The tree view and the table view share one scrollbar, which maps to the whole range.
- Nested objects start collapsed. Expanding one in a table adds a header row that spans its leaves.
- Descriptions from the schema show beside fields in tree views, and when the pointer rests on a table header.

### V5. Column widths fit their content

A column fits the widest of its header, its enum words and its values in the first rows shown, up to 360 px. If the columns then leave the view part empty, the spare width goes to the columns that hit the cap, up to what they wanted. Short columns stay short, and long text gets the room.

A column the user resizes keeps that width; "Fit to content", or a double-click on its edge, gives it back. Widths are CSS variables on the table, so a resize drag changes one variable a frame and redraws nothing.

### V6. The viewer has its own version

The status bar shows `UI x.y.z` from viewer/version.js. It changes with the viewer alone, so a viewer fix doesn't need a format or library release. UI 1.0.0 shipped with the first trak 1.2 build.

### V2. What a tree view's position means

| View | Position | Shows |
|---|---|---|
| `items:LIST@n` | item n | The object that owns the list, as it was right after item n was appended, with item n open |
| `tree:PATH@k` | the object's own version k | That object at version k. For the root, these are the file's versions. |

Highlighted fields are the ones that changed since the last position. Every leaf links to the append that wrote it.

### V3. One request per page

The JS reader batches every block wanted in one turn of the event loop into one request to `trak serve`'s read endpoint: `GET api/read?path=P&r=off+len,…`, answered with the ranges concatenated.

Standard multi-range requests would do the same, but proxies such as a Cloudflare tunnel may not pass them through, and could answer a multi-range request with the whole 5 GB. A plain Range source is still there for any static server.

### V4. URLs

Every view has a URL: `#f=FILE&v=SPEC`.

- Opening a view adds a history entry.
- Moving within a view replaces the current entry, so back and forward step between views.

## Limits

- JS readers refuse VLQs of 2^53 or more: offsets are JavaScript numbers.
- One read request is at most 256 ranges and 64 MB.
- An object has at most 64 slots.
