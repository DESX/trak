// The JS reader against the Go one on files spoiled at random: node test/random.mjs DIR
// reads the cases that the Go test TestWriteJSCases wrote to DIR, each a file and what
// the Go reader makes of it, and reports every difference. See random-damage.sh.

import { readFileSync } from "node:fs";
import { join } from "node:path";
import { compare, open, stateOf } from "./state.js";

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
