// What a reader makes of a file, as the Go test TestWriteJSCases and the conformance
// vectors write it for the Go reader, and how two such views differ.

import assert from "node:assert/strict";
import { TrakFile } from "../src/index.js";
import { dump } from "./dump.js";

export async function stateOf(f, want) {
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

export async function open(source) {
  try {
    return await TrakFile.open(source);
  } catch (e) {
    if (/Format|Schema|NotFound|Unsupported/.test(e.name)) return null;
    throw e;
  }
}

// What is compared: on a whole state, everything; on a failed open, only that.
export function compare(what, got, want) {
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
