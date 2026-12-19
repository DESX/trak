// The tree view: one object as an expandable tree, at one position of a scrollbar.
//
//   tree:PATH@v     the object at PATH as of version v of the file. ◂ and ▸ go to
//                   the nearest version that changed something in it.
//   items:LIST@n    the object that owns LIST, as it was right after item n was
//                   appended, with item n open
//
// Fields one level down show at first; objects and lists open on click. Values that
// changed since the previous position are highlighted. Removed items are left out, as
// they are from the state at that moment.

import { Scroller } from "./scroll.js";
import { contextMenu, descOf, firstLine, fmtInt, fmtStamp, h, rendered, showText } from "./util.js";

const STEPS = 500; // how many appends between two positions to look through for changes
const PAGE = 10; // list items shown per page in the tree

export class TreeView {
  constructor(app, file, mode, path) {
    this.app = app;
    this.file = file;
    this.mode = mode; // "tree" or "items"
    this.path = path;
    this.kind = mode;
    this.pos = 0;
    this.open = new Set(); // relative paths of open objects and lists
    this.pages = new Map(); // relative list path → first item shown
    this.ids = new Map(); // relative path → identity, from the last render
    this.el = h("div.view.tree-view", { tabIndex: 0 });
    this.token = 0;
  }

  get spec() {
    return `${this.mode}:${this.path}@${this.pos}`;
  }

  get title() {
    const name = this.path || this.file.schema.root.name;
    return this.mode === "tree" ? `${name} · history` : `${name} · tree`;
  }

  async init() {
    if (this.mode === "tree") {
      const obj = await this.file.get(this.path);
      if (!obj.type) throw new Error(`${this.path} is not an object`);
      // The first version it is there. The root is there from version 0, the empty file.
      this.ofs = (await obj.created())?.version ?? 0;
      this.count = this.file.version + 1;
    } else {
      this.list = await this.file.get(this.path);
      if (!this.list.field) throw new Error(`${this.path} is not a list`);
      this.count = this.list.count;
      const dot = this.path.lastIndexOf(".");
      this.ofs = 0;
      this.owner = dot < 0 ? "" : this.path.slice(0, dot);
      this.listRel = dot < 0 ? this.path : this.path.slice(dot + 1);
      // The owner may be nested inside an item: open every level down to the list.
      this.open.add(this.listRel);
    }
    const unit = this.mode === "tree" ? "version" : "item";
    this.scroller = new Scroller({ label: unit, onChange: (p) => this.go(p + this.ofs, false), name: (p) => `${unit} ${fmtInt(p + this.ofs)}` });
    this.input = h("input.version-input", { type: "text", inputMode: "numeric", "aria-label": this.mode === "tree" ? "Version" : "Item" });
    const go = () => {
      const n = parseInt(this.input.value.replace(/[, _]/g, ""), 10);
      if (Number.isFinite(n)) this.jump(n < 0 ? this.count + n : n);
    };
    this.input.addEventListener("keydown", (e) => e.key === "Enter" && go());
    this.label = h("span.count");
    this.when = h("span.when");
    this.toolbar = h(
      "div.toolbar",
      {},
      this.app.crumbs(this.path, this.mode),
      this.label,
      this.when,
      h("span.spacer"),
      h("label.goto", {}, this.mode === "tree" ? "version " : "item ", this.input, h("button", { onclick: go }, "Go")),
      h("button", { onclick: () => this.step(-1), title: this.mode === "tree" ? "The change before" : "Previous (↑)" }, "◂"),
      h("button", { onclick: () => this.step(1), title: this.mode === "tree" ? "The next change" : "Next (↓)" }, "▸"),
      this.mode === "items" ? h("button", { onclick: () => this.app.navigate(`table:${this.path}@${this.pos}`) }, "Table view") : null,
    );
    this.body = h("div.tree");
    this.el.append(this.toolbar, h("div.tree-main", {}, h("div.tree-wrap", {}, this.body), this.scroller.el));
    this.scroller.attach(this.el);
    new ResizeObserver(() => this.scroller.draw()).observe(this.el);
  }

