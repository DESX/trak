// The JS reader against the conformance vectors written by the Go tests.

import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";
import { BytesSource, TrakFile } from "../src/index.js";
import { dump } from "./dump.js";
import { compare, open as openState, stateOf } from "./state.js";

const dir = fileURLToPath(new URL("../../conformance", import.meta.url));

const open = (path, opts) => TrakFile.open(new BytesSource(readFileSync(path)), opts);

for (const name of readdirSync(join(dir, "valid")).filter((n) => n.endsWith(".trak"))) {
  test(`valid/${name}`, async () => {
    const want = JSON.parse(readFileSync(join(dir, "valid", name.replace(/\.trak$/, ".json")), "utf8"));
    for (const blockSize of [1 << 14, 64]) {
      const f = await open(join(dir, "valid", name), { blockSize });
      assert.equal(f.version, want.version);
      assert.equal(f.size, want.size);
      for (const [v, tree] of Object.entries(want.dumps)) assert.deepEqual(await dump(await f.root(Number(v))), tree, `version ${v}, blocks of ${blockSize}`);
      for (const v of Object.keys(want.dumps)) {
        const gone = [];
        const root = await f.root(Number(v));
        for (const { rel } of root.type.lists) for (const m of (await root.get(rel)).removed) gone.push(`${rel}.${m}`);
        assert.deepEqual(gone, want.removed[v] ?? [], `removed at version ${v}`);
      }
    }
  });
}

for (const name of readdirSync(join(dir, "invalid")).filter((n) => n.endsWith(".trak"))) {
  const reason = readFileSync(join(dir, "invalid", name.replace(/\.trak$/, ".txt")), "utf8").trim();
  if (!reason.startsWith("open: ")) continue; // the rest need a full check, which is Go's
  test(`invalid/${name}`, async () => {
    await assert.rejects(open(join(dir, "invalid", name)), (e) => e.message.toLowerCase().includes(reason.slice(6)));
  });
}

// Every invalid vector, read as the Go reader reads it: refused, or shown up to what
// is wrong, with the same versions failing.
for (const name of readdirSync(join(dir, "invalid")).filter((n) => n.endsWith(".json"))) {
  test(`invalid/${name.replace(/\.json$/, ".trak")}, read as Go reads it`, async () => {
    const want = JSON.parse(readFileSync(join(dir, "invalid", name), "utf8"));
    const f = await openState(new BytesSource(readFileSync(join(dir, "invalid", name.replace(/\.json$/, ".trak")))));
    assert.deepEqual(compare("", f ? await stateOf(f, want) : { error: true }, want), []);
  });
}
