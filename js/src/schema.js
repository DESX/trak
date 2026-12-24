// The schema language (SPEC §2, §3). A port of go/schema.go.

import { SchemaError } from "./errors.js";

export const Kind = Object.freeze({ str: "str", text: "text", num: "num", enum: "enum", path: "path", object: "object", list: "list" });

const BUILTIN = new Set(["str", "text", "num", "bool", "enum", "path", "list", "opt", "object", "root"]);
const LEAVES = new Set(["str", "text", "num", "path"]);
const NUM = /^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?$/;
const isNameStart = (c) => c === "_" || (c >= "A" && c <= "Z") || (c >= "a" && c <= "z");
const isNameChar = (c) => isNameStart(c) || (c >= "0" && c <= "9");

export function isName(s) {
  if (!s || !isNameStart(s[0])) return false;
  for (let i = 1; i < s.length; i++) if (!isNameChar(s[i])) return false;
  return true;
}

/**
 * A field. `type` is the object type for objects, and the item's for lists of objects;
 * `item` is a list's item, named like the list; `hasDefault` and `default` are a leaf's,
 * or a list of leaves'.
 */
export class Field {
  constructor(name, desc = "") {
    this.name = name;
    this.desc = desc;
    this.kind = null;
    this.optional = false;
    this.words = [];
    /** bool: an enum of false and true. */
    this.bool = false;
    this.type = null;
    this.item = null;
    this.hasDefault = false;
    this.default = "";
  }
  get isLeaf() {
    return this.kind !== Kind.object && this.kind !== Kind.list;
  }
  /** The type as written in a schema: "list(num)". */
  get typeString() {
    let s = this.kind;
    if (s === Kind.list) return `list(${this.item.typeString})`;
    if (this.bool) s = "bool";
    else if (s === Kind.enum) s = `enum(${this.words.join(", ")})`;
    else if (s === Kind.object) s = this.type?.name || "{ … }";
    return this.optional ? `opt(${s})` : s;
  }
}

/** An object type. Inline objects have an empty name. */
export class Type {
  constructor(name = "", desc = "") {
    this.name = name;
    this.desc = desc;
    this.fields = [];
    /** Every list an object holds, nested objects' included: { rel, field }. A list's place is its slot in the index. */
    this.lists = [];
  }
  field(name) {
    return this.fields.find((f) => f.name === name) ?? null;
  }
  slot(rel) {
    return this.lists.findIndex((l) => l.rel === rel);
  }
}

export class Schema {
  constructor(text) {
    this.text = text;
    /** The file's description: a comment block at the start, then a blank line. */
    this.desc = "";
    this.root = null;
    this.types = new Map();
    this.order = [];
  }

  /** The field a path names, or null. Item numbers and * both stand for an item. */
  field(path) {
    let f = null;
    let type = this.root;
    for (const seg of path ? path.split(".") : []) {
      if (f?.kind === Kind.list) {
        if (!/^(\*|-?\d+)$/.test(seg)) return null;
        f = f.item;
      } else f = type?.field(seg) ?? null;
      if (!f) return null;
      type = f.kind === Kind.object ? f.type : null;
    }
    return f;
  }

  /** Check that this schema can follow `old` in a file, and give old's lists the same slots. */
  extend(old) {
    if (this.root.name !== old.root.name) throw new SchemaError(`the root is ${old.root.name} in the file, not ${this.root.name}`);
    extendType(this.root, old.root, this.root.name, new Map());
  }
}

function extendType(type, old, path, seen) {
  if (seen.get(type)?.has(old)) return;
  seen.set(type, (seen.get(type) ?? new Set()).add(old));
  for (const of of old.fields) {
    const f = type.field(of.name);
    if (!f) throw new SchemaError(`${path}.${of.name} is in the file's schema and can't be dropped`);
    extendField(f, of, `${path}.${f.name}`, seen);
  }
  for (const f of type.fields) {
    if (!old.field(f.name) && !canBeAbsent(f)) throw new SchemaError(`${path}.${f.name} is new: old items have no value for it, so it needs opt or a default`);
  }
  type.lists = [...old.lists.map((l) => type.lists[type.slot(l.rel)]), ...type.lists.filter((l) => old.slot(l.rel) < 0)];
}

function extendField(f, old, path, seen) {
  const text = (k) => k === Kind.str || k === Kind.text;
  if (
    (f.kind !== old.kind && !(text(f.kind) && text(old.kind))) ||
    (old.optional && !f.optional && !f.hasDefault) ||
    old.words.some((w) => !f.words.includes(w)) ||
    (f.kind === Kind.object && f.type.name !== old.type.name)
  ) {
    throw new SchemaError(`${path} is ${old.typeString} in the file's schema and can't become ${f.typeString}`);
  }
  if (f.kind === Kind.list) extendField(f.item, old.item, path, seen);
  else if (f.kind === Kind.object) extendType(f.type, old.type, path, seen);
}

