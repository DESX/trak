// Reading a trak file at any moment (SPEC §6). A port of go/file.go and go/view.go: every
// read is async and goes through the block cache.

import { FormatError, NotFoundError, UnsupportedVersionError } from "./errors.js";
import { FIRST, checkBody, isIndex, layout, parseLine, splitItem } from "./format.js";
import { FANOUT, levels, parseIndex } from "./nodes.js";
import { Kind, parseSchema } from "./schema.js";
import { Blocks } from "./source.js";

const dec = new TextDecoder();
const enc = new TextEncoder();

const EMPTY = Object.freeze({ count: 0, marks: null, one: null, root: null });

/**
 * The newest index line and everything after it. Views of any moment read through it.
 * It only grows; a new index line starts a new one.
 */
class State {
  constructor(tree, size) {
    this.tree = tree;
    this.size = size; // the end of the last record
    this.recent = []; // the appends after the tree
    this.tail = new Map(); // list path → { base, ends, marks } since the tree
    this.open = false; // the last append is in a group that goes on
  }
  get last() {
    return this.recent[this.recent.length - 1] ?? this.tree;
  }
  get version() {
    return this.last?.version ?? 0;
  }
  get ms() {
    return this.last?.ms ?? 0;
  }
  /** A copy to change while views go on reading this one. */
  clone() {
    const c = new State(this.tree, this.size);
    c.recent = [...this.recent];
    c.open = this.open;
    for (const [k, t] of this.tail) c.tail.set(k, { base: t.base, ends: [...t.ends], marks: [...t.marks] });
    return c;
  }
}

/** The first i in [0, n) that ok holds for, or n. It must hold for every i after one it holds for. */
function firstWhere(n, ok) {
  let lo = 0;
  while (lo < n) {
    const mid = Math.floor((lo + n) / 2);
    if (ok(mid)) n = mid;
    else lo = mid + 1;
  }
  return lo;
}

/**
 * Promises of values by key, the oldest dropped first once their weight, a
 * count unless `weigh` says otherwise, passes `max`. A failed load is dropped.
 */
class Cache {
  constructor(max, weigh = () => 1) {
    this.max = max;
    this.weigh = weigh;
    this.map = new Map(); // key → { p, w }, oldest first
    this.used = 0;
  }

  set(key, value) {
    const had = this.map.get(key);
    if (had) {
      this.map.delete(key);
      this.used -= had.w;
    }
    this.get(key, () => Promise.resolve(value));
  }

  get(key, load) {
    const had = this.map.get(key);
    if (had) return had.p;
    const e = { p: load(), w: 0 };
    this.map.set(key, e);
    e.p.then(
      (v) => {
        if (this.map.get(key) !== e) return;
        e.w = this.weigh(v);
        this.used += e.w;
        for (const [k, old] of this.map) {
          if (this.used <= this.max || old === e) break;
          this.map.delete(k);
          this.used -= old.w;
        }
      },
      () => this.map.get(key) === e && this.map.delete(key),
    );
    return e.p;
  }
}

/** Whether the line at s in data starts like a record: `==[ `, `=&[ ` or `##[ `. */
function lineStart(data, s) {
  return (data[s] === 61 || data[s] === 35) && (data[s + 1] === data[s] || (data[s] === 61 && data[s + 1] === 38)) && data[s + 2] === 91 && data[s + 3] === 32;
}

// Damage (SPEC §7), on lines decoded a byte to a character.
const MAX_LINE = 8 << 20;
const latin1 = new TextDecoder("latin1");
const isLetter = (c) => /^[A-Za-z]$/.test(c);
const STAMP = /^\d{8}T\d{6}\.\d{3}Z$/;

/**
 * Whether a line holds a record's line with a version after `version`, or what damage
 * left of one: its version and time with a mark on either side, or its closing mark
 * and letters. It may hold other bytes too, if the LF before or after the record's
 * line is damaged. A line without LF, the last of the file, may be the first part of
 * a record's: that is torn.
 */
function hasRemains(line, version) {
  const whole = line.endsWith("\n");
  let copied = false;
  for (let z = 20; z < line.length; z++) {
    if (line[z] !== "Z" || line[z - 20] !== " " || !STAMP.test(line.slice(z - 19, z + 1))) continue;
    const head = line.slice(0, z - 20);
    const rest = line.slice(z + 1);
    const v = head.lastIndexOf(" ");
    if (v < 0) continue;
    const p = v > 0 ? head.lastIndexOf(" ", v - 1) + 1 : 0;
    if (!head.slice(0, p).endsWith("[ ") && !rest.startsWith(" ]")) continue;
    const digits = head.slice(v + 1);
    if (!/^\d{1,19}$/.test(digits) || BigInt(digits) >= 2n ** 63n) continue;
    const n = Number(digits);
    copied = true;
    // An index line repeats the version before it.
    const later = n > version || (n === version && head.slice(p, v) === "index");
    if (later && (whole || !startsMark(rest))) return true;
  }
  if (copied || !whole) return false;
  const n = closingMark(line);
  return n >= 0 && isLetter(line[n + 4] ?? "") && !line.slice(0, n).endsWith("[ schema");
}

