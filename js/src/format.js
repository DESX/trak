// Records: a body, then a line that ends it (SPEC §4). A port of go/format.go.

import { FormatError } from "./errors.js";
import { Kind } from "./schema.js";
import { decodeVLQs } from "./vlq.js";

/** The file's first line. The first record follows it. */
export const MAGIC = "trak 2.0\n";
export const FIRST = MAGIC.length;

const enc = new TextEncoder();
const dec = new TextDecoder();

export const isIndex = (s) => /^(0|[1-9][0-9]{0,17})$/.test(s);

/** Split an item's path into its list and number, or return null. */
export function splitItem(path) {
  const i = path.lastIndexOf(".");
  if (i <= 0 || !isIndex(path.slice(i + 1))) return null;
  return [path.slice(0, i), Number(path.slice(i + 1))];
}

/**
 * Parse the line `bytes`, which ends at file offset `end`. Returns
 * { kind: "append" | "index" | "schema", start, footer, end, vals, at }, and for an
 * append or an index { version, ms, stamp }, and for an append { path, op }, where op
 * is "added", "removed" or "restored", and more: true if another append of its group
 * follows (a line that starts =&[). The body is [start, footer).
 */
// ascii is bytes[lo, hi) as a string if they are all ASCII, which a line's head
// mostly is, or null. It is much cheaper than a TextDecoder for a short string.
function ascii(bytes, lo, hi) {
  let s = "";
  for (let i = lo; i < hi; i++) {
    if (bytes[i] > 127) return null;
    s += String.fromCharCode(bytes[i]);
  }
  return s;
}

export function parseLine(bytes, end) {
  const footer = end - bytes.length;
  const bad = (msg) => new FormatError(msg, footer);
  if (bytes.length < 8 || bytes[bytes.length - 1] !== 10) throw bad("no record ends here");
  const c = String.fromCharCode(bytes[0]);
  const more = c === "=" && bytes[1] === 38;
  if ((c !== "=" && c !== "#") || (bytes[1] !== bytes[0] && !more) || bytes[2] !== 91 || bytes[3] !== 32) throw bad("no record ends here");
  let i = 4;
  while (i < bytes.length && !(bytes[i] === 32 && bytes[i + 1] === 93 && bytes[i + 2] === bytes[0] && bytes[i + 3] === bytes[0])) i++;
  if (i >= bytes.length) throw bad(`the line has no ]${c}${c}`);
  const head = ascii(bytes, 4, i) ?? dec.decode(bytes.subarray(4, i));
  const at = footer + i + 4;
  const vals = decodeVLQs(bytes, i + 4, bytes.length - 1, footer);
  const r = { kind: c === "=" ? "append" : head === "schema" ? "schema" : "index", start: footer, footer, end, vals, at };
  if (r.kind !== "schema") {
    const parts = head.split(" ");
    if (parts.length !== 3) throw bad("the line must hold a path, a version and a time");
    if (!/^[1-9][0-9]*$/.test(parts[1])) throw bad(`bad version ${JSON.stringify(parts[1])}`);
    r.version = Number(parts[1]);
    r.stamp = parts[2];
    r.ms = parseStamp(parts[2]);
    if (r.ms == null) throw bad(`bad timestamp ${JSON.stringify(parts[2])}`);
    if (r.kind === "index") {
      if (parts[0] !== "index") throw bad(`unknown line ${JSON.stringify(parts[0])}`);
      return r;
    }
    const op = { "-": "removed", "+": "restored" }[parts[0][0]];
    r.op = op ?? "added";
    r.more = more;
    r.path = op ? parts[0].slice(1) : parts[0];
  }
  if (!vals.length || vals[0] > footer - FIRST) throw bad("the body length is missing or too long");
  r.start = footer - vals[0];
  r.vals = vals.slice(1);
  return r;
}

/**
 * Find an append's leaves in its body: sets r.list, r.m, r.item (a field), r.gone (the
 * absent opt objects) and r.leaves, each { field, rel, present, off, n } with off from
 * the body's start. `schema` is the one in force there.
 */
