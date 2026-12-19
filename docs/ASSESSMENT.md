# Assessment: trak 1.2 against the plan

Written before any code changed, against branch `trak-1.2` at `a484a86`. "Evidence" names SPEC.md sections (§) and files as they were then. What was done about each gap is in [STATUS.md](STATUS.md).

## Section 2 of the plan

| # | Item | 1.2 | Evidence |
|---|---|---|---|
| 1 | Lists with removal | **Not met** | §1: an event list is append-only; nothing can leave the current state. `List` has no notion of it (`go/object.go`). |
| 2 | One annotation for a history-tracked unit | **Met** | `event T` covers both. In `docs/sophie.md`, `defaults.model: event str` is a versioned setting and `turns: event turn` is a log; the format treats them alike. |
| 3 | One type syntax, wrappers with parentheses | **Not met** | Four styles for one idea: `event T` (prefix word), `T?` (suffix), `\|str` (prefix mark), `enum(a, b)` (parentheses). `go/schema.go`, `typeExpr`. |
| 4 | Less metadata | **Not met** | Every footer copies the tree's path: k, prev, jump, leaves, slots and trie nodes. Mean 263 bytes a footer (delta policy) or 514 (reference) on the 5 GB files, `bench/README.md`. One small enum change writes about 20 bytes of content and 200 of pointers. |
| 5 | Fast reading: jump, follow, as of a time | **Partly met** | Jumping and old versions are O(log n) reads (§6) and met their targets. Missing: following the tail in Go (`File` never looks at the file again after `Open`; only the JS reader has `refresh`), and "the state as of time t" (`VersionAt` gives the first version at or *after* t). |
| 6 | Defaults in the schema | **Not met** | No syntax (§2). A fresh file has empty lists, and reading a setting gives "not found". |
| 7 | Settings change on the fly, subscribers see it at once | **Partly met** | A change is one append (§1). There is nothing to subscribe to. |
| 8 | One global file | **Partly met** | `docs/sophie.md` is one root with every session and setting. But a file's schema can never change (§3, D5), so the one file could not survive an upgrade of the application. |
| 9 | Text search | **Not met** | No API. `grep` works on the file, but can't say which value a match is in. |

## Known issues (section 8)

| Issue | 1.2 | Evidence |
|---|---|---|
| The header is too big | **Confirmed** | Two headers are meant, and both are slimmed. The file header has two lengths, an extension count and then a root append before anything useful. The line that heads each event is the larger problem: item 4 above. |
| Going back carries too much baggage | **Confirmed** | The same footers. Path copying writes a new version of every node on the path, on *every* append, so that any version can be opened directly. That is 180,000 to 510,000 bytes per thousand events. |

## What Bittle needs

Taken from sections 3, 4, 7 and 9 of the plan, and from Sophie's `docs/INTERFACE.md`.

| Need | 1.2 | Evidence |
|---|---|---|
| Open the file, or create it on first start | **Not met** | `Create` fails if the file exists and `OpenWriter` fails if it doesn't. The caller has to choose, and race. |
| Add fields to the schema in a later release | **Not met** | One schema per file, for ever (D5). |
| One writer, many readers in one process (web requests, the loop, timers) | **Not met** | `File` and `Writer`: "safe for one goroutine at a time". |
| Read the state now, or at a past time, with the same code | **Partly met** | `Get(path, version)` works at any version; by time it needs the missing as-of lookup. |
| Read a setting's current value or its default | **Not met** | `defaults.model.-1` works only once something has been written. |
| Hide a session, and unhide it | **Not met** | Item 1. Unhide is in Sophie's list of operations. |
| A table over a list: count, any page, the rows that aren't hidden | **Partly met** | `List.Range` reads any page. No hidden rows. |
| Live updates for tables, the status bar and settings | **Not met** | No subscription, no wait, no list of what changed since a version. |
| The first bytes of a large value (a table cell, a capped output) | **Not met** | `Leaf.Bytes` reads all of it. |
| A clock that can be scaled, and that may step back | **Partly met** | `Append` takes a time, but refuses one earlier than the last. A clock correction would stop the engine. |
| Search across sessions | **Not met** | Item 9. |
| A generator that writes a million rows in seconds | **Not met** | One write call and about 1 KB of footer work per append: 30,000 appends a second. |
| Linux and Windows, one static binary, no dependencies | **Met** | Standard library only; `lock_windows.go`, `lock_unix.go`. |
| Crash safety | **Met** | §8: a torn append is ignored and cut off on the next open. |
| Values of any content, untouched | **Met** | §3: lengths, no escaping. |
| Links between items (a turn and the turn that started it) | **Met** | `path` values, checked when written. |

## What stays as it is

The tree model, item numbers that never change, one append per event, the body layout, letter VLQs, the `==[ path version time ]==` line, recovery after a crash, the file lock, the JS block cache and byte sources, `trak serve`, and the viewer's layout.