/** Whether s is the first part of what follows a line's time: the closing mark and letters. */
function startsMark(s) {
  for (let i = 0; i < s.length; i++) {
    if (i < 4 ? s[i] !== " ]=="[i] && s[i] !== " ]##"[i] : !isLetter(s[i])) return false;
  }
  return true;
}

/** Where the " ]==" or " ]##" is that ends a line but for its letters, or -1. */
function closingMark(line) {
  let n = line.endsWith("\n") ? line.length - 1 : line.length;
  while (n > 0 && isLetter(line[n - 1])) n--;
  const h = line.slice(0, n);
  return h.endsWith(" ]==") || h.endsWith(" ]##") ? n - 4 : -1;
}

/**
 * Where a record's line starts in a line that ends like one, with its closing mark
 * and letters: at the last opening mark before them, or -1.
 */
function recordIn(line) {
  const n = closingMark(line);
  if (n < 0) return -1;
  const head = line.slice(0, n);
  return Math.max(head.lastIndexOf("==[ "), head.lastIndexOf("=&[ "), head.lastIndexOf("##[ "));
}

export class TrakFile {
  /** Open a file over a source. Options: { blockSize, maxBytes, log }. */
  static async open(source, opts = {}) {
    const f = new TrakFile(new Blocks(source, opts));
    await f.checkMagic();
    await f.advance(source.size);
    if (!f.st) throw new FormatError("the file has no schema", FIRST);
    return f;
  }

  constructor(blocks) {
    this.blocks = blocks;
    this.magic = "";
    this.schemas = []; // { start, end, schema }, oldest first
    this.st = null;
    this.records = new Cache(100_000); // end → a laid out append
    // end → a parsed index line, bounded by the lines' length: parsed, a line
    // takes several times that, and in a file of many lists one can be 400 KB.
    this.indexes = new Cache(16 << 20, (x) => x.end - x.start);
    this.heads = new Cache(1 << 14); // end → an index line's header, for walking over it
    this.segments = new Cache(64); // an index line's end → the appends before it
  }

  /** The newest schema. */
  get schema() {
    return this.schemas[this.schemas.length - 1].schema;
  }
  /** The latest version: the number of appends. */
  get version() {
    return this.st.version;
  }
  /** The end of the last record. Bytes after it are a torn append. */
  get size() {
    return this.st.size;
  }

  async checkMagic() {
    const head = dec.decode(await this.blocks.read(0, 64));
    const nl = head.indexOf("\n");
    if (nl < 0 || !head.startsWith("trak ")) throw new FormatError("not a trak file", 0);
    const ver = head.slice(5, nl);
    if (!/^\d+\.\d+$/.test(ver)) throw new FormatError(`bad version ${JSON.stringify(ver)}`, 5);
    if (!ver.startsWith("2.") || nl + 1 !== FIRST) throw new UnsupportedVersionError(ver);
    this.magic = head.slice(0, nl);
  }

  // Records.

  cached(cache, key, load) {
    return cache.get(key, load);
  }

  async rawRecord(end) {
    if (end <= FIRST) throw new FormatError("no record ends here", end);
    const [, line] = await this.blocks.lineBefore(end, FIRST, 1 << 28);
    return parseLine(line, end);
  }

  /** The append ending at `end`, laid out. */
  record(end) {
    return this.cached(this.records, end, async () => {
      const r = await this.rawRecord(end);
      if (r.kind !== "append") throw new FormatError("no append ends here", end);
      return layout(r, schemaAt(this.schemas, r.start).schema);
    });
  }

  /** An index line's header: its version, time, links and schema, but no nodes. */
  head(end) {
    const whole = this.indexes.map.get(end);
    if (whole) return whole.p;
    return this.cached(this.heads, end, async () => {
      const r = await this.rawRecord(end);
      if (r.kind !== "index") throw new FormatError("no index line ends here", end);
      return parseIndex(r, true);
    });
  }

  index(end) {
    return this.cached(this.indexes, end, async () => {
      const r = await this.rawRecord(end);
      if (r.kind !== "index") throw new FormatError("no index line ends here", end);
      return parseIndex(r);
    });
  }

  /**
   * The records from `end` back to `floor`, newest first, stopping after one that
   * `stop` holds for. Reads ahead in growing pieces, past bodies it doesn't need.
   *
   * `buf` is what was already read, from `lo` to `end`. It throws at a position in
   * `dead`, and adds the one it can't read a record before. What it read is in `out`.
   */
  async back(end, floor, stop = () => false, { lo = end, buf = null, dead = new Set(), out = [] } = {}) {
    let hi = end;
    let size = buf ? 1 << 17 : 1 << 16;
    while (end > floor) {
      if (dead.has(end)) throw new FormatError("the record that ends here doesn't follow from the start", end);
      let from = -1;
      for (;;) {
        if (buf && end > lo && end <= hi) {
          if (buf[end - lo - 1] !== 10) {
            dead.add(end);
            throw new FormatError("no record ends here", end);
          }
          const i = end - lo < 2 ? -1 : buf.lastIndexOf(10, end - lo - 2);
          if (i >= 0 || lo <= FIRST) {
            from = i + 1;
            break;
          }
          size *= 2; // the line starts before the piece
        }
        lo = Math.max(FIRST, end - size);
        hi = end;
        buf = await this.blocks.read(lo, hi - lo);
        if (size < 1 << 21) size *= 2;
      }
      let r;
      try {
        r = parseLine(buf.subarray(from, end - lo), end);
      } catch (e) {
        dead.add(end);
        throw e;
      }
      out.push(r);
      if (stop(r)) break;
      end = r.start;
    }
    return out;
  }

