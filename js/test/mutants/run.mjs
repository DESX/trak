// Faults planted in the JS reader, one at a time: node test/mutants/run.mjs CASES
// plants each fault of faults.json in js/src, runs test/random.mjs on the cases the Go
// test TestWriteJSCases wrote, and, for a fault that random.mjs misses, the unit tests.
// It puts every file back as it was, and prints which faults nothing caught.
import { readdirSync, readFileSync, writeFileSync } from "node:fs";
import { spawnSync } from "node:child_process";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

const js = join(dirname(fileURLToPath(import.meta.url)), "..", "..");
const cases = process.argv[2];
const faults = JSON.parse(readFileSync(join(js, "test", "mutants", "faults.json"), "utf8"));
const run = (args) => spawnSync("node", args, { cwd: js, encoding: "utf8", timeout: 600_000 });
// The unit tests that failed, by name; a test of speed alone doesn't count, since a
// fault rarely shows there and a busy machine fails it.
const failed = (r) => [...r.stdout.matchAll(/^not ok \d+ - (.*)$/gm)].map((m) => m[1]).filter((n) => !/takes one walk|bounded part/.test(n));
// The unit tests: test/*.test.js, not this folder, nor random.mjs.
const units = readdirSync(join(js, "test")).filter((n) => n.endsWith(".test.js")).map((n) => join("test", n));
const clean = failed(run(["--test", "--test-reporter=tap", ...units]));
if (clean.length) throw new Error(`with no fault, the unit tests fail: ${clean.join("; ")}`);
const only = process.argv[3] ? new Set(process.argv[3].split(",").map(Number)) : null;
let missed = 0;
for (const [i, [file, from, to, what]] of faults.entries()) {
  if (only && !only.has(i + 1)) continue;
  const path = join(js, "src", file);
  const was = readFileSync(path, "utf8");
  if (was.split(from).length !== 2) throw new Error(`fault ${i + 1} (${what}): its text isn't in ${file} once`);
  writeFileSync(path, was.replace(from, to));
  let by = "";
  try {
    if (run(["test/random.mjs", cases]).status !== 0) by = "random.mjs";
    else {
      const names = failed(run(["--test", "--test-reporter=tap", ...units]));
      if (names.length) by = `unit tests: ${names.join("; ")}`;
    }
  } finally {
    writeFileSync(path, was);
  }
  if (!by) missed++;
  console.log(`${String(i + 1).padStart(2)}  ${file}: ${what}: ${by || "MISSED"}`);
}
console.log(`${only?.size ?? faults.length} faults, ${missed} that nothing caught`);
