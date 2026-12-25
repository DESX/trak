// The JS reader against the Go one on files spoiled at random: node test/random.mjs DIR
// reads the cases that the Go test TestWriteJSCases wrote to DIR, each a file and what
// the Go reader makes of it, and reports every difference. See tools/random-damage.sh.

import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { TrakFile } from "../src/index.js";
import { dump } from "./dump.js";

/** Bytes in memory that can grow, as a file being written to does. */
class Growing {
  constructor(bytes) {
    this.bytes = bytes;
    this.size = bytes.length;
  }
  async readRanges(ranges) {
    return ranges.map(([o, n]) => this.bytes.subarray(o, o + n));
  }
  async refresh() {
    this.size = this.bytes.length;
    return this.size;
  }
}

async function stateOf(f, want) {
  const s = { error: false, version: f.version, size: f.size, damaged: (await f.damage()) != null, dumps: {}, removed: {} };
  for (const k of Object.keys(want.dumps ?? {})) {
    try {
      const root = await f.root(Number(k));
      s.dumps[k] = await dump(root);
      const gone = [];
      for (const { rel } of root.type.lists) for (const m of (await root.get(rel)).removed) gone.push(`${rel}.${m}`);
      s.removed[k] = gone;
    } catch {
      s.dumps[k] = "error";
    }
  }
  for (const k of Object.keys(want.removed ?? {})) s.removed[k] ??= [];
  return s;
}

async function open(source) {
  try {
    return await TrakFile.open(source);
  } catch (e) {
    if (/Format|Schema|NotFound|Unsupported/.test(e.name)) return null;
    throw e;
  }
}

// What is compared: on a whole state, everything; on a failed open, only that.
function compare(what, got, want) {
  if (want.error || got.error) return want.error === got.error ? [] : [`${what}: opens ${!got.error}, Go ${!want.error}`];
  const out = [];
  for (const k of ["version", "size", "damaged"]) if (got[k] !== want[k]) out.push(`${what}: ${k} ${got[k]}, Go ${want[k]}`);
  for (const k of Object.keys(want.dumps)) {
    try {
      assert.deepEqual(got.dumps[k], want.dumps[k]);
    } catch {
      out.push(`${what}: version ${k} reads ${JSON.stringify(got.dumps[k]).slice(0, 300)}, Go ${JSON.stringify(want.dumps[k]).slice(0, 300)}`);
    }
    if (want.dumps[k] !== "error" && JSON.stringify(got.removed[k]) !== JSON.stringify(want.removed[k])) {
      out.push(`${what}: version ${k} removed ${got.removed[k]}, Go ${want.removed[k]}`);
    }
  }
  return out;
}

const dir = process.argv[2];
let n = 0;
let bad = 0;
for (const line of readFileSync(join(dir, "cases.jsonl"), "utf8").split("\n").filter(Boolean)) {
  const c = JSON.parse(line);
  const bytes = new Uint8Array(readFileSync(join(dir, c.name)));
  const problems = [];
  try {
    const f = await open(new Growing(bytes));
    problems.push(...compare("opened whole", f ? await stateOf(f, c.whole) : { error: true }, c.whole));
    const src = new Growing(bytes.subarray(0, c.cut));
    const g = await open(src);
    if ((g == null) !== (c.grown == null)) problems.push(`cut at ${c.cut}: opens ${g != null}, Go ${c.grown != null}`);
    else if (g) {
      src.bytes = bytes;
      let s;
      try {
        await g.refresh();
        s = await stateOf(g, c.grown);
      } catch (e) {
        if (!/Format|Schema|NotFound|Unsupported/.test(e.name)) throw e;
        s = { error: true };
      }
      problems.push(...compare(`opened at ${c.cut} and grown`, s, c.grown));
    }
  } catch (e) {
    problems.push(`threw ${e.stack}`);
  }
  n++;
  if (problems.length) {
    bad++;
    console.log(`${c.name} (${c.did.slice(0, 200)}):\n  ${problems.join("\n  ")}`);
  }
}
console.log(`${n} files, ${bad} that the JS reader reads differently`);
process.exitCode = bad ? 1 : 0;