const canBeAbsent = (f) => f.optional || f.hasDefault || f.kind === Kind.list || (f.kind === Kind.object && f.type.fields.every(canBeAbsent));

function lex(src) {
  const toks = [];
  let line = 1;
  let col = 1;
  let lineStart = true;
  let i = 0;
  while (i < src.length) {
    const c = src[i];
    const t = { kind: "", text: "", line, col, lineStart };
    if (c === "\n") {
      i++;
      line++;
      col = 1;
      lineStart = true;
      continue;
    }
    if (c === " " || c === "\t" || c === "\r") {
      i++;
      col++;
      continue;
    }
    if (c === "#") {
      let end = src.indexOf("\n", i);
      if (end < 0) end = src.length;
      t.kind = "c";
      t.text = src.slice(i + 1, end).trim();
      col += end - i;
      i = end;
    } else if (isNameStart(c)) {
      let j = i + 1;
      while (j < src.length && isNameChar(src[j])) j++;
      t.kind = "n";
      t.text = src.slice(i, j);
      col += j - i;
      i = j;
    } else if (c === "-" || (c >= "0" && c <= "9")) {
      let j = i + 1;
      while (j < src.length && (isNameChar(src[j]) || ".+-".includes(src[j]))) j++;
      t.kind = "d";
      t.text = src.slice(i, j);
      col += j - i;
      i = j;
    } else if (c === '"') {
      t.kind = "s";
      i++;
      col++;
      for (;;) {
        if (i >= src.length) throw new SchemaError("a string has no closing quote", t.line, t.col);
        let x = src[i++];
        col++;
        if (x === '"') break;
        if (x === "\n") {
          line++;
          col = 1;
        } else if (x === "\\") {
          const e = src[i++];
          col++;
          x = { '"': '"', "\\": "\\", n: "\n", t: "\t" }[e];
          if (e === undefined) throw new SchemaError("a string has no closing quote", t.line, t.col);
          if (x === undefined) throw new SchemaError(`unknown escape \\${e}`, line, col - 1);
        }
        t.text += x;
      }
    } else if ("{}(),:=".includes(c)) {
      t.kind = "p";
      t.text = c;
      i++;
      col++;
    } else {
      throw new SchemaError(`unexpected character ${JSON.stringify(c)}`, line, col);
    }
    toks.push(t);
    lineStart = false;
  }
  toks.push({ kind: "e", text: "end of schema", line, col, lineStart: true });
  return toks;
}