  /** One item on, or to the next version that changed something in the object. */
  async step(d) {
    if (this.mode === "items") return this.scroller.set(this.pos + d);
    const v = await this.file.nextChange(this.pos, d, this.path);
    if (v >= this.ofs && (v || d < 0)) await this.jump(v);
  }

  async jump(n) {
    this.scroller.set(n - this.ofs, true);
    await this.go(this.scroller.pos + this.ofs, true);
  }

  async start(pos) {
    this.scroller.setRange(this.count - this.ofs, 1);
    await this.jump(pos ?? this.count - 1);
  }

  async refresh() {
    const atEnd = this.pos === this.count - 1;
    if (this.mode === "items") this.list = await this.file.get(this.path);
    this.count = this.mode === "tree" ? this.file.version + 1 : this.list.count;
    this.scroller.setRange(this.count - this.ofs, 1);
    if (atEnd && this.pos !== this.count - 1) await this.jump(this.count - 1);
  }

  /** The object to show at position p, and the append that made that moment. */
  async target(p) {
    if (this.mode === "tree") return { obj: await this.file.get(this.path, p), made: p ? await this.file.append(p) : null };
    const it = await this.list.item(p);
    const made = it.record ?? (await it.created());
    return { obj: await this.file.get(this.owner, made.version), made, item: p };
  }

  /** The paths that changed between two versions, and every path above them, or null if they are far apart. */
  async changed(from, to) {
    if (from == null || Math.abs(to - from) > STEPS) return null;
    const out = new Set();
    for (const a of await this.file.changes(Math.min(from, to), Math.max(from, to))) {
      for (let p = a.path; p; p = p.slice(0, Math.max(0, p.lastIndexOf(".")))) out.add(p);
    }
    return out;
  }

  async go(p, fromJump) {
    const t0 = performance.now();
    if (this.count === 0) return this.body.replaceChildren(h("div.line.dim", {}, "No items yet."));
    this.pos = p;
    const token = ++this.token;
    if (this.mode === "items") this.open.add(`${this.listRel}.${p}`);
    const { obj, made, item } = await this.target(p);
    const version = made?.version ?? 0;
    const changed = await this.changed(this.shownVersion, version);
    if (token !== this.token) return;
    const ids = new Map();
    const lines = await this.lines(obj, "", 0, ids, item, p !== this.shown);
    if (token !== this.token) return;
    // Highlight changes only when the position moved, not when a line was opened.
    const first = this.ids.size === 0 || p === this.shown;
    this.shown = p;
    this.shownVersion = version;
    const base = obj.path ? `${obj.path}.` : "";
    for (const l of lines) {
      if (first || l.rel.endsWith("#nav")) continue;
      if (!this.ids.has(l.rel)) l.depth > 0 && l.el.classList.add("added");
      else if (this.ids.get(l.rel) !== l.id || changed?.has(base + l.rel)) l.el.classList.add("changed");
    }
    this.ids = ids;
    const about = this.mode === "tree" && this.path === "" ? this.file.schema.desc || this.file.schema.root.desc : "";
    this.body.replaceChildren(...(about ? [h("div.file-desc", {}, about)] : []), ...lines.map((l) => l.el));
    this.input.value = String(p);
    this.label.textContent = this.mode === "tree" ? `version ${fmtInt(p)} of ${fmtInt(this.count - 1)}` : `item ${fmtInt(p)} of ${fmtInt(this.count)}`;
    if (!made) this.when.replaceChildren("the empty file");
    else {
      this.when.replaceChildren(
        h("a", { href: "#", title: "Show this append in the log", onclick: (e) => (e.preventDefault(), this.app.navigate(`log:@${made.version}`)) }, `v${fmtInt(made.version)}`),
        ` · ${fmtStamp(made.stamp)} · ${made.op === "added" ? "" : `${made.op} `}${made.path}`,
        obj.removed ? h("span.op", {}, "removed") : "",
      );
    }
    rendered(fromJump ? "tree-jump" : "tree-step", t0);
    this.app.updateSpec(this);
    // Read ahead one position each way, so the next step is already cached.
    for (const q of [p + 1, p - 1]) {
      if (q < this.ofs || q >= this.count) continue;
      this.target(q)
        .then(({ obj, item }) => this.lines(obj, "", 0, new Map(), item))
        .catch(() => {});
    }
  }

