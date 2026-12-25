import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import { fileURLToPath } from "node:url";
import { Blocks, BytesSource, NotFoundError, TrakFile, decodeVLQs, encodeVLQ, jump, parseSchema } from "../src/index.js";

const vec = (name) => readFileSync(fileURLToPath(new URL(`../../conformance/valid/${name}.trak`, import.meta.url)));

test("VLQs and jumps", () => {
  for (const [n, s] of [[0, "A"], [25, "Z"], [26, "bA"], [1520, "cgM"]]) {
    assert.equal(encodeVLQ(n), s);
    assert.deepEqual(decodeVLQs(new TextEncoder().encode(s), 0, s.length), [n]);
  }
  for (let n = 0; n < 5000; n += 7) assert.deepEqual(decodeVLQs(new TextEncoder().encode(encodeVLQ(n)), 0, encodeVLQ(n).length), [n]);
  assert.throws(() => decodeVLQs(new TextEncoder().encode("aB"), 0, 2), /leading zero/);
  assert.throws(() => decodeVLQs(new TextEncoder().encode("b"), 0, 1), /final capital/);
  assert.deepEqual([1, 2, 3, 4, 5, 6, 7].map(jump), [0, 1, 0, 3, 4, 3, 0]);
  // The jump walk reaches any earlier number in O(log n) steps.
  for (const [n, m] of [[1000, 1], [99999, 4321], [7, 6]]) {
    let cur = n;
    let steps = 0;
    while (cur > m) {
      cur = jump(cur) >= m ? jump(cur) : cur - 1;
      steps++;
    }
    assert.equal(cur, m);
    assert.ok(steps < 4 * Math.log2(n) + 4, `${steps} steps from ${n} to ${m}`);
  }
});