  // Schemas.

  /** `known` with the schemas after it, up to the one whose line ends at `end`. */
  async loadSchemas(known, end) {
    const out = [...known];
    const chain = [];
    const last = known[known.length - 1]?.end ?? 0;
    while (end > last) {
      const r = await this.rawRecord(end);
      if (r.kind !== "schema" || r.vals.length !== 1 || (r.vals[0] === 0) !== (r.start === FIRST) || r.vals[0] > r.start - FIRST) {
        throw new FormatError("expected a schema line here", end);
      }
      chain.push(r);
      end = r.vals[0] === 0 ? 0 : r.start - (r.vals[0] - 1);
    }
    if (end !== last) throw new FormatError("the schemas don't follow each other", end);
    for (const r of chain.reverse()) {
      const text = dec.decode(await this.blocks.read(r.start, r.footer - r.start));
      if (!text.endsWith("\n")) throw new FormatError("the schema text must end with LF", r.footer);
      const schema = parseSchema(text);
      if (out.length) schema.extend(out[out.length - 1].schema);
      out.push({ start: r.start, end: r.end, schema });
    }
    return out;
  }

  // Finding the end (SPEC §7).

  /** Move up to the last valid record at or before `size`. */
  async advance(size) {
    this.seen = size;
    const floor = this.st?.size ?? FIRST;
    let chunk = 1 << 16;
    let first = null;
    const dead = new Set();
    for (let end = size; end > floor; ) {
      const lo = Math.max(end - chunk, floor);
      const data = await this.blocks.read(lo, end - lo);
      let e = data.lastIndexOf(10) + 1;
      while (e > 0) {
        const s = e < 2 ? 0 : data.lastIndexOf(10, e - 2) + 1;
        if (s === 0 && lo > floor) break; // the line may start before this piece
        if (lineStart(data, s)) {
          try {
            // Seen here, an unfinished group of any length costs no walk.
            if (data[s + 1] === 38) throw new FormatError("the group of appends isn't finished", lo + s);
            if (!dead.has(lo + e)) return await this.moveTo(lo + e, lo, data.subarray(0, e), dead);
          } catch (err) {
            if (!(err instanceof Error) || !/Format|Schema|NotFound|Unsupported/.test(err.name)) throw err; // the source failed
            first ??= err;
          }
        }
        e = s;
      }
      if (e === data.length && lo > floor) chunk *= 4;
      else end = lo + e;
    }
    if (!this.st && first) throw first;
  }

  /**
   * Make the record ending at `end` the last one, or throw and change nothing. `buf` is
   * what was already read, from `lo` to `end`.
   *
   * When it fails, it adds to `dead` the ends of the records that can't be the last one
   * for the same reason: those that chain back to what is wrong. Without that, looking
   * for the end behind a damaged record would walk back to it from every record after.
   */
  async moveTo(end, lo, buf, dead) {
    const recs = []; // the newest first
    const at = { bad: Infinity }; // on failure, how many of recs, from the newest, are dead
    try {
      await this.follow(end, lo, buf, dead, recs, at);
    } catch (e) {
      dead.add(end);
      for (const r of recs.slice(0, at.bad)) if (r.kind !== "index") dead.add(r.end);
      throw e;
    }
  }

  async follow(end, lo, buf, dead, walked, at) {
    const recs = await this.back(end, this.st?.size ?? FIRST, (r) => r.kind === "index", { lo, buf, dead, out: walked });
    let schemas = this.schemas;
    let st = this.st;
    let tree = null;
    if (recs[recs.length - 1].kind === "index") {
      tree = parseIndex(recs.pop());
      const [before] = (await this.back(tree.start, FIRST, (r) => r.kind !== "schema")).slice(-1);
      if (before?.kind !== "append" || before.more || before.version !== tree.version || before.ms !== tree.ms) {
        throw new FormatError(`the index line doesn't follow version ${tree.version}`, tree.start);
      }
      schemas = await this.loadSchemas(schemas, tree.schema);
      this.indexes.set(tree.end, tree);
      st = new State(tree, tree.end);
    } else if (!st) {
      if (recs[recs.length - 1].kind !== "schema") throw new FormatError("the file must start with its schema", FIRST);
      st = new State(null, FIRST);
    } else st = st.clone(); // views may be reading the state
    const order = [...recs].reverse();
    // Read what the checks need from the index at once, rather than list by list.
    const lists = new Set(recs.filter((r) => r.kind === "append").map((r) => splitItem(r.path)?.[0]));
    if (st.tree) {
      const root = schemas[schemas.length - 1].schema.root;
      await Promise.all([...lists].map((l) => l && !st.tail.has(l) && this.findList(st, root, l).catch(() => {})));
    }
    for (const [i, r] of order.entries()) {
      at.bad = recs.length - i;
      if (r.start !== st.size) throw new FormatError("a gap before this record", r.start);
      if (r.kind === "schema") {
        if (st.open) throw new FormatError("a schema inside a group of appends", r.start);
        schemas = await this.loadSchemas(schemas, r.end);
      } else await this.apply(st, r, schemas);
      st.size = r.end;
    }
    at.bad = 0;
    const last = recs[0];
    if (last?.kind === "append") checkBody(last, await this.blocks.read(last.start, last.footer - last.start));
    for (const r of recs) if (r.kind === "append") this.records.set(r.end, r);
    this.schemas = schemas;
    this.st = st;
  }