export function layout(r, schema) {
  const split = splitItem(r.path);
  if (!split) throw new FormatError(`${JSON.stringify(r.path)} is not an item's path`, r.footer);
  [r.list, r.m] = split;
  const list = schema.field(r.list);
  if (list?.kind !== Kind.list || /[*-]/.test(r.list)) throw new FormatError(`${r.list} is not a list`, r.footer);
  r.item = list.item;
  r.leaves = [];
  r.gone = [];
  if (r.op !== "added") {
    if (r.start !== r.footer || r.vals.length) throw new FormatError("a removal has no body", r.footer);
    return r;
  }
  let pos = 0;
  let off = 0;
  const next = () => r.vals[pos++] ?? 0;
  const leaf = (f, rel) => {
    let n = next();
    let present = true;
    if (f.optional || f.hasDefault) {
      present = n > 0;
      if (present) n--;
    }
    const p = { field: f, rel, present, off: 0, n };
    if (present) {
      const [open, close] = frame(f, rel);
      p.off = off + open.length;
      off += open.length + n + close.length;
    }
    r.leaves.push(p);
  };
  const walk = (type, prefix) => {
    for (const f of type.fields) {
      const rel = prefix + f.name;
      if (f.isLeaf) leaf(f, rel);
      else if (f.kind === Kind.object) {
        if (f.optional && next() === 0) r.gone.push(`${rel}.`);
        else walk(f.type, `${rel}.`);
      }
    }
  };
  if (r.item.kind === Kind.object) walk(r.item.type, "");
  else leaf(r.item, r.item.name);
  if (pos !== r.vals.length) throw new FormatError(`${r.vals.length} lengths, the item has ${pos}`, r.at);
  if (off !== r.footer - r.start) throw new FormatError(`the lengths give a body of ${off} bytes, not ${r.footer - r.start}`, r.at);
  return r;
}

/** What stands before and after a value. */
function frame(f, rel) {
  return f.kind === Kind.text ? [`--[ ${rel} ]--\n`, `\n--[ /${rel} ]--\n`] : [`${rel}: `, "\n"];
}

/** Check the framing around every value of a laid out append. */
export function checkBody(r, body) {
  const has = (at, s) => enc.encode(s).every((b, i) => body[at + i] === b);
  for (const p of r.leaves) {
    if (!p.present) continue;
    const [open, close] = frame(p.field, p.rel);
    if (!has(p.off - open.length, open)) throw new FormatError(`body: expected ${open.trim()}`, r.start + p.off - open.length);
    if (!has(p.off + p.n, close)) throw new FormatError(`body: expected the end of ${p.rel}`, r.start + p.off + p.n);
  }
}

/** Milliseconds since the epoch for a trak timestamp, or null. */
export function parseStamp(s) {
  const m = /^(\d{8})T(\d{2})(\d{2})(\d{2})\.(\d{3})Z$/.exec(s);
  if (!m) return null;
  const day = dayStart(m[1]);
  const [h, mi, sec, ms] = [m[2], m[3], m[4], m[5]].map(Number);
  if (day === null || h > 23 || mi > 59 || sec > 59) return null;
  return day + ((h * 60 + mi) * 60 + sec) * 1000 + ms;
}

// The start of a day, YYYYMMDD, or null for a day its month doesn't have.
// Lines in a row mostly share their day, so the last one is kept.
let lastDay = "", lastStart = null;
function dayStart(d) {
  if (d !== lastDay) {
    const t = Date.parse(`${d.slice(0, 4)}-${d.slice(4, 6)}-${d.slice(6)}T00:00:00Z`);
    // The round trip rejects days a month doesn't have.
    lastStart = Number.isNaN(t) || new Date(t).toISOString().slice(0, 10).replace(/-/g, "") !== d ? null : t;
    lastDay = d;
  }
  return lastStart;
}