test("schema errors carry positions, descriptions and defaults are kept", () => {
  const s = parseSchema('# The root.\nroot r {\n  a: list(str) = "x\n\\"y\\"",   # an a\n  b: list({ c: num = -1.5, d: opt(enum(p, q)) }),\n}\n');
  assert.equal(s.root.desc, "The root.");
  assert.equal(s.root.field("a").desc, "an a");
  assert.equal(s.root.field("a").default, 'x\n"y"');
  assert.equal(s.field("b.*.c").default, "-1.5");
  assert.equal(s.field("b.3.d").typeString, "opt(enum(p, q))");
  assert.deepEqual(s.root.lists.map((l) => l.rel), ["a", "b"]);
  const d = parseSchema("# A test file.\n# Two lines.\n\n# The root.\nroot r { a: list(str) }\n");
  assert.equal(d.desc, "A test file. Two lines.");
  assert.equal(d.root.desc, "The root.");
  for (const [src, msg] of [
    ["root r { a: list(strr) }", /unknown type strr/],
    ["root r { a: list(str), a: list(num) }", /defined twice \(line 1, column 24\)/],
    ["object o { x: o }\nroot r { o: list(o) }", /contains itself/],
    ["object o { x: num }", /no root/],
    ["root r { a: str }", /holds only lists/],
    ["root r { a: list(num) = x }", /not a default/],
    ["root r { a: list(opt(str)) }", /list can't hold opt/],
  ]) assert.throws(() => parseSchema(src), msg);
});

test("items, rows and lookups by time", async () => {
  for (const name of ["005-growth", "006-growth-no-index"]) {
    const f = await TrakFile.open(new BytesSource(vec(name)));
    assert.equal(f.version, 617);
    const counts = await f.get("counts");
    assert.equal(counts.length, 600);
    assert.equal(await (await counts.item(599)).text(), "599");
    assert.equal(await (await f.get("counts.-600")).text(), "0");
    await assert.rejects(counts.item(600), NotFoundError);
    await assert.rejects(f.get("nope"), NotFoundError);
    const items = await counts.range(10, 50);
    assert.deepEqual(await Promise.all(items.map((x) => x.text())), Array.from({ length: 40 }, (_, i) => String(10 + i)));
    for (const v of [1, 2, 200, 617]) {
      const a = await f.append(v);
      assert.equal(a.version, v);
      assert.equal(await f.versionAsOf(a.ms), v);
      assert.equal(await f.versionAsOf(a.ms - 1), v - 1);
      assert.equal((await f.get("counts", v)).count + (await f.get("words", v)).count, v);
    }
    assert.equal(await f.versionAsOf(0), 0);
    assert.equal(await f.nextChange(1, 1, "words"), 2);
    assert.equal(await f.nextChange(617, -1, "words.0"), 2);
    assert.equal(await f.nextChange(2, 1, "words.0"), 0);
    assert.deepEqual((await f.changes(90, 95)).map((a) => a.version), [91, 92, 93, 94, 95]);
  }
});

test("removed items leave the rows and keep their paths; defaults fill in", async () => {
  const f = await TrakFile.open(new BytesSource(vec("008-removal")));
  const builds = await f.get("builds");
  assert.ok(builds.removed.length > 3);
  assert.equal(builds.length, builds.count - builds.removed.length);
  const rows = await builds.range(0, builds.length);
  assert.deepEqual(rows.map((o) => o.removed), rows.map(() => false));
  const m = builds.removed[0];
  assert.equal((await builds.item(m)).removed, true);
  assert.equal(await (await f.get(`builds.${m}.user`)).text(), `u${m}`);
  const retries = await (await f.get("config.retries")).current();
  assert.deepEqual([retries.isDefault, await retries.text()], [true, "2"]);
  const os = await f.get("builds.0.host.os");
  assert.deepEqual([os.isDefault, os.present, await os.text()], [true, true, "linux"]);
  assert.equal((await f.get("builds.0.parent")).present, false);
});

test("a growing file: refresh finds new appends and ignores a torn tail", async () => {
  const full = vec("005-growth");
  let size = 2000;
  const src = {
    get size() {
      return size;
    },
    async readRanges(ranges) {
      return ranges.map(([o, n]) => full.subarray(o, Math.min(o + n, size)));
    },
    async refresh() {
      return size;
    },
  };
  const f = await TrakFile.open(src);
  const v1 = f.version;
  assert.ok(v1 > 1 && f.size <= 2000);
  size = full.length - 5; // the last append torn
  assert.equal(await f.refresh(), true);
  assert.equal(f.version, 616);
  size = full.length;
  assert.equal(await f.refresh(), true);
  assert.equal(f.version, 617);
  assert.equal(await f.refresh(), false);
});

test("reads in one turn of the event loop go out as one request", async () => {
  const bytes = vec("005-growth");
  const log = [];
  const blocks = new Blocks(new BytesSource(bytes), { blockSize: 256, log: (r) => log.push(r) });
  await Promise.all([blocks.read(0, 10), blocks.read(5000, 10), blocks.read(300, 600), blocks.read(9000, 1)]);
  assert.equal(log.length, 1);
  assert.deepEqual(log[0].ranges, [[0, 1024], [4864, 256], [8960, 256]]);
  await blocks.read(0, 100); // cached
  assert.equal(log.length, 1);
  const [start, line] = await blocks.lineBefore(bytes.length, 0);
  assert.equal(new TextDecoder().decode(line).slice(0, 4), "==[ ");
  assert.equal(start + line.length, bytes.length);
});

test("nextChange skips what the index says didn't change, and agrees with a scan", async () => {
  for (const name of ["001-ci", "004-deep", "005-growth", "007-index-each", "008-removal", "009-schema-change", "011-group"]) {
    const f = await TrakFile.open(new BytesSource(vec(name)), { blockSize: 1 << 12 });
    const all = await f.changes(0, f.version);
    const unders = new Set(["config", "config.retries", "a.1", "a.1.b.0.in", "a.0.b.1.in.c", "builds.1.steps", "nothere.0"]);
    for (const a of all) for (let p = a.path; p; p = p.slice(0, Math.max(0, p.lastIndexOf(".")))) unders.add(p);
    for (const under of [...unders].slice(0, 40)) {
      const hits = all.filter((r) => r.path === under || r.path.startsWith(`${under}.`)).map((r) => r.version);
      for (let v = 0; v <= f.version; v += 1 + Math.floor(f.version / 60)) {
        const next = hits.find((h) => h > v) ?? 0;
        const prev = hits.findLast((h) => h < v) ?? 0;
        assert.equal(await f.nextChange(v, 1, under), next, `${name}: after ${v} under ${under}`);
        assert.equal(await f.nextChange(v, -1, under), prev, `${name}: before ${v} under ${under}`);
      }
    }
  }
});

test("a slow read from before a refresh doesn't put the old end of the file back", async () => {
  const full = new Uint8Array(300).fill(65);
  let size = 100;
  const held = [];
  const source = {
    get size() {
      return size;
    },
    readRanges: (ranges) => {
      const parts = ranges.map(([o, n]) => full.slice(o, Math.min(o + n, size)));
      return new Promise((ok) => held.push(() => ok(parts)));
    },
  };
  // A request goes out some turns of the event loop later, not some time later.
  const request = async () => {
    for (let i = 0; !held.length; i++) {
      assert.ok(i < 1000, "no request goes out");
      await new Promise((ok) => setImmediate(ok));
    }
  };
  const blocks = new Blocks(source, { blockSize: 64 });
  const before = blocks.read(0, 100);
  await request();
  assert.equal(held.length, 1);
  size = 300; // the file grows while the request is under way
  blocks.invalidateFrom(100);
  blocks.size = 300;
  held.shift()();
  assert.equal((await before).length, 100);
  const after = blocks.read(64, 64);
  await request(); // the old end is not in the cache
  held.shift()();
  assert.deepEqual([...(await after)], Array(64).fill(65));
  assert.equal(held.length, 0);
  await blocks.read(0, 64); // the block before the old end is still cached
});

/** A file of n appends to a list of numbers, as the Go writer makes it, one second apart. */
function counts(n) {
  let s = "trak 2.0\nroot r {\n  a: list(num),\n}\n##[ schema ]##bBA\n";
  const t0 = Date.UTC(2026, 0, 2, 3, 4, 5);
  for (let i = 0; i < n; i++) {
    const body = `a: ${i}\n`;
    const stamp = new Date(t0 + (i + 1) * 1000).toISOString().replace(/[-:]/g, "");
    s += `${body}==[ a.${i} ${i + 1} ${stamp} ]==${encodeVLQ(body.length)}${encodeVLQ(String(i).length)}\n`;
  }
  return new TextEncoder().encode(s);
}

test("a damaged file shows what comes before the damage, says so, and opens in linear time", async () => {
  const whole = counts(3000);
  const text = new TextDecoder().decode(whole);
  const line = text.indexOf("==[ a.100 101 ");
  const last = text.lastIndexOf("==[ ");
  for (const [what, at, version] of [
    ["mark", line, 100],
    ["path", line + 4, 100],
    ["version", line + 11, 100],
    ["time", line + 16, 100],
    ["end", text.indexOf("\n", line), 100],
    ["last", text.indexOf("]", last), 2999], // a whole line isn't torn
  ]) {
    const b = whole.slice();
    b[at] = 126; // ~
    const t0 = performance.now();
    const f = await TrakFile.open(new BytesSource(b));
    const ms = performance.now() - t0;
    assert.equal(f.version, version, what);
    assert.ok(ms < 1500, `${what}: opening took ${ms.toFixed(0)} ms`);
    const d = await f.damage();
    assert.ok(d, `${what}: no damage reported`);
    assert.equal(String(await f.damage(7)), String(d), `${what}: read in small pieces`);
    assert.equal((await f.get("a")).length, version, what);
  }
  // A whole file, and one torn in its last append, aren't damaged.
  for (const b of [whole, whole.subarray(0, last + 9), whole.subarray(0, text.lastIndexOf("a: 2999"))]) {
    const f = await TrakFile.open(new BytesSource(b));
    assert.equal(await f.damage(), null);
    assert.equal(await f.damage(7), null);
    assert.ok(f.version >= 2998);
  }
});
// Opening looks for the last record from the end back. What it has to pass over
// costs one walk, not one for each record.
const stamp = "20261113T090000.000Z";
const schemaText = "root r { a: list(num), t: list(text) }\n";
const head = `trak 2.0\n${schemaText}##[ schema ]##${encodeVLQ(schemaText.length)}A\n`;
const line = (i, open = "==[") => `a: 1\n${open} a.${i} ${i + 1} ${stamp} ]==FB\n`;
const lines = (from, to, open) => Array.from({ length: to - from }, (_, i) => line(from + i, open)).join("");

for (const [what, text, version] of [
  ["records after damage", `${head}${lines(0, 10)}${line(10).replace("==[", "~=[")}${lines(11, 20_000)}`, 10],
  ["an unfinished group", `${head}${lines(0, 10)}${lines(10, 100_000, "=&[")}`, 10],
  ["a torn text of lines like records", `${head}${lines(0, 10)}--[ t ]--\n${`==[ a.1 2 ${stamp} ]==PG\n`.repeat(100_000)}and th`, 10],
  ["whole records", `${head}${lines(0, 20_000)}`, 20_000],
]) {
  test(`opening a file with ${what} takes one walk`, { timeout: 20_000 }, async () => {
    const src = new BytesSource(new TextEncoder().encode(text));
    let reads = 0;
    const readRanges = src.readRanges.bind(src);
    src.readRanges = (r) => {
      reads++;
      return readRanges(r);
    };
    const t0 = performance.now();
    const f = await TrakFile.open(src);
    assert.equal(f.version, version);
    assert.ok(performance.now() - t0 < 5000, `it took ${Math.round(performance.now() - t0)} ms`);
    assert.ok(reads < 2000, `${reads} requests`);
  });
}

test("a long tail without LF costs damage() a bounded part of it at once", { timeout: 60_000 }, async () => {
  const head = counts(100);
  const b = new Uint8Array(head.length + (80 << 20));
  b.set(head);
  const f = await TrakFile.open(new BytesSource(b));
  assert.equal(f.version, 100);
  const base = process.memoryUsage().arrayBuffers;
  let peak = 0;
  const watch = setInterval(() => (peak = Math.max(peak, process.memoryUsage().arrayBuffers - base)), 1);
  try {
    assert.equal(await f.damage(), null);
  } finally {
    clearInterval(watch);
  }
  peak = Math.max(peak, process.memoryUsage().arrayBuffers - base);
  assert.ok(peak < 40 << 20, `damage() held ${peak >> 20} MB of an 80 MB tail`);
});

test("a finished record whose LF and the 9 MB after it are zeroed is damage, not a torn end", { timeout: 60_000 }, async () => {
  const head = counts(300);
  const text = new TextDecoder().decode(head);
  const lf = text.indexOf("\n", text.indexOf("==[ a.250 ")); // the LF of the line of a.250, version 251
  const b = new Uint8Array(lf + (9 << 20));
  b.set(head.subarray(0, lf));
  const f = await TrakFile.open(new BytesSource(b));
  assert.equal(f.version, 250);
  assert.ok(await f.damage(), "the record of version 251 is lost, and damage() says nothing");
});

test("a file that ends in a whole line over 8 MiB, which starts like a record's, isn't torn", { timeout: 60_000 }, async () => {
  const head = counts(60);
  const text = new TextDecoder().decode(head);
  const at = text.indexOf("==[ a.49 ") + "==[ a.49 50 2026".length;
  const tail = new TextEncoder().encode("AB\n");
  const b = new Uint8Array(at + (9 << 20) + tail.length);
  b.set(head.subarray(0, at));
  b.set(tail, b.length - tail.length);
  const f = await TrakFile.open(new BytesSource(b));
  assert.equal(f.version, 49);
  assert.ok(await f.damage(), "a file that ends in a whole line counts as torn");
});
