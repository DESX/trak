# trak 2.0

trak is an append-only, human-readable text file holding one tree of structured data and its whole history. Every event adds to the end of the file. The state now, and the state at any past moment, are read in a few small reads.

| Guarantee | How |
|---|---|
| Unambiguous | Boundaries come from lengths. Content can't forge structure. |
| Text untouched | Values are copied, never escaped or inspected. |
| Nothing is lost | A removal is an event too. Every past state stays readable. |
| Fast | Any item, at any moment, in O(log n) reads. No scans. |
| Readable | Plain text. Each event's line names what it wrote and when. |

## 1. Model

- A file holds one root object, defined by its schema.
- An object has named fields. A field is a **value**, a **nested object**, or a **list**.
- A list holds items, each a value or an object. Items are numbered from 0 in the order they were added. An item's number never changes and is never used again.
- **Only lists change.** Values and nested objects are written with the item that holds them and stay as they are. The lists inside an item can grow.
- An **append** is one event. It adds an item to a list, removes an item, or restores a removed one.
- A removed item isn't in the state from then on. It keeps its number and its content, and can be read by its path, added to, and restored.
- The current value of a list of values is its last item that isn't removed. A setting is such a list. If it has no such item, it reads as its default.
- A **version** is the state after an append. The first append makes version 1. Version 0 is the empty root.
- The root holds only lists, and nested objects of lists.
- A **path** names anything in the tree: `sessions.12.turns.4999.reply`. In lookups, a negative number counts back over the items that aren't removed: -1 is the last.
- Each append has a timestamp, and timestamps never decrease.

## 2. Schema language

| Type | Means |
|---|---|
| `str` | Text, written on the line of its name |
| `text` | Text, written as a block |
| `num` | A number |
| `bool` | `true` or `false`, the same as `enum(false, true)` |
| `enum(a, b)` | One of these words |
| `path` | The path of something already in the file |
| `name` | An object type defined in the schema |
| `{ … }` | An object type written in place |
| `list(T)` | A list of T |
| `opt(T)` | T, or nothing |

```
schema  = { ("root" | "object") name "{" { field "," } "}" }
field   = name ":" type [ "=" default ]
type    = "str" | "text" | "num" | "bool" | "path" | name | "{" { field "," } "}"
        | "enum" "(" name { "," name } ")" | "list" "(" type ")" | "opt" "(" type ")"
default = string | number | name
```

- A schema has exactly one `root`. Types may be defined in any order. The comma before a closing brace or parenthesis is optional, and so is the comma before a comment.
- Names match `[A-Za-z_][A-Za-z0-9_]*`. Enum words are names. The words of the language can't name a type.
- A `num` matches `-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?`.
- No type may contain itself, directly or through lists, so the schema fixes the tree's depth.
- A list can't directly hold a list or an `opt`, and an `opt` can't directly hold a list or an `opt`. An `opt` object can't contain lists.
- **Defaults.** A value, or a list of values, can have one, of its own type; a `path` can't, and nor can an `opt`. A value's default is what it is when the writer leaves it out. A list's default is its current value while it has no items that aren't removed. A default takes no place in a list: it isn't an item.
- **Strings** are in double quotes and may span lines. The escapes are `\"`, `\\`, `\n` and `\t`.
- **Descriptions.** `#` starts a comment. Comment lines before a type or field describe it, as does a comment after a field or after a type's opening brace. Comment lines at the very start, followed by a blank line, describe the file.

```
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
```

## 3. Changing the schema

A file can be given a new schema at any point. It must be able to read what is already there:

- The root keeps its name, and a field that refers to a named type keeps that name.
- No field is dropped. No field changes type, except between `str` and `text`, and from T to `opt(T)`. An `opt(T)` may become T if T gets a default.
- An enum may gain words, not lose them. A `bool` is an enum of `false` and `true`.
- A new field is a list, an `opt`, or has a default. A new nested object holds only such fields.
- Defaults, descriptions and the order of fields may change.

An append is laid out by the schema in force where it stands: the last one before it. A field newer than the item reads as its default or as absent. An `opt` object newer than the item is absent whole, whatever defaults its fields have; an object that was new without `opt` is there, and stays there if a later schema makes it `opt`.

A list's default, read as of a past moment, comes from the schema in force at that moment. The default of a plain value comes from the schema in force when the item was written, if that schema gives it one, and otherwise from the newest later one that does. So a schema may drop a default, and items that read as it still do.

## 4. The file

```
trak 2.0
<records>
```

