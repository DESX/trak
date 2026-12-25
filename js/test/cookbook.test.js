// Runs every ```js block of docs/COOKBOOK.md from the repository's root, and
// compares what it logs with the "// Output:" comment that ends it.

import assert from "node:assert/strict";
import { readFileSync, writeFileSync, mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { format } from "node:util";
import { join } from "node:path";
import { test } from "node:test";
import { fileURLToPath, pathToFileURL } from "node:url";

const root = fileURLToPath(new URL("../../", import.meta.url));
const md = readFileSync(join(root, "docs", "COOKBOOK.md"), "utf8").split("\n");

const blocks = [];
for (let i = 0, cur = null; i < md.length; i++) {
  if (!cur && md[i] === "```js") cur = { line: i + 2, lines: [] };
  else if (cur && md[i] === "```") blocks.push(cur), (cur = null);
  else if (cur) cur.lines.push(md[i]);
}

test("the cookbook has JavaScript", () => assert.ok(blocks.length >= 1));

for (const b of blocks) {
  test(`COOKBOOK.md line ${b.line}`, async () => {
    const at = b.lines.indexOf("// Output:");
    assert.ok(at >= 0, "the block ends in // Output:");
    const want = b.lines.slice(at + 1).map((l) => l.replace(/^\/\/ ?/, ""));
    // Imports name ./js/src/… from the root; point them at the files.
    const src = b.lines.join("\n").replace(/"\.\/js\/src\/([a-z]+\.js)"/g, (_, f) => JSON.stringify(pathToFileURL(join(root, "js", "src", f)).href));
    const dir = mkdtempSync(join(tmpdir(), "cookbook-"));
    const got = [];
    const log = console.log;
    const cwd = process.cwd();
    try {
      writeFileSync(join(dir, "block.mjs"), src);
      process.chdir(root);
      console.log = (...a) => got.push(format(...a));
      await import(pathToFileURL(join(dir, "block.mjs")).href);
    } finally {
      console.log = log;
      process.chdir(cwd);
      rmSync(dir, { recursive: true, force: true });
    }
    assert.deepEqual(got, want);
  });
}