  /** Lines for every field of obj, opening what's open. */
  async lines(obj, prefix, depth, ids, focusItem, moved) {
    const out = [];
    const fields = obj.type.fields;
    const parts = await Promise.all(
      fields.map(async (f) => {
        const rel = prefix + f.name;
        if (f.kind === "list") return this.listLines(await obj.list(f.name), rel, depth, ids, focusItem, moved);
        if (f.kind === "object") {
          const sub = obj.nested(f);
          const open = this.open.has(rel);
          ids.set(rel, "");
          const line = this.line(depth, rel, "", [h("span.twisty", {}, open ? "▾" : "▸"), h("span.key", {}, f.name), h("span.dim", {}, open ? "" : " {…}")], f, {
            toggle: rel,
            menu: (e) => this.objectMenu(e, sub),
          });
          if (!open) return [line];
          return [line, ...(await this.lines(sub, rel + ".", depth + 1, ids, focusItem, moved))];
        }
        const leaf = await obj.field(f.name);
        return [await this.leafLine(leaf, f, rel, depth, ids, f.name)];
      }),
    );
    for (const p of parts) out.push(...p);
    return out;
  }

  async leafLine(leaf, f, rel, depth, ids, name) {
    const id = leaf.isDefault ? `=${leaf.dflt}` : leaf.present ? leaf.off : "absent";
    ids.set(rel, id);
    const key = h("span.key", {}, name);
    if (!leaf.present) return this.line(depth, rel, id, [key, h("span.dim", {}, ": —")], f);
    const text = await leaf.text(400);
    let value;
    if (f.kind === "path") value = h("a.path", { href: "#", onclick: (e) => (e.preventDefault(), this.app.openPath(text)) }, text);
    else if (f.kind === "enum") value = h("span.enum", { "data-v": text }, text);
    else {
      const [line, cut] = firstLine(text, 200);
      value = h(`span.v${f.kind === "num" ? ".num" : ""}`, {}, line || "(empty)");
      if (cut || leaf.len > 400) {
        value = h("span.expand", { title: "Click to read it all", onclick: () => showText(`${leaf.path} (${fmtInt(leaf.len)} bytes)`, () => leaf.text(4 << 20)) }, value, h("span.more", {}, ` ▸ ${fmtInt(leaf.len)} bytes`));
      }
    }
    if (leaf.isDefault) return this.line(depth, rel, id, [key, ": ", value, h("span.default", { title: "Nothing was written: this is the schema's default" }, "default")], f);
    const v = leaf.record.version;
    const src = h("a.src", { href: "#", title: `Written by version ${fmtInt(v)}`, onclick: (e) => (e.preventDefault(), this.app.navigate(`log:@${v}`)) }, `v${fmtInt(v)}`);
    return this.line(depth, rel, id, [key, ": ", value, src], f);
  }

