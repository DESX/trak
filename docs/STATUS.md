# Status

trak on branch `plateau-1`, 2026-12-19. The plan is Bittle's `docs/PLAN.md`, sections 2 and 8. [ASSESSMENT.md](ASSESSMENT.md) is how trak 1.2 stood before.

**The format is now trak 2.0,** in the spec, the Go library, the JS reader and the viewer together. 1.2 files go through `trak convert`.

## Done

| Plan | Now |
|---|---|
| 1. Lists with removal | `Remove`, and `Restore`. The past keeps the item. |
| 2. One annotation for history | `list(T)`, for settings and logs alike |
| 3. Type syntax | `list(T)`, `opt(T)`, `enum(a, b)`. **Waiting for Joel's review:** [INTERFACE.md](INTERFACE.md) §1 |
| 4. Less metadata | An event's line is about 70 bytes, from 180 to 510 |
| 5. Fast reading | Any row and any moment through the index; the tail through `Subscribe` |
| 6. Defaults in the schema | `= value` |
| 7. Settings on the fly | One append. Subscribers in the writer's process wake at once, others within a quarter of a second. |
| 8. One global file | It can now outlive a release: the schema can be added to |
| 9. Text search | `File.Search`, `trak search` |
| Known issue 1, the header | The magic line, then the schema as written. Event lines as in 4. |
| Known issue 2, going back | An index line every 1000 events or 1 MiB: 7,900 to 10,600 bytes per thousand events |

Also done because Bittle needs it: reading from many goroutines while one writes, opening or creating with one call, several writes at once (`Bulk`), a clock that may step back, and refusing to cut a damaged file.

Bittle's code as of today compiles against this library. Sophie's `docs/NEEDS.md` asks nothing of trak, and Bittle has no such file yet.

## Checked

- Go: `vet`, a build for Windows, and all tests (about 4 s). One test writes random histories and compares every past version with a plain copy in memory, at four index spacings. Two tests also ran under the race detector, and the fuzzer ran for 3 seconds.
- JS: the same conformance files as Go, and its own tests.
- Viewer: each view was drawn once against a stand-in for the browser's page, on four files.
- `trak convert`: the 1.2 conformance files, and a 4 MB log of 2,684 events.

## Not sure

- **The viewer hasn't been seen in a real browser since the change.** `viewer/test/e2e.test.js` is updated but wasn't run, nor were the screenshots in `docs/screenshots` retaken: they show 1.2.
- **Nothing larger than 40 MB was tried.** The index is built to hold up at millions of rows, but the 5 GB timings in `bench/README.md` are for 1.2.
- **Windows** compiles and wasn't run.
- **Many removals in one list.** Each reading of a list looks at all its removals. Thousands are fine; millions would be slow.

## Left out, and why

- Reading 1.2 files directly: the converter is enough ([DECISIONS.md](DECISIONS.md) E1).
- True deletion, and renaming or dropping a field: the plan leaves the first out, and the second would change old items.
- A search index: the plan says a scan is fine. A 40 MB file takes 0.1 s.
- A search box in the viewer (E25).
- A JS writer: nothing needs one.
- The benchmark program for 1.2's writer policies: it measured what is gone.
- A release: nothing is tagged or pushed, and the viewer that is deployed still reads 1.2.

## Already there, and left alone

The tree model and item numbers that never change, paths as links, one event per append, how bodies are written, letter VLQs, the `==[ path version time ]==` line, the file lock, recovery from a torn append, the JS byte sources and block cache, `trak serve` and its endpoints, and the viewer's layout, columns and scrollbars.
