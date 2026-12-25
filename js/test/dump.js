import { TLeaf, TList, TObject } from "../src/index.js";

/** A value as plain data, like the Go Dump. */
export async function dump(x) {
  if (x instanceof TLeaf) return x.present ? x.text() : null;
  if (x instanceof TList) return Promise.all((await x.range(0, x.length)).map(dump));
  if (x instanceof TObject) {
    const out = {};
    for (const f of x.type.fields) out[f.name] = await dump(await x.field(f.name));
    return out;
  }
  throw new Error(`can't dump ${x}`);
}