  async apply(st, r, schemas) {
    const bad = (msg) => new FormatError(msg, r.footer);
    if (r.version !== st.version + 1) throw bad(`version ${r.version} follows version ${st.version}`);
    if (st.version > 0 && r.ms < st.ms) throw bad("its time is before the last append's");
    const { schema } = schemaAt(schemas, r.start);
    layout(r, schema);
    let t = st.tail.get(r.list);
    const entry = !t || r.op !== "added" ? await this.findList(st, schema.root, r.list) : null;
    t ??= { base: entry.count, ends: [], marks: [] };
    const count = t.base + t.ends.length;
    if (r.op === "added") {
      if (r.m !== count) throw bad(`the next item of ${r.list} is ${count}, not ${r.m}`);
      t.ends.push(r.end);
    } else {
      if (r.m >= count) throw bad(`${r.list} has no item ${r.m}`);
      const gone = (await this.removedItems(entry.marks, t.marks, st.size)).includes(r.m);
      if (gone === (r.op === "removed")) throw bad(`${r.path} was already ${r.op}`);
      t.marks.push({ m: r.m, end: r.end });
    }
    st.tail.set(r.list, t);
    st.recent.push(r);
    st.open = r.more;
  }

  /**
   * What is wrong, if the file is damaged before its end so that this shows less than
   * it holds: whole records follow the last one it could read. Null for a whole file,
   * and for a torn append at the end, which a crash leaves and which loses nothing
   * finished. About the file as it was opened or last refreshed.
   *
   * A crash leaves the first part of a write: whole records, then part of one. So the
   * file is damaged if a whole record comes after bytes that are none. A torn append's
   * own text may hold lines that look like records: a line counts if its version is
   * later than any before it, which copied from this file it isn't.
   */
  async damage(piece = 1 << 20) {
    const from = this.st?.size ?? FIRST;
    const size = this.seen ?? 0;
    // Follow the records that chain on from the last valid one. Lines of a group
    // that go on are passed over: if the group never ends, it is torn; if a line ends
    // it, that line is what is wrong. The tail is read in pieces, since the answer
    // usually comes from its first lines.
    let next = from;
    let version = this.version;
    let lo = from; // where buf starts
    let mem = new Uint8Array(0); // the buffer, which buf is the start of
    let buf = mem;
    let long = false; // in a line held in part
    let head = false; // and its start is like a record's
    for (let at = 0; lo + at < size; ) {
      let n = buf.indexOf(10, at) + 1;
      if (n === 0) {
        if (lo + buf.length < size) {
          // A line longer than MAX_LINE is held in part. Before all but its last half
          // is let go, what is left of a record is looked for in it: a record's own
          // line is never that long, so it is seen whole in one part or the next.
          if (buf.length - at > MAX_LINE) {
            if (hasRemains(latin1.decode(buf.subarray(at)), version)) {
              return new FormatError(`the file is damaged here: a record follows at byte ${lo + at}`, next);
            }
            if (!long) {
              const part = buf.subarray(at);
              [long, head] = [true, lineStart(part, Math.max(recordIn(latin1.decode(part)), 0))];
            }
            at = buf.length - MAX_LINE / 2;
          }
          const add = Math.min(piece, size - lo - buf.length);
          const keep = buf.length - at;
          if (mem.length < keep + add) {
            const bigger = new Uint8Array(Math.max(2 * mem.length, keep + add, 1 << 16));
            bigger.set(buf.subarray(at));
            mem = bigger;
          } else mem.copyWithin(0, at, buf.length);
          mem.set(await this.blocks.read(lo + buf.length, add), keep);
          [lo, buf, at] = [lo + at, mem.subarray(0, keep + add), 0];
          continue;
        }
        n = buf.length; // the last line, which was not finished
      }
      const bytes = buf.subarray(at, n);
      const start = lo + at;
      const end = lo + n;
      at = n;
      const line = latin1.decode(bytes);
      if (long) {
        // The rest of a line too long for a record. The file may end in it: then it
        // ends in a whole line, and isn't torn.
        if (line.endsWith("\n") && end === size && head) {
          return new FormatError(`the file is damaged here: the last line, which ends whole, is ${end - next} bytes long`, next);
        }
        long = false;
      } else if (line.endsWith("\n")) {
        // A record can also stand behind other bytes on its line: one without a body,
        // when the LF before it is damaged.
        const i = Math.max(recordIn(line), 0);
        let r = null;
        try {
          r = parseLine(bytes.subarray(i), end);
        } catch (err) {
          if (!(err instanceof FormatError)) throw err;
          if (end === size && lineStart(bytes, i)) return err; // the file ends in a whole line, so it isn't torn
        }
        if (r && i === 0 && r.start === next && r.more && r.version === version + 1) {
          [next, version] = [r.end, r.version];
          continue;
        }
        if (r && i === 0 && r.start === next) {
          try {
            await this.moveTo(r.end, r.end, null, new Set());
          } catch (err) {
            return err;
          }
          [next, version] = [r.end, this.version];
          continue;
        }
        if (r && (end === size || (r.kind === "schema" && !(r.vals.length === 1 && r.vals[0] === 0)))) {
          return new FormatError(`the file is damaged here: a whole record follows at byte ${r.footer}`, next);
        }
      }
      if (hasRemains(line, version)) return new FormatError(`the file is damaged here: a record follows at byte ${start}`, next);
    }
    return null;
  }