The first line is the magic line. Then the file is a sequence of **records**, each a body, which may be empty, followed by one line that ends it. Lines end with LF. Lengths and positions are in bytes. A record's line gives the length of its body, so a file is read from the end backward: each record says where the one before it ends.

| Line | Ends |
|---|---|
| `##[ schema ]##` | A schema's text |
| `==[ <path> <version> <timestamp> ]==` | An append |
| `##[ index <version> <timestamp> ]##` | Nothing: an index line has no body (§5) |

After the closing mark come letter VLQs, then LF.

**Letter VLQ.** Every machine number is an unsigned base-26 number written in letters, most significant digit first. a–z are 0–25 with more digits following; A–Z are 0–25 and end the number. A VLQ never starts with a. Examples: 0 = `A`, 25 = `Z`, 26 = `bA`, 1520 = `cgM`.

**A schema record** is the schema's text, which ends with LF, then its line with two VLQs: the length of the text, and a link to the schema before it. The link is 0 for the first schema, otherwise d, where the line of the schema before ends d − 1 bytes before this text starts. The first record of a file is a schema.

**An append** adds an item. The line's path is the new item's, its number the count of items ever added to the list. The version is one more than the append before. The timestamp is UTC, `YYYYMMDDTHHMMSS.sssZ`.

The body holds the item's values in schema order, depth first:

| Value | Written as |
|---|---|
| `str`, `num`, `enum`, `path` | `name: value` LF |
| `text` | `--[ name ]--` LF, the value, LF, `--[ /name ]--` LF |
| Left out, or a list | Nothing |

The name is the path from the item, such as `context.used`. An item that is a value itself is written under its list's name. Values are raw bytes, normally UTF-8, and may hold anything, LF and these marks included.

The VLQs are the body's length, then a length for each value in the same order:

| Value | VLQ |
|---|---|
| Required | Its length |
| `opt`, or with a default | 0 if left out, otherwise its length + 1 |
| An `opt` object | 0 if left out. Otherwise 1, then its values |

**A group.** Appends that belong together are a group: after a crash a file holds all of them or none. Each line of a group but its last starts with `=&[` instead of `==[`. The record after such a line must be the group's next append, not a schema or an index line. The versions in a group still count up by one.

**A removal** is an append with no body, with `-` before the path: `==[ -sessions.12 841 20261113T090000.000Z ]==A`. The item must be there and not removed. **A restoration** has `+` and the item must be removed. Their one VLQ is the body length, 0.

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

## 5. The index

Every fact about the file is in its schemas and appends. An index line repeats where things are, so that a reader doesn't need to read them all. A file without any is valid.

Items never move and never change. So one index answers for every moment: the state at a moment is what the newest index holds, without whatever ends after that moment.

An index line describes the state right after the append before it, whose version and timestamp it repeats. It holds tree nodes for what changed since the index line before it, and points at earlier lines for the rest.

**Header.** After `]##`, four VLQs:

| # | Field | Meaning |
|---|---|---|
| 1 | k | This is the k-th index line of the file, from 1 |
| 2 | prev | Link to index line k − 1, 0 if k is 1 |
| 3 | jump | Link to index line J(k), 0 if J(k) is 0 |
| 4 | schema | Link to the line of the schema in force |

A **link** is 0 for none, otherwise d: the line that ends d − 1 bytes before this line starts.

**J.** J(0) = 0. For n ≥ 1, with p = n − 1: J(n) = J(J(p)) if p > J(p) and p − J(p) = J(p) − J(J(p)), otherwise J(n) = p. To go back from k to m < k, take the jump if it doesn't pass m, otherwise prev. That takes O(log k) steps.

**Nodes** follow the header to the end of the line, numbered from 1. The last one is the root's. A **pointer** to a node is its number i, then, if i isn't 0, a link to its line, with 0 for this line. i = 0 is none. A pointer within a line points to a lower number.

A **position** is where an append ends. The first position of a node is written as the distance back from this line's start, and the others of the same node as the distance forward from the one before. In an object node, every position is written as the first is.

| Kind | VLQs |
|---|---|
| Object | 0, the number of entries, then per list that has items, in slot order: the slots skipped since the entry before, 2·count + (1 if it has marks), a pointer to its marks if it has any, and then: if the count is 1, the item's position and a pointer to the item's object node; otherwise a pointer to its page or branch |
| Page | 1, the number of items, then per item: its position, and a pointer to its object node |
| Branch | 2, the number of children, then per child: the position of its first item, and a pointer to it |
| Marks | 3, a pointer to the list's marks before these, the number of marks, then per mark: the item's number, and the position of its removal or restoration |

