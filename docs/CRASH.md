# What a crash leaves

Tested on 2026-12-24 on trak 2.0.0 (d014f89), Linux, Go 1.22. `cd go && ./internal/crash/run.sh` runs it all again; it needs `strace`. This pass changed nothing in the library.

## In short

- **The process dies (kill -9): safe**, with `Sync` on or off, except for an append made while another goroutine is in `Bulk`.
- **The power fails, `Sync` on:** what was acknowledged stays in the file. But the append being written can leave a file that `OpenWriter` refuses, or be accepted with wrong bytes.
- **The power fails, `Sync` off:** anything since the last time the system wrote its cache can be lost, refused, or accepted with wrong bytes. The docs don't say so.

## What held

| Test | Result |
|---|---|
| kill -9 at random moments, both `Sync` settings; single appends, groups, bulks, mixed | Two rounds, about 2,100 kills: every acknowledged append there, every group whole or absent, `check` clean |
| A file cut at every byte (62,466 bytes with groups and bulks) | The reader and the writer both end at the last whole append or group, every time |
| A file that can't grow (size limit), 1,200 runs | Nothing acknowledged is lost. After a failed `Bulk` the writer stops until reopened |
| Eight processes writing one file, 318 kills | One writer at a time, no version lost or doubled, `check` clean |
| Copying a file while it is written | Every copy opened and passed `check`; one rare case is below |

## How the power loss is modelled

`strace` records every write, truncate and fsync of a real run. Between two fsyncs each 4 KiB page may be on the disk as it was at any moment since the first, and the file may have any size it had. Bytes that never arrived read as zeros. Every combination up to 512 per window is opened, and a random sample beyond that.

This is what POSIX allows, not what one file system does. ext4 in its default mode mostly writes data before the size, so there the end is usually just cut short, which trak handles. It was not tested on a machine that lost power: build01 has no virtual machine or root for it.

## Findings, worst first

"Reproduced" means a real process did it. "Modelled" means a file built from the real system calls by the rules above.

**1. An append beside a `Bulk` is acknowledged but only in memory. Reproduced.** While one goroutine is in `Bulk`, `Append` or `Together` on another returns a version and no error, also with `Sync` on, and `kill -9` then loses it (`crash bulkloss`: versions 1 and 2 acknowledged, file at version 0). `Options.Sync` says "fsync every append" and a `Writer` is "safe for use by many goroutines". Fix: give the function its own handle, as `Together` does with `Group`, and make other appends wait until the bulk ends. A smaller fix: say in the docs that every append made while a `Bulk` runs is held with it. **Answered:** `Writer.Batch` does the first (`crash bulkloss batch`: both appends survive), and `Bulk`'s docs now say the second (DECISIONS E46).

**2. `Sync` on, power lost during an append: the file is refused, or wrong bytes are accepted. Modelled.** An append over several pages can reach the disk without one of them. If its line arrived and what is before it didn't, `OpenWriter` says the file is damaged, and the program can't start until a person cuts it. If the lost page is inside a text, the append is accepted with zeros in it and `check` passes. In a group only the last body is looked at on opening, so an earlier one can be all zeros: the group is accepted, and `check` fails from then on. Nothing acknowledged is lost.

| `Sync` on, texts up to | Moments tried | Some state refused | Some state with wrong bytes |
|---|---|---|---|
| Single appends, 600 bytes | 301 | 28 | 0 |
| Single appends, 18,000 bytes | 151 | 46 | 36 |
| Groups of 2 to 4, 9,000 bytes | 101 | 58 | 29 or more |
| Bulks, 12,000 bytes | 61 | 41 | 39 or more |

The index line has the same trouble: it is written after the fsync and has none of its own, so the next append can reach the disk without it. A plain zero tail, data in order but the size first, is refused at 536 of 62,467 places it can start, mostly those inside a record's line; with the fix, at the 9 inside the first line of the file (7).

Fix, tried in [fix.patch](../go/internal/crash/fix.patch) with no change to the format: with `Sync` on, a write that crosses a page boundary goes out without its last LF, then fsync, then the LF, then fsync. An index line is written the same way. Zeros at the end, or a whole sector of zeros after the last valid record, mean torn and not damaged. With it, no replay of single appends, groups or index lines is refused or has wrong bytes. The cost is a second fsync, only for a write that crosses a page boundary. It doesn't cover a `Bulk`, or a group over 1 MiB, which are written in pieces; those need a checksum, or an fsync before each piece's last line. The sector rule also cuts more of a file written with `Sync` off, so the writer should save what it cuts in a file beside it.