  async listLines(list, rel, depth, ids, focusItem, moved) {
    const id = `${list.count}:${list.removed.length}`;
    ids.set(rel, id);
    const open = this.open.has(rel);
    // A list of values, such as a setting, shows its latest value: its current one.
    let latest = null;
    const cur = !open && list.field.item.kind !== "object" ? await list.current() : null;
    if (cur?.present) {
      const text = await cur.text(200);
      const k = list.field.item.kind;
      latest = [": ", k === "enum" ? h("span.enum", { "data-v": text }, text) : h(`span.v${k === "num" ? ".num" : ""}`, {}, firstLine(text, 120)[0] || "(empty)")];
    }
    let count = latest ? ` ${list.length === 1 ? "1 value" : `${fmtInt(list.length)} values`}` : ` [${fmtInt(list.length)}]`;
    if (cur?.isDefault) count = " default";
    if (list.removed.length) count += ` ${fmtInt(list.removed.length)} removed`;
    const head = this.line(
      depth,
      rel,
      id,
      [h("span.twisty", {}, open ? "▾" : "▸"), h("span.key", {}, list.field.name), ...(latest ?? []), h("span.dim.history", { title: "Every value, newest last" }, count)],
      list.field,
      { toggle: rel, menu: (e) => this.app.listMenu(e, list.path) },
    );
    if (!open || list.length === 0) return [head];
    // Rows leave out removed items; the item in focus is there, since it was just added.
    const n = list.length;
    const focusList = this.mode === "items" && rel === this.listRel;
    if (focusList && moved) this.pages.set(rel, focusItem - list.before(focusItem) - Math.floor(PAGE / 2));
    let first = this.pages.get(rel) ?? n - PAGE;
    first = Math.max(0, Math.min(first, n - PAGE));
    const items = await list.range(first, first + PAGE);
    const out = [head];
    const nav = (label, to, title) => h("button.page", { title, onclick: () => (this.pages.set(rel, to), this.go(this.pos, true)) }, label);
    out.push(
      this.line(depth + 1, `${rel}#nav`, undefined, [
        h("span.dim", {}, `items ${fmtInt(first + 1)}–${fmtInt(first + items.length)} of ${fmtInt(n)} `),
        first > 0 ? nav("◂ earlier", Math.max(0, first - PAGE), "Earlier items") : null,
        first + PAGE < n ? nav("later ▸", first + PAGE, "Later items") : null,
        first + PAGE < n ? nav("latest", n - PAGE, "The latest items") : null,
      ]),
    );
    const parts = await Promise.all(
      items.map(async (it, i) => {
        const m = list.number(first + i);
        const irel = `${rel}.${m}`;
        const focus = focusList && m === focusItem;
        if (!it.type) {
          const l = await this.leafLine(it, list.field.item, irel, depth + 1, ids, String(m));
          if (focus) l.el.classList.add("focus");
          return [l];
        }
        const open = this.open.has(irel);
        ids.set(irel, "");
        const line = this.line(depth + 1, irel, "", [h("span.twisty", {}, open ? "▾" : "▸"), h("span.key", {}, String(m)), h("span.dim", {}, open ? "" : ` ${await this.preview(it)}`)], null, {
          toggle: irel,
          menu: (e) => this.objectMenu(e, it),
        });
        if (focus) line.el.classList.add("focus");
        if (!open) return [line];
        return [line, ...(await this.lines(it, irel + ".", depth + 2, ids, focusItem, moved))];
      }),
    );
    for (const p of parts) out.push(...p);
    return out;
  }

  /** A one-line preview of an item: its first few short leaves. */
  async preview(obj) {
    const leaves = (await obj.leaves()).filter((l) => l.present && !l.isDefault && l.field.kind !== "text").slice(0, 3);
    const texts = await Promise.all(leaves.map((l) => l.text(40)));
    return leaves.map((l, i) => `${l.path.slice(obj.path.length + 1)}: ${firstLine(texts[i], 30)[0]}`).join(" · ");
  }

  line(depth, rel, id, content, field, { toggle, menu } = {}) {
    const desc = descOf(field);
    const el = h("div.line", { style: { paddingLeft: `${12 + depth * 18}px` } }, content, desc ? h("span.desc", {}, `# ${desc}`) : null);
    if (toggle) {
      el.classList.add("openable");
      el.addEventListener("click", (e) => {
        if (e.target.closest("a, .expand")) return;
        this.open.has(toggle) ? this.open.delete(toggle) : this.open.add(toggle);
        this.go(this.pos, true);
      });
    }
    if (menu) el.addEventListener("contextmenu", menu);
    return { el, rel, id, depth };
  }

  objectMenu(e, obj) {
    contextMenu(e, [
      ["History", () => this.app.navigate(`tree:${obj.path}`)],
      obj.item.end ? ["Show in log", async () => this.app.navigate(`log:@${(await obj.created()).version}`)] : null,
    ]);
  }

  show() {
    this.el.hidden = false;
    this.scroller.draw();
    this.el.focus({ preventScroll: true });
  }

  hide() {
    this.el.hidden = true;
  }

  async setPos(p) {
    if (p !== this.pos) await this.jump(p);
  }

  destroy() {}
}
