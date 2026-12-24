# What an event costs

A report, 2026-12-20. Nothing in the format or the code was changed for it.

**In short:** an event line is 71 bytes on average, and the index adds 11 per event. The line can come down to about 19 and stay readable. The names written beside the values cost another 84, so they are the larger part.

The lines are from a 40 MB file made by `sophie-gen` (31,142 events, seed 1). The content is synthetic; the format and the library are the real ones.

## 1. Three real events

**Small:** a session's state changes. The payload is `active`, 6 bytes.

```
state: active
==[ sessions.8.state.0 35 20260302T080331.183Z ]==OG
```

**Typical:** a script ended. The payload is 94 bytes: `done`, `0`, 86 bytes of stdout, an empty stderr and `752`.

```
reason: done
code: 0
--[ stdout ]--
--- FAIL: build (3.85s)
    README.md:62: got 49, want 71
ok  	example.com/docs	7.067s
--[ /stdout ]--
--[ stderr ]--

--[ /stderr ]--
duration: 752
==[ sessions.8.turns.1968.exit.0 14984 20260303T095022.871Z ]==hDECdIAD
```

**A turn:** 714 bytes of payload in 9 values. Only its line is shown.

```
==[ sessions.8.turns.1968 14980 20260303T095004.838Z ]==bgYEHAEBdTwQFGCA
```

No part of an event line is payload. The list's address (`sessions.8.state`) also comes from the application: it says where the event goes.

| Bytes in the line | Small | Typical | Turn | Mean of all |
|---|---:|---:|---:|---:|
| Address of the list | 16 | 26 | 16 | 22.3 |
| The item's number in it (`.0`) | 2 | 2 | 5 | 2.5 |
| Version, a sequence number (`14984`) | 2 | 5 | 5 | 4.6 |
| Timestamp, UTC to the millisecond | 20 | 20 | 20 | 20.0 |
| Length of the body (`hD` = 185) | 1 | 2 | 3 | 2.3 |
| Length of each value (`E` = 4, `dI` = 86) | 1 | 6 | 13 | 7.8 |
| Marks and spaces: `==[ `, two spaces, ` ]==` | 10 | 10 | 10 | 10.0 |
| Line end | 1 | 1 | 1 | 1.0 |
| **The line** | **53** | **72** | **73** | **70.6** |
| *In the body: names and marks around the values* | *8* | *91* | *142* | *83.7* |
| *In the body: payload* | *6* | *94* | *714* | *1,110.9* |

There is no checksum, no type tag (the schema gives the types) and no reference to other events. In the 2.4 GB file the mean line is 74.9 bytes, because the numbers are longer.

## 2. The index

One line after every 1000 events or 1 MiB. The first bytes of a real one, of 8,797:

```
##[ index 14797 20260303T093342.636Z ]##SchyoTgynmCbpvneZBDbpvmuMAxwrmCAqgolAABNmxiu…
```

| Bytes per thousand events | 40 MB file |
|---|---:|
| Objects: which lists an item has, their counts | 5,622 |
| Pages: where each item ends, 16 to a page | 4,085 |
| Branches above the pages | 790 |
| Version, time, links to earlier index lines | 67 |
| **Total** | **10,565** |

It is 7,900 in a 5 MB file and 14,700 in the 2.4 GB one.

## 3. The one number

**81 bytes per event:** 70.6 for the line and 10.6 for the index. In the 2.4 GB file it is 90.

The names and marks in the body, 84 bytes here, are not in that number, because they depend on the item's fields. With them, trak writes 165 bytes around a mean payload of 1,111.

## 4. What each part buys

| Part | Buys | Without it |
|---|---|---|
| Address | The line says what it is. Search and subscriptions filter without the index. | It can't go. It can be shorter. |
| Item number | One line alone names its item. A missing event shows up at once. | It is counted from the index. Reading by path is as fast. |
| Version | "Event 14984" can be read off the line, and a missing event shows up | It is counted from a checkpoint. Going to a version is as fast: the index finds the stretch, and the reader parses all of it already. |
| Timestamp | An item's time comes with the item. A person or `grep` can read it. | Relative: the reader adds up from a checkpoint |
| Body length | The file reads backward, and content can't forge structure | It can't go |
| Value lengths | Jumping to one value, and a line break inside a `str` | Needed only for `text`. Without the others, a reader finds them by their names. |
| Marks and spaces | Easy to see, and easy to find after a torn write. Damage is caught by the lengths and numbers, not by the marks. | Two characters are enough |
| Index | A past moment in a few reads | Every opening scans the whole file: 20 s for a full `check` of 2.4 GB |

The index holds nothing that isn't in the events, so it can already be rebuilt.

## 5. Proposal: about 19 bytes

The same three lines:

```
==v8 3238 O                 12 bytes, was 53
==z8.1968 993 hDdIA         20 bytes, was 72
==x8 1319 bgYdTwQ           18 bytes, was 73
```

