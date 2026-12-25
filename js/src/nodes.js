// Index lines (SPEC §5). A port of the reading half of go/index.go.

import { FormatError } from "./errors.js";
import { FIRST } from "./format.js";
import { jump } from "./vlq.js";

export const FANOUT = 16;

/** How many nodes deep a list of c > 1 items is. */
export function levels(c) {
  let h = 1;
  for (let full = FANOUT; full < c; full *= FANOUT) h++;
  return h;
}

/**
 * Parse an index line's nodes. A pointer to a node is { end, i }, the line's end and the
 * node's number from 1, or null. Sets r.k, r.prev, r.jump, r.schema (the ends of other
 * lines, 0 for none) and r.nodes, the root last:
 *
 *   { kind: "object", slots: [{ slot, count, marks, one: { end, node }, root }] }
 *   { kind: "page", items: [{ end, node }] }
 *   { kind: "branch", kids: [{ first, node }] }
 *   { kind: "marks", prev, marks: [{ m, end }] }
 */
/**
 * With head, only the header is read: enough to walk from one index line to another,
 * and a damaged node in a line only passed over isn't met.
 */
export function parseIndex(r, head = false) {
  const bad = (msg) => new FormatError(`index: ${msg}`, r.at);
  const { vals, start, end } = r;
  let pos = 0;
  const next = () => {
    if (pos >= vals.length) throw bad("the line ends early");
    return vals[pos++];
  };
  const back = (d) => {
    if (d === 0) return 0;
    if (d - 1 > start - FIRST) throw bad("a reference reaches before the first record");
    return start - (d - 1);
  };
  const nodes = [];
  const ptr = () => {
    const i = next();
    if (i === 0) return null;
    const d = next();
    if (d === 0 && i > nodes.length) throw bad(`a pointer to node ${i}`);
    return { end: d === 0 ? end : back(d), i };
  };
  const place = (before) => {
    const d = next();
    const p = before ? before + d : start - d;
    if (p > start || p < FIRST) throw bad("a position outside the records");
    return p;
  };
  const run = (max, one) => {
    const n = next();
    if (n === 0 || n > max) throw bad(`a node of ${n} entries`);
    const out = [];
    for (let j = 0; j < n; j++) out.push(one(out[j - 1]));
    return out;
  };
  r.k = next();
  r.prev = back(next());
  r.jump = back(next());
  r.schema = back(next());
  if (!r.k || !r.schema || (r.prev === 0) !== (r.k === 1) || (r.jump === 0) !== (jump(r.k) === 0)) throw bad("bad header");
  if (head) return r;
  while (pos < vals.length) {
    const kind = ["object", "page", "branch", "marks"][next()];
    const n = { kind };
    if (kind === "object") {
      n.slots = run(1 << 20, (last) => {
        const e = { slot: (last ? last.slot + 1 : 0) + next(), count: 0, marks: null, one: null, root: null };
        const c = next();
        e.count = Math.floor(c / 2);
        if (!e.count) throw bad("an empty list");
        if (c % 2) e.marks = ptr();
        if (e.count === 1) e.one = { end: place(0), node: ptr() };
        else if (!(e.root = ptr())) throw bad("a list without a node");
        return e;
      });
    } else if (kind === "page") n.items = run(FANOUT, (last) => ({ end: place(last?.end), node: ptr() }));
    else if (kind === "branch") {
      n.kids = run(FANOUT, (last) => {
        const k = { first: place(last?.first), node: ptr() };
        if (!k.node) throw bad("a branch without a child");
        return k;
      });
    } else if (kind === "marks") {
      n.prev = ptr();
      n.marks = run(2 ** 30, (last) => ({ m: next(), end: place(last?.end) }));
    } else throw bad("unknown node");
    nodes.push(n);
  }
  if (nodes[nodes.length - 1]?.kind !== "object") throw bad("the last node must be the root");
  r.nodes = nodes;
  r.root = { end, i: nodes.length };
  return r;
}