**3. The docs don't say what `Sync` off means. Modelled.** README and ASSESSMENT say "after a crash" without telling a process from a power loss. With `Sync` off, one lost page anywhere since the last write-back makes the file refused, or leaves zeros inside an old append that opening doesn't look at. Bittle's host opens its file without `Sync` (`host/loop.go:103`) and won't start on a refused file. Fix: state both cases in INTERFACE.md and SPEC §7, add a `trak` command that saves and cuts a bad tail, and let Bittle choose `Sync`, or an fsync every second or so (a `Writer.Flush` that syncs). **Answered in part:** INTERFACE.md and SPEC §7 now say it; the command and `Flush` are still to come.

**4. After a failed fsync, the file and the caller disagree. Reproduced** with an injected EIO. A single append that returned an error stays in the file and is there after reopening, so a caller that tries again writes it twice. A group is cut off again, but a reader that saw it first keeps its versions 9 and 10 for good, shows other text than the file, never sees anything later, and `Refresh` returns no error. Linux then takes the pages of the failed write for clean and never writes them, so after the reopening a power loss can leave that append's text as zeros for good, under later appends that were acknowledged (modelled, in 3 of 8 runs; the later appends themselves were intact). Fix, in fix.patch: when an fsync fails, cut the file back to where the append began, for single appends as for groups, so the next writer writes those pages again. With it the zeros are gone from all 8 runs. **Answered:** a failed fsync cuts a single append off again (groups were already), and `Refresh` returns `ErrCutBack` when the last record it read isn't where it was. One run still had 2 files of about 1,100 refused, where the cut was mixed with the next write, so the cut needs an fsync too; and the failed append can come back whole after a power loss. And `Refresh` should return an error, or start over, when the file is shorter than what it has read, or what follows doesn't chain on.

**5. `trak convert` and the server's conversion cache never fsync. Reproduced**, but for the power loss itself. `trak convert` reports success with nothing synced, and its user may then delete the 1.2 file. `trak serve` renames its copy into the cache with nothing synced (strace: one rename, no fsync). An empty copy under that name is then served for good as "not a trak file"; one cut to 500 of 1,530 bytes is served without any error, since an earlier copy is trusted by its name. Fix: open with `Sync` in `convert.File`, which costs one fsync at the end of the bulk, and sync the directory after the rename in `cmd/trak/old.go`.

**6. A reader beside a writer that cuts a torn end can get "unexpected EOF". Reproduced:** 20 to 62 times per run, from `Open` and `Refresh`, over 117 and 204 cuts. `Wait` and `Subscription.Next` pass it on, so a follower may stop for good. Reading again works, and no reader ever saw wrong data. Fix: when a read ends early, look at the size again and retry. **Answered:** `Open` and `Refresh` do, up to five times (`crash follow 15`: 146 errors before, none after).

**7. Power lost while a file is created leaves a file that is never opened again. Modelled.** If the size arrived and the bytes didn't, `OpenWriter` says "not a trak file". Nothing is lost, but the program doesn't start until the file is deleted. Fix: treat a file of only zeros, or a first schema followed by zeros, as unfinished.

**8. A copy can catch a big group half marked. Built by hand; 185 real copies didn't hit it.** A group over 1 MiB is written first and its last mark changed after. A copy that reads the end before the change and the rest after it has a group that goes on into the index line: it is refused, and shows only what came before the group. Fix: hold back the last append of a group until the group ends, so that nothing in the file is ever rewritten.

## The docs against what holds

| The docs say | What holds |
|---|---|
| "after a crash the file has all of them or none" (`Together`) | True for a process that dies. Not for a power loss, with `Sync` on or off (2) |
| "fsync every append" (`Sync`) | Not beside a `Bulk` (1), and not the index line (2) |
| "A crash leaves the first part of a write, so it can't leave whole records behind broken bytes" (E38) | True for a process that dies. Not for a power loss (2) |
| "nothing it made is kept and the file is as before" (`Together` that fails) | True of the file. Not of a reader that saw the group before its fsync failed (4) |
| "The failing append leaves nothing" on a full disk (STATUS) | Holds |