  /** Look for new appends. Returns true if there are any. */
  async refresh() {
    const before = this.version;
    const size = await this.blocks.source.refresh();
    if (size === this.blocks.size) return false;
    // Bytes after the last record may have been cut off and written over.
    this.blocks.invalidateFrom(Math.min(size, this.size));
    this.blocks.size = size;
    await this.advance(size);
    return this.version !== before;
  }

  // The index.

  async node(ref, kind) {
    const x = await this.index(ref.end);
    const n = x.nodes[ref.i - 1];
    if (n?.kind !== kind) throw new FormatError(`index: a pointer to the wrong node ${ref.i}`, x.start);
    return n;
  }

  async slotAt(node, slot) {
    if (!node) return EMPTY;
    return (await this.node(node, "object")).slots.find((e) => e.slot === slot) ?? EMPTY;
  }

  /** The items of the page holding item m of an entry. */
  async page(e, m) {
    if (e.count === 1) return [e.one];
    const missing = (r) => new FormatError(`index: item ${m} is missing`, r.end);
    let r = e.root;
    for (let h = levels(e.count) - 1; h > 0; h--) {
      const kid = (await this.node(r, "branch")).kids[Math.floor(m / FANOUT ** h) % FANOUT];
      if (!kid) throw missing(r);
      r = kid.node;
    }
    const { items } = await this.node(r, "page");
    if (m % FANOUT >= items.length) throw missing(r);
    return items;
  }

  /** How many items of an entry end at or before pos. */
  async countBefore(e, pos) {
    if (e.count <= 1) return e.count && e.one.end <= pos ? 1 : 0;
    let n = 0;
    let r = e.root;
    for (let h = levels(e.count) - 1; h > 0; h--) {
      const { kids } = await this.node(r, "branch");
      const j = firstWhere(kids.length, (i) => kids[i].first > pos) - 1;
      if (j < 0) return n;
      n += j * FANOUT ** h;
      r = kids[j].node;
    }
    const { items } = await this.node(r, "page");
    return n + firstWhere(items.length, (i) => items[i].end > pos);
  }

  /** The numbers of the items removed as of pos, sorted. */
  async removedItems(indexed, tail, pos) {
    const runs = [tail];
    for (let r = indexed; r; ) {
      const n = await this.node(r, "marks");
      if (n.prev && (n.prev.end > r.end || (n.prev.end === r.end && n.prev.i >= r.i))) throw new FormatError("index: removals point forward", r.end);
      runs.push(n.marks);
      r = n.prev;
    }
    const odd = new Set();
    for (const run of runs) for (const k of run) if (k.end <= pos && !odd.delete(k.m)) odd.add(k.m);
    return [...odd].sort((a, b) => a - b);
  }

  /** A list's entry in the index, checking that every item on the way to it exists. */
  async findList(st, root, list) {
    let type = root;
    let node = st.tree?.root ?? null;
    const segs = list.split(".");
    let rel = "";
    for (let i = 0; i < segs.length; i++) {
      rel += segs[i];
      const slot = type.slot(rel);
      if (slot < 0) {
        rel += ".";
        continue;
      }
      const e = await this.slotAt(node, slot);
      if (i === segs.length - 1) return e;
      const path = segs.slice(0, i + 1).join(".");
      i++;
      const m = isIndex(segs[i]) ? Number(segs[i]) : -1;
      node = null;
      if (m >= 0 && m < e.count) node = (await this.page(e, m))[m % FANOUT].node;
      else {
        const t = st.tail.get(path);
        if (m < 0 || !t || m >= t.base + t.ends.length) throw new NotFoundError(`${path} has no item ${segs[i]}`);
      }
      type = type.lists[slot].field.item.type;
      if (!type) throw new NotFoundError(`${path} holds values, not objects`);
      rel = "";
    }
    throw new NotFoundError(`${list} is not a list`);
  }

  // Moments.

  /** The appends between the index line before x and x, oldest first. */
  segment(x) {
    return this.cached(this.segments, x.end, async () => {
      const all = await this.back(x.start, Math.max(x.prev, FIRST));
      if (all.some((r) => r.kind === "index")) throw new FormatError("the index line skips one before it", x.start);
      const out = all.filter((r) => r.kind === "append").reverse();
      if (out[out.length - 1]?.version !== x.version) throw new FormatError(`the index line doesn't follow version ${x.version}`, x.start);
      // Callers find a version by its place.
      const bad = out.find((a, i) => a.version !== out[0].version + i);
      if (bad) throw new FormatError(`version ${bad.version} is out of order`, bad.footer);
      return out;
    });
  }

  /** The earliest index line at or before x that ok holds for; it holds for x. ok may be async. */
  async firstIndex(x, ok) {
    while (x.prev) {
      let p = await this.head(x.prev);
      if (!(await ok(p))) break;
      x = p;
      while (x.jump && (await ok((p = await this.head(x.jump))))) x = p;
    }
    return x;
  }

