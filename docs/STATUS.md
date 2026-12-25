# Status

trak 2.0.0, on `main` and `plateau-1`, updated 2026-12-24, with no tag: the Go module is taken by commit. The plan is Bittle's `docs/PLAN.md`, sections 2 and 8. [ASSESSMENT.md](ASSESSMENT.md) is how trak 1.2 stood before.

**The format is now trak 2.0,** in the spec, the Go library, the JS reader and the viewer together. 1.2 files go through `trak convert`.

## Done

| Plan | Now |
|---|---|
| 1. Lists with removal | `Remove`, and `Restore`. The past keeps the item. |
| 2. One annotation for history | `list(T)`, for settings and logs alike |
| 3. Type syntax | `list(T)`, `opt(T)`, `enum(a, b)`, `bool`. Decided 2026-12-24 (DECISIONS E15, E16, E32) |
| 4. Less metadata | An event's line is about 70 bytes, from 180 to 510 |
| 5. Fast reading | Any row and any moment through the index; the tail through `Subscribe` |
| 6. Defaults in the schema | `= value` |
| 7. Settings on the fly | One append. Subscribers in the writer's process wake at once, others within a quarter of a second. |
| 8. One global file | It can now outlive a release: the schema can be added to |
| 9. Text search | `File.Search`, `trak search` |
| Known issue 1, the header | The magic line, then the schema as written. Event lines as in 4. |
| Known issue 2, going back | An index line every 4000 events or 1 MiB (1000 before E31): 7,900 to 14,700 bytes per thousand events on Sophie logs; on Bittle's shape 23 bytes per event, from 78 |

Also done because Bittle needs it: reading from many goroutines while one writes, opening or creating with one call, several writes at once (`Bulk`), a clock that may step back, and refusing to cut a damaged file.

Bittle's `docs/NEEDS.md` says nothing blocks it, and lists five wishes. All five are done, on 2026-12-24:

| Wish | Now |
|---|---|
| Append several items as one | `Writer.Together`: after a crash the file has all of the group or none of it, and readers see it all at once. Each line of a group but the last starts with `=&[` (SPEC §4, §7). |
| A yes/no type | `bool`, `true` or `false`. The writer takes a Go `bool`; `Leaf.Bool` reads one. |
| Item to struct | `Object.Decode` fills a struct with one read of the item's append. `Append` takes a struct. |
| A list of objects in fewer calls | `trak.Items[T](list, lo, hi)`, with the path and the append (version, time) on tags |
| Smaller events | Done without a format change: an index line every 4000 appends (E31) and defaults left out (E33), 31% smaller on Bittle's shape. The shorter event line is not done, and why (E34). |

`Latest()` takes 0.1 to 0.5 µs. Sophie asks nothing of trak. Bittle moved to this branch on 2026-12-24 (da81db1), and was told of `List.After` and the memory bound since.

## Run on 2026-12-24, and passed

- **The viewer on trak 1.2 files** (E37): `trak serve` over the deployed viewer's two 1.2 files (4.5 and 5.3 GB) converted both in the background, the delta file in 4.4 minutes, and answered 503 until each was ready. In headless Chromium each then opened in 0.7 to 0.8 s, with 3,280,851 versions and 334 sessions, and no page errors. The browser test now opens a 1.2 vector too.
- **Converting the two 5 GB 1.2 files, compared version by version** (copies, after the review fixes): both became 3,280,851 appends, in 2.5 and 1.9 minutes. At 2,520 sampled versions of each, among them the first and last six and those around index lines, a comparer read the 1.2 file with the 1.2 reader and the copy with this one: the append of the version (its path, time, and that it wrote that item), every root value, the length of every list, and the leaves of sampled items four levels down. No difference in 2.3 million leaves of each file. The two copies are the same after their schemas but for where index lines fall, since one schema comment is 65 bytes longer.
- **Damage, Go against JS:** 400 copies of a file with groups, a second schema and text that looks like records, spoiled at random. The JS reader shows the same version as the Go one on every copy, and reports damage on the same 221, also when it reads in 5-byte pieces.
- **For a long-running host** (Bittle in production): a writer making 3 million appends over 2,000 lists with a reader following stays at about 80 MB, where it grew past 1.3 GB (E36). 80 SIGKILLs of a writer in the middle of groups, half with fsync on: every group whole or absent, nothing lost, `check` clean after the next writer opened the file. A full disk, made with a file-size limit: the failing append leaves nothing, the writer goes on once there is room, `check` is clean.
- **Bittle's start-up at scale:** a replica of its host's `load` on 50 sessions and 108,000 turns read 756,000 items in 5.7 s; reading only the last items and, with `List.After`, what came after the last prompt, 1.5 s.
- **CI now runs for this branch.** All 13 jobs passed: Go stable and oldstable on Linux, macOS and Windows (vet, tests, `-race` except on Windows, staticcheck, 60 s of fuzzing, `check` of a 200 MB generated file), JavaScript on Node 18, 20 and 22 and on macOS and Windows, and the viewer's test in headless Chromium.
- **Together:** crash at each point of a group, a failing `fn`, an index line due in the middle, inside a `Bulk`, and beside another writer and a reader under `-race`. Three conformance files, read by Go and JS.
- **The viewer's test on a generated 400 MB file** (337,150 appends): all within its targets. Slowest open 101 ms, jump 57 ms, scroll 38 ms, step 24 ms. The build of 2026-12-19, on the same file: 70, 81, 37 and 29 ms.
- **Stepping to the next change under a path**, which the viewer does in its tree view, now skips through the index. From the middle of that file, next and previous change together:

| Path | Before | Now |
|---|---|---|
| `sessions.3` | 2,679 ms, 357 MB read | 15 ms, 2.4 MB |
| `sessions.200.name` | 5,031 ms, 202 MB | 23 ms, 3.3 MB |
| `defaults.effort` | 716 ms, 33 MB | 22 ms, 4.1 MB |
| `defaults` | 316 ms, 3.7 MB | 41 ms, 3.7 MB |

Go's `Changes(after, upTo, path)`, which Bittle's kernel calls for one session's appends since a version, skips the same way. On the same file, the second half of the file under `sessions.3` took 3.2 s and now 42 ms, under `sessions.200` 1.2 s and now 53 ms; under `defaults`, which change in most stretches, it reads what it read before.

This was the slow first step after a long jump on the 2.4 GB file. The 400 MB file's defaults change every 800 appends or so, so the viewer's own test there shows little of it.

- **Bittle and Sophie against this branch.** Copies of both, with their `go.mod` pointed at this branch, build, vet and pass their own tests (Bittle's kernel tests included). Their repositories weren't touched.
- **Many removals in one list**, measured in Go, on a list of n items with every other one removed:

| Items | Removed | One more removal | Open, then 50 rows | Again |
|---|---|---|---|---|
| 10,000 | 5,000 | 3 ms | 6 ms | 0.05 ms |
| 100,000 | 50,000 | 19 ms | 61 ms | 0.3 ms |
| 400,000 | 200,000 | 85 ms | 291 ms | 7 ms |

## Run on 2026-12-19, and passed

On 2026-12-20 the README's quick start and Go example were also run, from a clean clone on Linux.

- **Go:** all tests (5 s), `vet`, and `vet` for Windows. One test writes random histories and compares every past version with a plain copy in memory.
- **JS:** all 19 tests (1 s), on the same conformance files as Go.
- **`trak convert` on large 1.2 files.** The two files, written by the 1.2 generator, are 4.5 and 5.3 GB, too large for a 30-second run, so the copies are their first part, cut after a whole event. Both originals are untouched.
  - 200 MB (162,544 events) and 60 MB (46,045 events) were converted. The complete state was read with the 1.2 library and with this one, and every value, path, version and time compared. They are the same: for the 200 MB file at five past versions and the latest, for the 60 MB one at the latest.
  - 900 MB (708,580 events) converts in 16.5 s, to 835 MB. Its state wasn't compared.
- **A 2.4 GB file** with 2,016,894 events, the largest generated within the limit. The generator was killed while writing, so the file also ended in a real torn write: the writer opened it and went on, and `trak check` then passed on the whole file in 20 s.
- **The viewer in headless Chromium** on that file: its two tests pass, with no page errors and no blank rows. Screenshots of the tables, a block, a followed path and the history looked right.

## Measured

On the 2.4 GB file, on this machine (4 cores, SSD) while it was busy with other work. *First* is a new process with the file dropped from the disk cache. *Again* is the same read repeated.

| | First | Again |
|---|---|---|
| Open the file | 8 ms | 2 ms |
| Append | | 0.003 to 0.005 ms |
| Append with fsync | | 1.4 to 2.4 ms |
| Current state: four settings and the newest of 250,918 turns | 11 ms | 0.01 ms |
| A row at a past moment near the start (1%) | 75 to 80 ms | 0.01 ms |
| The same in the middle (50%) | 72 to 81 ms | 0.01 ms |
| The same near the end (99%) | 42 to 44 ms | 0.01 ms |
| Number of sessions on a date, whole `trak get` command | 50 to 83 ms | |
| 50 rows and the total count, now | 28 to 36 ms | 0.4 ms |
| 50 rows and the total count, at the middle of the history (123,117 rows) | 90 to 93 ms | 0.4 ms |
| Search, 100 hits of a common word | 9 ms | |
| Search, a text that isn't there: the whole file | 8.8 s | 2.0 s |

Appends are the median of 2,500, index lines included. The slowest took 3 to 11 ms without fsync. With fsync it was 32 ms in one run, and 1.2 s in another that ran just after a 2.4 GB copy.

Bytes per thousand events: 74,900 for the event lines (75 each) and 14,700 for the index, which is 1.2% of the file.

The viewer against the 1.2 viewer, on the same 900 MB of content, one after the other (slowest of each):

| | 1.2 | 2.0 |
|---|---|---|
| Open | 43 ms | 93 ms |
| Jump to a row | 79 ms | 71 ms |
| Scroll a page | 34 ms | 45 ms |
| Step through history | 14 ms | 56 ms |

## Fixed while testing

- The first read of a past moment made one small read per event, about 1000 of them, and took up to 225 ms. It now reads 256 KB at a time.
- A search through the whole file took over 30 s. It now skips a stretch that doesn't hold the text without parsing its events.
- `trak convert` did the same small reads: 900 MB didn't finish in 30 s.
- A failed fsync at the end of `Bulk` now stops the writer, as it does after a single append. Found by reading; there is no test for it.

## Still slow or not sure

- **The viewer misses its own targets on the 2.4 GB file** (100 ms for a jump, 50 ms for a scroll or a step). Typical times are 48 to 60, 28 to 31 and 2 to 3 ms, but the slowest were 186 to 200, 77 to 91 and 292 to 426. The test was told to report the targets, not to fail on them. The machine was busy, so part of this is noise; the slower first step after a long jump is real.
- **A search that finds nothing** reads the whole file: 2 s in memory, 9 s or more from disk. A search under a path, such as one session, now reads only the stretches where something under it changed: on the 400 MB file in memory, 100 to 130 ms before, 2 to 3 ms now.
- **The 1.2 originals weren't converted whole.** Nothing above 2.4 GB was tried with 2.0.
- **Windows** was run only in CI, not on a Windows machine with a real file.
- **Many removals in one list.** Each reading of a list looks at all its removals: fine for thousands, slow for hundreds of thousands (table above). Writing them gets slower too: 400,000 items and 200,000 removals took 14 s in one `Bulk`.
- **The viewer's times on 2.4 GB depend on how busy the machine is.** On a new 2.4 GB file (1,990,737 appends; `check` passed), today's build was run six times and the viewer from before today four times (twice with today's server), alternating. Today's: open 83 to 529 ms, slowest jump 41 to 238, scroll 42 to 141, step 35 to 241. Before: open 95 to 191, jump 49 to 217, scroll 52 to 160, step 35 to 294. Today's quietest run met every target. The ranges overlap, so these runs show no clear gain or loss in the browser; the gain is in the reads, measured above.
- **The installed Chromium is older than the one the viewer test asks for,** so the test needs `TRAK_CHROMIUM` set to it.
- The 5 GB timings in `bench/README.md` are for 1.2. The 1.2 screenshots were removed.
- **Event lines are about 71 bytes,** more than wanted. [EVENT_SIZE.md](EVENT_SIZE.md) has a proposal; nothing was changed.

## Left out, and why

- Reading 1.2 files directly: the converter is enough ([DECISIONS.md](DECISIONS.md) E1).
- True deletion, and renaming or dropping a field: the plan leaves the first out, and the second would change old items.
- A search index: the plan says a scan is fine. 2.4 GB takes 2 s from memory.
- A search box in the viewer (E25).
- A JS writer: nothing needs one.
- The benchmark program for 1.2's writer policies: it measured what is gone.
- A release, and merging into `main`: the viewer that is deployed reads only 1.2.

## Already there, and left alone

The tree model and item numbers that never change, paths as links, one event per append, how bodies are written, letter VLQs, the `==[ path version time ]==` line, the file lock, recovery from a torn append, the JS byte sources and block cache, `trak serve` and its endpoints, and the viewer's layout, columns and scrollbars.