1. **Short addresses.** A list gets a short code, written once in the file before its first use: `@z sessions.turns.exit`. The numbers after the code are the items on the way: `z8.1968` is an exit of turn 1968 in session 8. This file needs 29 codes, under 1 KB in all.
2. **Relative time.** Milliseconds since the event before, in decimal: 3.9 bytes on average, not 20.
3. **No version and no item number.** They are counted.
4. **Checkpoints.** A line of about 35 bytes, `==[ 14001 20260303T081502.114Z ]==`, once per 1000 events or 1 MiB, gives the full version and time. That is 0.04 bytes per event. It is not part of the index, so the index can be thrown away and rebuilt.
5. **Lengths** only for the body and for `text` values. A `str` can then no longer hold a line break.

Worked out over the same 31,142 events, without writing such a file:

| Bytes | Now | Proposed |
|---|---:|---:|
| Marks, spaces, line end | 11.0 | 5.0 |
| Address and item number | 24.8 | 4.8 |
| Version | 4.6 | 0 |
| Time | 20.0 | 3.9 |
| Lengths | 10.2 | 4.9 |
| **Line, mean** | **70.6** | **18.6** |
| Line and index, per event | 81 | 29 |

Three quarters of the lines are 20 bytes or less. The median is 19, the 99th percentile 24 and the longest 26. In a much larger file the numbers grow by a byte or so.

**What gets worse:**

- **The time of one old row** needs the stretch it is in, up to 1 MiB: about 3 ms from a cold disk, then cached. A page of rows spread over many stretches needs one such read for each. Keeping times in the index would avoid it, for a few more bytes per event there.
- **Search hits and old changes** need the index to give an item's number.
- **Reading by eye** needs the codes, and a tool for the date. `grep sessions.8` stops working.
- **Damage** is found later. A whole event missing from the middle shows only at the next checkpoint.
- **A short value in an item with long text** takes a scan for its name, sometimes one more read.
- It is a new format, 3.0: spec, Go, JS, viewer and converter again.

**If only part of it is wanted:** relative time and short addresses save 34 of the 52 bytes.

**Is it worth it?** On these logs all of it saves 52 bytes of about 1,290 per event, 4% of the file. It matters for events with small payloads: the small one above goes from 67 bytes to 26. The names in the body cost more than the line does, and this leaves them alone.

## 6. The schema syntax

It is one grammar now: 1.2's three notations (`event T`, `T?`, `|str`) are gone, and every type is a word, a word with parentheses, or braces. The Go and JS parsers follow it. It is still messy in these places:

- **`str` and `text` are the same type** in two layouts. The interface document calls `str` one line, but the library accepts line breaks in it.
- **`list` means two things,** a log and a setting's history. The schema doesn't say which, and a UI has to guess.
- **A default sits outside the type but belongs to the inside:** in `list(str) = "x"`, `"x"` is a `str`, not a list.
- **Not everything combines.** `list(opt(T))`, `opt(list(T))`, `list(list(T))` and an `opt` with a default are refused. The grammar allows the first three, and only the text forbids them.
- **Commas:** one may be left out before a closing mark or a comment, but not between two fields on a line.
- **Comments carry meaning,** and a blank line decides whether the first one describes the file or the first type.

The first three were decided on 2026-12-24: DECISIONS E15, E16, E32.

## 7. Addendum, 2026-12-24: Bittle's shape

The numbers above are for Sophie logs, whose events carry about 1.1 KB each. Bittle writes many more small ones. Measured on a generated file with Bittle's own schema (`kernel/store.go`): 50 interleaved sessions, one of 10,000 turns, 300,000 events, small texts.

| Bytes per event | Line | Names in the body | Index | Payload |
|---|---:|---:|---:|---:|
| All events | 67 | 64 | 78 | 79 |
| `kernel` items (the kernel's state, 15 fields) | 75 | 280 | | 27 |
| `events` items | 65 | 13 | | 14 |

So for Bittle three things cost about the same, and the proposal in §5 addresses only one of them.

**Done without changing the format:** the writer now adds an index line after 4000 appends instead of 1000 (DECISIONS E31). The index here went from 78 to 23 bytes per event, and the file shrank by 21%. Sophie-shaped files come out byte for byte the same.

**Still open, all format changes:**

- **The line** (§5): about 48 bytes saved per event, at the cost of `grep sessions.8` and of times readable on the line.
- **Names in the body:** a `kernel` item writes `operational_start_time: ` and fourteen more, 280 bytes around 27 of values. A layout that writes an object of short values on one line, in schema order, would save most of it, at the cost of reading such an item without the schema beside it. Bittle can also save most of it without a format change, by writing the kernel's state less often or as only the fields that changed.

Each of these trades reading the file by eye for size. **Decided** on 2026-12-24: the names go where defaults allow (DECISIONS E33: on this file a kernel item's names go from 280 bytes to 44, the file 14% smaller); the line stays (E34).