  /** A run of appends in file order that holds version v. */
  async around(v) {
    const { recent, tree } = this.st;
    if (recent.length && v >= recent[0].version && v <= recent[recent.length - 1].version) return recent;
    if (!(v >= 1) || !tree || v > tree.version) throw new NotFoundError(`version ${v} of ${this.version}`);
    return this.segment(await this.firstIndex(tree, (x) => x.version >= v));
  }

  /**
   * The append that made version v, laid out: { version, path, op, ms, stamp, start,
   * footer, end, leaves }.
   */
  async append(v) {
    const run = await this.around(v);
    return this.record(run[v - run[0].version].end);
  }

  /** The last version written at or before ms, 0 if there is none. */
  async versionAsOf(ms) {
    let { recent: run, tree } = this.st;
    if (!run.length || run[0].ms > ms) {
      if (!tree) return 0;
      if (tree.ms <= ms) return tree.version;
      run = await this.segment(await this.firstIndex(tree, (x) => x.ms > ms));
    }
    return run[0].version - 1 + firstWhere(run.length, (i) => run[i].ms > ms);
  }

  /** The appends of versions after < v ≤ upTo, in order. */
  async changes(after, upTo) {
    const out = [];
    for (let v = after + 1; v <= Math.min(upTo, this.version); v = out[out.length - 1].version + 1) {
      const run = await this.around(v);
      out.push(...run.slice(v - run[0].version, upTo - run[0].version + 1));
    }
    return out;
  }

  /** The nearest version after v (dir 1) or before it (dir -1) that changed something under a path, or 0. */
  async nextChange(v, dir, under = "") {
    const hit = (r) => !under || r.path === under || r.path.startsWith(`${under}.`);
    for (v += dir; v >= 1 && v <= this.version; ) {
      const run = await this.around(v);
      const first = run[0].version;
      const last = run[run.length - 1].version;
      for (; v >= first && v <= last; v += dir) if (hit(run[v - first])) return v;
      // Nothing in this stretch: find the next that has something.
      if (under && v >= 1 && v <= this.version) v = await this.skip(v, dir, under);
    }
    return 0;
  }

  /**
   * Past the stretches of the file where nothing under a path changed, from v on in
   * the direction dir; v is next to the end of a run already looked at. The index
   * says: a path's key in it (indexKey) never changes back.
   */
  async skip(v, dir, under) {
    const tree = this.st.tree;
    if (!tree) return v;
    if (dir > 0) {
      if (v - 1 > tree.version) return v;
      const a = await this.firstIndex(tree, (x) => x.version >= v - 1);
      const key = await this.indexKey(a, under);
      if ((await this.indexKey(tree, under)) === key) return tree.version + 1;
      const b = await this.firstIndex(tree, async (x) => x.version > a.version && (await this.indexKey(x, under)) !== key);
      return b.prev ? (await this.head(b.prev)).version + 1 : 1;
    }
    if (v > tree.version) return v;
    const p = await this.firstIndex(tree, (x) => x.version >= v);
    if (p.version !== v) return v;
    const key = await this.indexKey(p, under);
    const c = await this.firstIndex(p, async (x) => (await this.indexKey(x, under)) === key);
    return c.version;
  }

  /**
   * A string that, from one index line to a later one, changes if anything under the
   * path changed in between, and may change when nothing did. Nodes are only ever
   * written anew, so a node's place, and a list's count, never come back.
   */
  async indexKey(x, under) {
    if (!x.nodes) x = await this.index(x.end); // a header
    const ref = (r) => (r ? `${r.end}.${r.i}` : "-");
    const entry = (e) => `${e.count}:${ref(e.marks)}:${ref(e.root)}:${e.one ? `${e.one.end}/${ref(e.one.node)}` : "-"}`;
    let type = this.schema.root;
    let node = x.root;
    const segs = under.split(".");
    let rel = "";
    for (let i = 0; i < segs.length; i++) {
      rel += segs[i];
      const slot = type.slot(rel);
      if (slot < 0) {
        rel += ".";
        continue;
      }
      const e = await this.slotAt(node, slot);
      if (i === segs.length - 1) return entry(e);
      const m = isIndex(segs[++i]) ? Number(segs[i]) : -1;
      if (m < 0 || m >= e.count) return "none"; // not there yet, or not a path: nothing under it changed
      const item = (await this.page(e, m))[m % FANOUT].node;
      if (i === segs.length - 1) return `${ref(item)}:${ref(e.marks)}`;
      type = type.lists[slot].field.item.type;
      if (!type) return entry(e);
      node = item;
      rel = "";
    }
    // An object, or a plain value: the lists inside it.
    const keys = [];
    for (let s = 0; s < type.lists.length; s++) if (type.lists[s].rel.startsWith(rel)) keys.push(entry(await this.slotAt(node, s)));
    return keys.join(" ");
  }

  /** The tree at version v. Version 0 is the empty file. */
  async view(v = this.version) {
    const st = this.st;
    if (v === st.version) return new TView(this, st, st.size, st.last, this.schema);
    if (v === 0) return new TView(this, st, FIRST, null, schemaAt(this.schemas, FIRST).schema);
    const run = await this.around(v);
    const r = run[v - run[0].version];
    return new TView(this, st, r.end, r, schemaAt(this.schemas, r.end).schema);
  }