- **Slots.** The lists an object holds are numbered from 0 in schema order, depth first, those in its nested objects included: `defaults.watchdog.w1` is a slot of the root. When a schema is followed by another, the lists of the old one keep their slots and new ones come after, in schema order.
- **Counts** include removed items.
- An item whose lists have no items has no object node, and neither does a value.
- **Pages and branches** hold 16 entries, and only the last at each level may hold fewer. A list of c > 1 items has h levels, the smallest h ≥ 1 with 16^h ≥ c. Item m is found by its base-16 digits, most significant first; the last digit picks the item in its page.
- **Marks.** An item is removed at a moment if it has an odd number of marks up to it.

**The bytes are fixed.** A line is exactly the one this procedure gives. Write the root object's node:

1. *An object:* take its entries from its old node. For each of its lists that changed, or that has changes below it, in slot order, do 2. Then write the object's node.
2. *A list:* for each old item with changes below it, in order, do 1. Then do the same for each new item with items in its own lists. Then, if it has new marks, write a marks node: if the list's last one holds fewer than 64, the new node holds its marks and the new ones, and points to the one before it; otherwise it holds the new ones and points to the last. Then, if any item is new or has a new node, and the list has more than one item, do 3 from its root. When a list outgrows its levels, the old root becomes the first child of a new one.
3. *A branch:* do 3 for each child with a new or changed item, in order, then write the branch. *A page:* write it.

**When to write one** is up to the writer. The reference writer adds a line after 4000 appends or 1 MiB since the last one, whichever comes first. There is never more than one for the same version.

## 6. Reading

| Need | Method | Cost |
|---|---|---|
| Open | Back from the end to the last index line | The records since it |
| Item m of a list | Down its pages, or among the records since the index | O(log₁₆ n) per list on the path |
| An item's values | Its append's line, then its body | 1 or 2 reads |
| The count of a list at a past moment | Down its branches by position | O(log₁₆ n) |
| Version v, or the last append at or before a time | Back over index lines by jumps, then the records between two of them | O(log n), and one stretch |
| A page of rows | One page node per 16 rows, then each row's append | |
| Everything since a version | The records after it | |
| Text | All bodies, from the end | Brute force |

## 7. Writing and recovery

- Each append is one write. A bulk writer may put many appends in one write.
- One writer at a time holds a lock on the file.
- A value must match its type. A `path` must name something that exists before the append: an item, a list, an object, or a value that is there. It has no negative numbers. Text is never inspected.
- If the clock steps back, an append gets the time of the one before it.
- A writer may leave out a field of an object whose value is the field's default; the reference writer does. It reads the same (§3).

A crash can leave part of an append at the end of the file, or a group without its last line. A reader uses the last line that is a valid record and doesn't start with `=&[`: it parses, what is between it and the index line before it chains back without a gap, the versions and times follow each other, each item is the next of its list, and, for an append, the marks around its values are where the lengths say. It ignores the bytes after that, and a writer cuts them off when it opens the file.

The format is only as safe as what the file system keeps. After a process crash the file holds every append that was written. After a power loss it holds, for certain, what was written before the last fsync that succeeded: a writer that syncs each append keeps each one, but the append being written may leave bytes a reader takes for damage, or zeros inside its text. A writer that doesn't sync may lose any page written since the system last wrote it back, also in the middle of the file, and with it a gap, so that the file reads as damaged, or zeros inside older text, which no reader can tell from text.

A writer cuts off an unfinished group whole. It must not cut off other whole records. If a complete line right after the last valid record ends a record that starts where that one ends, the file is damaged, not torn, and the writer refuses it. The same holds if any whole record comes later: a line that parses as an append's or an index line's, with a version after the last valid one's (or after those of the unfinished group; for an index line, also the same version), or as a schema's whose link isn't 0; it may stand behind other bytes on its line, if an LF was damaged. The same holds for what is left of a damaged line: such a version and its time with either mark beside them, or a line that ends in a closing mark and letters and doesn't parse; and for a file that ends in a complete line that starts like a record's. An unfinished group's own lines, each starting where the one before ends, are not damage, and nor is the first part of a line at the end of the file. Text in a torn append can look like such a record; the writer then refuses a file it could have cut, which loses nothing.

## 8. Check

`check` reads the whole file and requires everything above: each record starts where the last ends, versions count up from 1, times don't decrease, every item has the next number of an existing list, every value matches its type, the marks in each body are in place, and each index line is, byte for byte, the one that belongs there.

## 9. Compatibility

| A reader meets | It |
|---|---|
| A major version other than 2 | Refuses the file |
| A newer minor version | Reads it by these rules |

A 1.2 file is a different format. `trak convert` rewrites one as 2.0.