/** Parse schema text. Throws SchemaError. */
export function parseSchema(text) {
  const toks = lex(text);
  let p = 0;
  const peek = () => toks[p];
  const next = () => (toks[p].kind === "e" ? toks[p] : toks[p++]);
  const err = (t, msg) => new SchemaError(msg, t.line, t.col);
  const comments = () => {
    const parts = [];
    while (peek().kind === "c") {
      const t = next();
      if (t.text) parts.push(t.text);
    }
    return parts.join(" ");
  };
  const trailing = () => {
    const t = peek();
    if (t.kind === "c" && !t.lineStart) {
      next();
      return t.text;
    }
    return "";
  };
  const expect = (s) => {
    const t = next();
    if (t.text !== s || t.kind !== "p") throw err(t, `expected "${s}", found "${t.text}"`);
    return t;
  };
  const name = (what) => {
    const t = next();
    if (t.kind !== "n") throw err(t, `expected ${what}, found "${t.text}"`);
    return t;
  };
  const s = new Schema(text);
  const refs = [];
  // Comment lines at the start describe the file if a blank line follows them.
  let j = 0;
  while (toks[j].kind === "c" && (j === 0 || toks[j].line === toks[j - 1].line + 1)) j++;
  if (j > 0 && toks[j].line > toks[j - 1].line + 1) {
    s.desc = toks.slice(0, j).map((t) => t.text).filter(Boolean).join(" ");
    p = j;
  }

  const isP = (t, c) => t.kind === "p" && t.text === c;

  // `outer` is the wrapper the type sits in, "list" or "opt".
  function typeExpr(f, outer) {
    const t = next();
    if (isP(t, "{")) {
      const inline = new Type();
      const c = trailing();
      if (c && !f.desc) f.desc = c;
      fields(inline);
      f.kind = Kind.object;
      f.type = inline;
    } else if (t.kind === "n" && (t.text === "list" || t.text === "opt")) {
      if (outer) throw err(t, `${outer} can't hold ${t.text} directly`);
      expect("(");
      let inner = f;
      if (t.text === "list") {
        inner = new Field(f.name);
        f.kind = Kind.list;
        f.item = inner;
      } else f.optional = true;
      typeExpr(inner, t.text);
      expect(")");
    } else if (t.kind === "n" && LEAVES.has(t.text)) {
      f.kind = t.text;
    } else if (t.kind === "n" && t.text === "bool") {
      f.kind = Kind.enum;
      f.words = ["false", "true"];
      f.bool = true;
    } else if (t.kind === "n" && t.text === "enum") {
      expect("(");
      for (;;) {
        const w = name("an enum word");
        if (f.words.includes(w.text)) throw err(w, `enum word ${w.text} is repeated`);
        f.words.push(w.text);
        const sep = next();
        if (isP(sep, ")")) break;
        if (!isP(sep, ",")) throw err(sep, `expected , or ), found "${sep.text}"`);
        if (isP(peek(), ")")) {
          next();
          break;
        }
      }
      f.kind = Kind.enum;
    } else if (t.kind === "n" && !BUILTIN.has(t.text)) {
      f.kind = Kind.object;
      refs.push({ f, tok: t });
    } else {
      throw err(t, `expected a type, found "${t.text}"`);
    }
  }

  function defaultValue(f) {
    const t = next();
    const leaf = f.kind === Kind.list ? f.item : f;
    const kind = { str: "s", text: "s", num: "d", enum: "n" }[leaf.kind];
    if (!kind) throw err(t, `${leaf.kind} can't have a default`);
    if (f.optional) throw err(t, `${f.name} can't be both opt and have a default`);
    if (t.kind !== kind || (leaf.kind === Kind.num && !NUM.test(t.text)) || (leaf.kind === Kind.enum && !leaf.words.includes(t.text))) {
      throw err(t, `${JSON.stringify(t.text)} is not a default for ${leaf.typeString}`);
    }
    f.hasDefault = true;
    f.default = t.text;
  }

  function fields(typ) {
    for (;;) {
      const desc = comments();
      if (peek().kind === "p" && peek().text === "}") {
        next();
        return;
      }
      const nt = name("a field name or }");
      if (typ.field(nt.text)) throw err(nt, `field ${nt.text} is defined twice`);
      expect(":");
      const f = new Field(nt.text, desc);
      typ.fields.push(f);
      typeExpr(f, "");
      if (isP(peek(), "=")) {
        next();
        defaultValue(f);
      }
      const t = peek();
      if (t.kind === "p" && t.text === ",") next();
      else if (!(t.kind === "p" && t.text === "}") && t.kind !== "c") throw err(t, `expected , or }, found "${t.text}"`);
      const c = trailing();
      if (c && !f.desc) f.desc = c;
    }
  }

  for (;;) {
    const desc = comments();
    const t = next();
    if (t.kind === "e") break;
    if (t.kind !== "n" || (t.text !== "object" && t.text !== "root")) throw err(t, `expected object or root, found "${t.text}"`);
    const nt = name("a type name");
    if (s.types.has(nt.text) || BUILTIN.has(nt.text)) throw err(nt, `type ${nt.text} is already defined`);
    const typ = new Type(nt.text, desc);
    if (t.text === "root") {
      if (s.root) throw err(t, "a schema has exactly one root");
      s.root = typ;
    }
    s.types.set(nt.text, typ);
    s.order.push(typ);
    expect("{");
    if (!typ.desc) typ.desc = trailing();
    fields(typ);
  }
  if (!s.root) throw new SchemaError("the schema has no root");
  for (const r of refs) {
    const typ = s.types.get(r.tok.text);
    if (!typ) throw err(r.tok, `unknown type ${r.tok.text}`);
    if (typ === s.root) throw err(r.tok, `the root type ${r.tok.text} can't be used as a field`);
    r.f.type = typ;
  }
  const link = (typ) => {
    for (const f of typ.fields) {
      if (f.kind === Kind.list && f.item.kind === Kind.object) f.type = f.item.type;
      if (f.type && !f.type.name) link(f.type);
    }
  };
  s.order.forEach(link);
  const cycles = (typ, stack) => {
    if (stack.includes(typ)) throw new SchemaError(`type ${typ.name} contains itself`);
    for (const f of typ.fields) if (f.type) cycles(f.type, [...stack, typ]);
  };
  s.order.forEach((typ) => cycles(typ, []));
  const done = new Set();
  const derive = (typ) => {
    if (done.has(typ)) return;
    done.add(typ);
    for (const f of typ.fields) {
      if (f.type) derive(f.type);
      if (f.kind === Kind.list) typ.lists.push({ rel: f.name, field: f });
      else if (f.kind === Kind.object) {
        if (f.optional && f.type.lists.length) throw new SchemaError(`${f.name}: an opt object can't contain lists`);
        for (const l of f.type.lists) typ.lists.push({ rel: `${f.name}.${l.rel}`, field: l.field });
      }
    }
  };
  s.order.forEach(derive);
  const plain = (typ, prefix) => {
    for (const f of typ.fields) {
      const p = f.isLeaf ? prefix + f.name : f.kind === Kind.object ? plain(f.type, `${prefix}${f.name}.`) : "";
      if (p) return p;
    }
    return "";
  };
  const leaf = plain(s.root, "");
  if (leaf) throw new SchemaError(`the root holds only lists, and ${leaf} is a plain value: write ${leaf}: list(…)`);
  return s;
}