  async root(v) {
    return (await this.view(v)).root();
  }

  /** Resolve a path at version v: a TObject, TList or TLeaf. */
  async get(path, v) {
    return (await this.root(v)).get(path);
  }
}

/** The schema in force at pos. */
function schemaAt(all, pos) {
  let i = all.length - 1;
  while (i > 0 && all[i].end > pos) i--;
  return all[i];
}

/** The whole tree at one moment. */
export class TView {
  constructor(file, st, pos, last, defaults) {
    this.file = file;
    this.st = st;
    this.pos = pos; // items whose append ends after it aren't there yet
    this.version = last?.version ?? 0;
    this.ms = last?.ms ?? 0;
    this.schemas = file.schemas;
    this.schema = file.schema;
    this.defaults = defaults; // the schema whose defaults apply
  }
  /**
   * Whether the object at rel in the item that r wrote, or an object around it, is an
   * opt one that isn't there: r left it out, or it was new, as an opt, in a schema
   * after r. One that was new without opt is there, also if it becomes opt later.
   */
  absent(r, rel) {
    if (r.gone.some((g) => `${rel}.`.startsWith(g))) return true;
    let first = this.schemas.length - 1;
    while (first > 0 && this.schemas[first].end > r.start) first--;
    if (first === this.schemas.length - 1) return false;
    const parts = rel.split(".");
    return parts.some((_, i) => {
      const path = `${r.path}.${parts.slice(0, i + 1).join(".")}`;
      for (let n = first; n < this.schemas.length; n++) {
        const f = this.schemas[n].schema.field(path);
        if (f) return n > first && f.optional;
      }
      return false;
    });
  }

  /**
   * The default of a value that the append r says nothing about, or null: the newest
   * schema's, or that of the last one after r that had one. f is the newest schema's
   * field, and rel its path from the item.
   */
  lateDefault(r, f, rel) {
    if (f.hasDefault) return f.default;
    for (let i = this.schemas.length - 1; i > 0 && this.schemas[i].end > r.start; i--) {
      const g = this.schemas[i].schema.field(`${r.path}.${rel}`);
      if (g?.hasDefault) return g.default;
    }
    return null;
  }
  root() {
    return new TObject(this, this.schema.root, "", { type: this.schema.root, end: 0, node: this.st.tree?.root ?? null, removed: false }, "");
  }
  get(path) {
    return this.root().get(path);
  }
}

/** One object of a view: the root, an item, or a nested object. */
export class TObject {
  constructor(view, type, path, item, prefix) {
    this.view = view;
    this.file = view.file;
    this.type = type;
    this.path = path;
    this.item = item; // what it is, or is nested in: { type, end, node, removed }
    this.prefix = prefix; // its path inside that, with a trailing dot
  }

  get removed() {
    return this.item.removed;
  }

  child(name) {
    return this.path ? `${this.path}.${name}` : name;
  }

  /** The append that wrote the object, or null for the root. */
  async created() {
    return this.item.end ? this.file.record(this.item.end) : null;
  }

  /** Resolve a path from this object. Negative item numbers count from the end. */
  async get(path) {
    let cur = this;
    for (const seg of path ? path.split(".") : []) {
      if (cur instanceof TObject) cur = await cur.field(seg);
      else if (cur instanceof TList) {
        if (!/^-?\d+$/.test(seg)) throw new NotFoundError(`${cur.path} needs an item number, not ${JSON.stringify(seg)}`);
        cur = await cur.item(Number(seg));
      } else throw new NotFoundError(`${path} goes past a value`);
    }
    return cur;
  }

  /** The named field: a TLeaf, TObject or TList. */
  async field(name) {
    const f = this.type.field(name);
    if (!f) throw new NotFoundError(`${this.path || this.type.name} has no field ${name}`);
    if (f.kind === Kind.object) return this.nested(f);
    if (f.kind === Kind.list) return this.list(name);
    return this.leafOf(await this.created(), f, name);
  }

  nested(f) {
    return new TObject(this.view, f.type, this.child(f.name), this.item, `${this.prefix}${f.name}.`);
  }

  async list(name) {
    const { file, view } = this;
    const field = this.type.field(name);
    if (field?.kind !== Kind.list) throw new NotFoundError(`${this.path || this.type.name} has no list ${name}`);
    const path = this.child(name);
    const e = await file.slotAt(this.item.node, this.item.type.slot(this.prefix + name));
    const tree = view.st.tree;
    const indexed = tree && view.pos < tree.start ? await file.countBefore(e, view.pos) : e.count;
    const t = view.st.tail.get(path);
    const ends = t ? t.ends.slice(0, firstWhere(t.ends.length, (i) => t.ends[i] > view.pos)) : [];
    const removed = await file.removedItems(e.marks, t?.marks ?? [], view.pos);
    const top = removed[removed.length - 1];
    if (top >= indexed + ends.length) throw new FormatError(`index: ${path} has no item ${top} to remove`, view.pos);
    return new TList(view, field, path, e, indexed, ends, removed);
  }

  /** A plain leaf at `rel` from here, in the append that holds the object. */
  leafOf(r, f, rel) {
    const full = this.prefix + rel;
    const path = this.child(rel);
    const p = r.leaves.find((x) => x.rel === full);
    if (p?.present) return new TLeaf(this.file, f, path, r, r.start + p.off, p.n);
    if (p) return new TLeaf(this.file, f, path, r, 0, 0, p.field.hasDefault ? p.field.default : this.view.lateDefault(r, f, full));
    // The append is older than the field, or the field's object is absent.
    const dot = full.lastIndexOf(".");
    const absent = dot > 0 && this.view.absent(r, full.slice(0, dot));
    return new TLeaf(this.file, f, path, r, 0, 0, absent ? null : this.view.lateDefault(r, f, full));
  }

  /** Every plain leaf, nested objects' included, in schema order. */
  async leaves() {
    const r = await this.created();
    const out = [];
    const walk = (type, rel) => {
      for (const f of type.fields) {
        if (f.isLeaf) out.push(this.leafOf(r, f, rel + f.name));
        else if (f.kind === Kind.object) walk(f.type, `${rel}${f.name}.`);
      }
    };
    if (r) walk(this.type, "");
    return out;
  }
}

/** One list of a view. */
export class TList {
  constructor(view, field, path, entry, indexed, ends, removed) {
    this.view = view;
    this.file = view.file;
    this.field = field;
    this.path = path;
    this.entry = entry;
    this.indexed = indexed; // how many of its items are in the index
    this.ends = ends; // the items after the index
    /** The numbers of the removed items, sorted. */
    this.removed = removed;
  }

  /** How many items were ever added. */
  get count() {
    return this.indexed + this.ends.length;
  }

  /** The number of items, without the removed ones. */
  get length() {
    return this.count - this.removed.length;
  }

  isRemoved(m) {
    const i = this.before(m);
    return this.removed[i] === m;
  }

  /** How many removed items come before item m. */
  before(m) {
    return firstWhere(this.removed.length, (i) => this.removed[i] >= m);
  }

  /** The number of the row-th item that isn't removed. */
  number(row) {
    return row + firstWhere(this.removed.length, (i) => this.removed[i] - i > row);
  }

  /** Item m, a TObject or TLeaf, removed or not. A negative m counts back over those that aren't. */
  async item(m) {
    const n = m < 0 ? (this.length + m < 0 ? -1 : this.number(this.length + m)) : m;
    if (n < 0 || n >= this.count) throw new NotFoundError(`item ${m} of ${this.path}, which has ${m < 0 ? this.length : this.count}`);
    return (await this.items([n]))[0];
  }

  /** The items that aren't removed, rows lo ≤ i < hi. */
  range(lo, hi) {
    return this.items(Array.from({ length: Math.max(0, Math.min(hi, this.length) - lo) }, (_, i) => this.number(lo + i)));
  }

  /** Items lo ≤ m < hi, removed ones included. */
  rangeAll(lo, hi) {
    return this.items(Array.from({ length: Math.max(0, Math.min(hi, this.count) - lo) }, (_, i) => lo + i));
  }

  /** The items with the given numbers, read at once: one index page per 16 items. */
  async items(ms) {
    const pages = new Map();
    for (const m of ms) {
      const p = Math.floor(m / FANOUT);
      if (m < this.indexed && !pages.has(p)) pages.set(p, this.file.page(this.entry, m));
    }
    return Promise.all(
      ms.map(async (m) => {
        const path = `${this.path}.${m}`;
        const e = m < this.indexed ? (await pages.get(Math.floor(m / FANOUT)))[m % FANOUT] : { end: this.ends[m - this.indexed], node: null };
        const it = this.field.item;
        if (it.kind === Kind.object) return new TObject(this.view, it.type, path, { type: it.type, end: e.end, node: e.node, removed: this.isRemoved(m) }, "");
        const r = await this.file.record(e.end);
        if (r.leaves.length !== 1) throw new FormatError(`${path} should be a value`, r.footer);
        const p = r.leaves[0];
        return new TLeaf(this.file, it, path, r, r.start + p.off, p.n);
      }),
    );
  }

  /** A list of values' current one: the latest that isn't removed, or the default. */
  async current() {
    if (this.length) return this.item(-1);
    const f = this.view.defaults.field(this.path) ?? this.field;
    return new TLeaf(this.file, this.field.item, this.path, null, 0, 0, f.hasDefault ? f.default : null);
  }
}

/** One value. */
export class TLeaf {
  constructor(file, field, path, record, off, len, dflt) {
    this.file = file;
    this.field = field;
    this.path = path;
    /** The append that wrote it, or the one that left it out; null for a list's default. */
    this.record = record;
    this.off = off;
    this.dflt = dflt ?? null;
    /** The value is the schema's default: nothing was written. */
    this.isDefault = dflt != null;
    this.present = dflt !== null;
    this.len = dflt == null ? len : enc.encode(dflt).length;
  }

  /** The value's bytes, at most max of them. */
  async bytes(max = Infinity) {
    if (!this.present) return null;
    if (this.isDefault) return enc.encode(this.dflt).subarray(0, max);
    return this.file.blocks.read(this.off, Math.min(this.len, max));
  }

  async text(max = Infinity) {
    const b = await this.bytes(max);
    return b == null ? null : dec.decode(b);
  }
}
