// The viewer: a pane of open files on the left, and tabs of views on the right. Every
// view has a URL: #f=FILE&v=SPEC, where SPEC is tree:PATH@version, items:LIST@n, table:LIST@n
// or log:@version. The viewer knows nothing about any schema; it reads it from the file.

import { BlobSource, ServeSource, TrakFile } from "../js/src/index.js";
import { LogView } from "./log.js";
import { SchemaView } from "./schema.js";
import { TableView } from "./table.js";
import { TreeView } from "./tree.js";
import { contextMenu, fmtBytes, fmtInt, h, store, tooltip } from "./util.js";
import { UI_VERSION } from "./version.js";

const API = "api";

class App {
  constructor() {
    this.files = (store("trak.files") ?? []).filter((p) => typeof p === "string");
    this.descs = store("trak.descs") ?? {}; // file → its description, from listings and opened files
    this.root = store("trak.root") ?? ""; // the served directory's absolute path
    this.dir = ""; // the directory the server picker last showed
    this.open = new Map(); // key → { key, name, file, tabs, active, local }
    this.current = null;
    this.requests = [];
    this.reqCount = 0;
    this.reqBytes = 0;
    this.following = false;
    this.fileList = document.getElementById("file-list");
    this.tabsEl = document.getElementById("tabs");
    this.views = document.getElementById("views");
    this.status = document.getElementById("status");
    this.debug = document.getElementById("debug");
    document.getElementById("add").addEventListener("click", (e) => {
      const r = e.currentTarget.getBoundingClientRect();
      contextMenu({ clientX: r.left, clientY: r.bottom + 4, preventDefault() {}, stopPropagation() {} }, [
        ["On the server…", () => this.pick(this.dir)],
        ["On this computer…", () => document.getElementById("pick-local").click()],
      ]);
    });
    document.getElementById("ui-version").textContent = `UI ${UI_VERSION}`;
    document.getElementById("debug-toggle").addEventListener("click", () => this.toggleDebug());
    document.getElementById("debug-clear").addEventListener("click", () => ((this.requests = []), this.drawDebug()));
    document.getElementById("follow").addEventListener("click", () => this.toggleFollow());
    document.getElementById("schema").addEventListener("click", () => this.current && this.navigate("schema:"));
    addEventListener("hashchange", () => this.route());
    this.drawFiles();
    this.route();
    this.list("").catch(() => {}); // learn the served directory's path
  }

  /** The absolute path of a served file, or of a directory under the served one. */
  full(rel) {
    return rel ? `${this.root}/${rel}` : this.root;
  }

  async list(dir) {
    const res = await fetch(`${API}/files?dir=${encodeURIComponent(dir)}`, { cache: "no-store" });
    if (!res.ok) throw new Error(`${res.status} ${res.statusText}`);
    const l = await res.json();
    if (l.root !== this.root) {
      this.root = store("trak.root", l.root);
      this.drawFiles();
    }
    for (const f of l.files) this.descs[dir ? `${dir}/${f.name}` : f.name] = f.desc;
    store("trak.descs", this.descs);
    return l;
  }

  // Files.

  drawFiles() {
    const entry = (active, name, dir, desc, onclick, close) => {
      const btn = h("button.file", { onclick }, h("span.name", {}, name), h("span.dir", {}, dir));
      tooltip(btn, () => [h("div.tip-head", {}, dir ? `${dir}/${name}` : name), desc ? h("div", {}, desc) : null]);
      return h("li", { class: active ? "active" : "" }, btn, close ? h("button.close", { title: "Remove from the list", onclick: close }, "×") : null);
    };
    const items = this.files.map((p) => {
      const slash = p.lastIndexOf("/");
      return entry(this.current?.key === p, p.slice(slash + 1), this.full(slash < 0 ? "" : p.slice(0, slash)), this.descs[p], () => this.select(p), () => this.remove(p));
    });
    for (const o of this.open.values()) {
      if (o.local) items.push(entry(this.current === o, o.name, "on this computer", o.file.schema.desc || o.file.schema.root.desc, () => this.activate(o)));
    }
    if (!items.length) items.push(h("li.empty", {}, "No files yet. Press + to open one."));
    this.fileList.replaceChildren(...items);
  }

  remove(p) {
    this.files = this.files.filter((x) => x !== p);
    store("trak.files", this.files);
    const o = this.open.get(p);
    if (o) {
      o.tabs.forEach((t) => (t.view.destroy(), t.view.el.remove()));
      this.open.delete(p);
      if (this.current === o) {
        this.current = null;
        this.tabsEl.replaceChildren();
        location.hash = "";
      }
    }
    this.drawFiles();
  }

  /** The server's file picker: folders and .trak files under the served directory. */
  async pick(dir) {
    const dlg = document.getElementById("picker");
    const list = dlg.querySelector(".picker-list");
    const where = dlg.querySelector(".picker-where");
    if (!dlg.open) dlg.showModal();
    list.replaceChildren(h("li.empty", {}, "Loading…"));
    try {
      const l = await this.list(dir);
      this.dir = dir;
      // The path, each folder from the served one down a link.
      const segs = dir ? dir.split("/") : [];
      const up = l.root.slice(0, l.root.lastIndexOf("/") + 1);
      where.replaceChildren(
        h("span.dim", {}, up),
        h("a", { href: "#", onclick: (e) => (e.preventDefault(), this.pick("")) }, l.root.slice(up.length)),
        ...segs.flatMap((sg, i) => ["/", h("a", { href: "#", onclick: (e) => (e.preventDefault(), this.pick(segs.slice(0, i + 1).join("/"))) }, sg)]),
      );
      const join = (n) => (dir ? `${dir}/${n}` : n);
      const items = [];
      if (dir) items.push(h("li", {}, h("button.dir", { onclick: () => this.pick(segs.slice(0, -1).join("/")) }, "↑ ..")));
      for (const d of l.dirs) items.push(h("li", {}, h("button.dir", { onclick: () => this.pick(join(d)) }, `▸ ${d}/`)));
      for (const f of l.files)
        items.push(
          h(
            "li",
            {},
            h(
              "button.file",
              { onclick: () => (dlg.close(), this.add(join(f.name))), title: `${l.dir}/${f.name}` },
              h("span.pick-name", {}, h("span", {}, f.name), h("span.dim", {}, `${fmtBytes(f.size)} · ${f.modified.replace("T", " ").replace("Z", "")}`)),
              f.error ? h("span.pick-desc.error", {}, f.error) : f.desc ? h("span.pick-desc", {}, f.desc) : null,
            ),
          ),
        );
      if (!l.dirs.length && !l.files.length) items.push(h("li.empty", {}, "No .trak files here."));
      list.replaceChildren(...items);
    } catch (e) {
      list.replaceChildren(h("li.empty", {}, `Can't list files: ${e.message}`));
    }
  }

  add(path) {
    if (!this.files.includes(path)) {
      this.files.push(path);
      store("trak.files", this.files);
    }
    this.select(path);
  }

  async openLocal(blob) {
    const key = `local:${blob.name}:${blob.size}`;
    let o = this.open.get(key);
    if (!o) {
      o = await this.load(key, blob.name, () => new BlobSource(blob));
      o.local = true;
    }
    this.activate(o);
  }

  select(path) {
    location.hash = `f=${encodeURIComponent(path)}`;
  }

  async load(key, name, source) {
    const t0 = performance.now();
    this.setStatus(`Opening ${name}…`);
    const file = await TrakFile.open(await source(), { log: (r) => this.logRequest(r) });
    const o = { key, name, file, tabs: [], active: null, openMs: performance.now() - t0 };
    await this.checkDamage(o);
    if (!key.startsWith("local:")) {
      this.descs[key] = file.schema.desc || file.schema.root.desc;
      store("trak.descs", this.descs);
    }
    this.open.set(key, o);
    return o;
  }

  async fileFor(path) {
    let o = this.open.get(path);
    if (!o) {
      try {
        o = await this.load(path, path.split("/").pop(), () => this.serveSource(path));
      } catch (e) {
        this.setStatus(`Can't open ${path}: ${e.message}`, true);
        throw e;
      }
      if (!this.files.includes(path)) {
        this.files.push(path);
        store("trak.files", this.files);
      }
    }
    return o;
  }

  // A trak 1.2 file is converted by the server before it can be shown: until it
  // is ready the server answers 503, and the viewer says so and asks again.
  async serveSource(path) {
    for (let wait = 1000; ; wait = Math.min(2 * wait, 10_000)) {
      try {
        return await ServeSource.open(`${API}/read`, path);
      } catch (e) {
        if (e.status === 422) throw new Error(e.message.replace(/^.*? 422 /, "")); // a 1.2 file that can't be converted
        if (e.status !== 503 || new URLSearchParams(location.hash.slice(1)).get("f") !== path) throw e;
        this.setStatus(`${path}: ${e.message.replace(/^.*?503 /, "")}`);
        await new Promise((r) => setTimeout(r, wait));
      }
    }
  }

  activate(o) {
    if (this.current && this.current !== o) this.current.tabs.forEach((t) => t.view.hide());
    this.current = o;
    this.drawFiles();
    this.drawTabs();
    this.drawStatus();
    if (!o.tabs.length) this.navigate(`tree:@${o.file.version}`, false);
    else this.showTab(o.active ?? o.tabs[0]);
  }

  // Routing.

  async route() {
    const q = new URLSearchParams(location.hash.slice(1));
    const f = q.get("f");
    if (!f) {
      if (!this.current) this.setStatus(this.files.length ? "Pick a file on the left." : "Press + to open a trak file.");
      return;
    }
    let o;
    try {
      o = await this.fileFor(f);
    } catch {
      return;
    }
    if (this.current !== o) {
      if (this.current) this.current.tabs.forEach((t) => t.view.hide());
      this.current = o;
      this.drawFiles();
      this.drawStatus();
    }
    const spec = q.get("v") ?? `tree:@${o.file.version}`;
    await this.openSpec(spec);
  }

  /** Open a view: tree:PATH@version, items:LIST@n, table:LIST@n, log:@v. */
  navigate(spec, push = true) {
    const key = this.current?.key;
    if (!key) return;
    const hash = `f=${encodeURIComponent(key)}&v=${encodeURIComponent(spec)}`;
    if (this.current.local) return this.openSpec(spec);
    if (push) location.hash = hash;
    else {
      history.replaceState(null, "", `#${hash}`);
      this.route();
    }
  }

  /** Keep the URL in step with a view's position, without adding history. */
  updateSpec(view) {
    const o = this.current;
    if (!o || o.local || o.active?.view !== view) return;
    history.replaceState(null, "", `#f=${encodeURIComponent(o.key)}&v=${encodeURIComponent(view.spec)}`);
  }

  async openSpec(spec) {
    const o = this.current;
    const m = /^(tree|items|table|log|schema):([^@]*)(?:@(-?\d+))?$/.exec(spec);
    if (!m) return this.setStatus(`Bad view ${spec}`, true);
    const [, kind, path, at] = m;
    const pos = at == null ? null : Number(at);
    const id = `${kind}:${path}`;
    let tab = o.tabs.find((t) => t.id === id);
    try {
      if (!tab) {
        const view =
          kind === "table" ? new TableView(this, o.file, path) : kind === "log" ? new LogView(this, o.file) : kind === "schema" ? new SchemaView(this, o.file) : new TreeView(this, o.file, kind, path);
        tab = { id, view };
        o.tabs.push(tab);
        await view.init(pos ?? 0);
        this.views.append(view.el);
        this.showTab(tab);
        await view.start(pos ?? (kind === "log" ? o.file.version : kind === "table" ? 0 : null));
      } else {
        this.showTab(tab);
        if (pos != null) await tab.view.setPos(pos);
      }
    } catch (e) {
      console.error(e);
      if (tab && !tab.view.el.isConnected) o.tabs.splice(o.tabs.indexOf(tab), 1);
      this.setStatus(String(e.message ?? e), true);
      this.drawTabs();
    }
  }

  showTab(tab) {
    const o = this.current;
    if (o.active && o.active !== tab) o.active.view.hide();
    o.active = tab;
    tab.view.show();
    this.drawTabs();
  }

  drawTabs() {
    const o = this.current;
    if (!o) return this.tabsEl.replaceChildren();
    this.tabsEl.replaceChildren(
      ...o.tabs.map((t, i) =>
        h(
          `div.tab${t === o.active ? ".active" : ""}`,
          { role: "tab", "aria-selected": t === o.active },
          h("button.tab-label", { onclick: () => this.navigate(t.view.spec) }, t.view.title),
          i > 0 ? h("button.tab-close", { title: "Close tab", onclick: () => this.closeTab(t) }, "×") : null,
        ),
      ),
    );
  }

  closeTab(t) {
    const o = this.current;
    const i = o.tabs.indexOf(t);
    o.tabs.splice(i, 1);
    t.view.destroy();
    t.view.el.remove();
    if (o.active === t) this.navigate(o.tabs[Math.max(0, i - 1)].view.spec, false);
    else this.drawTabs();
  }

  // Paths.

  /** What a path names in the schema: "object", "list" or "leaf", or null for nothing. */
  kindOf(path) {
    if (!path) return "object";
    const f = this.current.file.schema.field(path);
    if (!f) return null;
    return f.kind === "list" || f.kind === "object" ? f.kind : "leaf";
  }

  /** Follow a stored path: open the item it names, in its list's tree view. */
  openPath(path) {
    const segs = path.split(".");
    while (segs.length && !/^\d+$/.test(segs[segs.length - 1])) segs.pop();
    if (segs.length < 2 || this.kindOf(segs.slice(0, -1).join(".")) !== "list") return this.navigate(`tree:@${this.current.file.version}`);
    this.navigate(`items:${segs.slice(0, -1).join(".")}@${segs[segs.length - 1]}`);
  }

  listMenu(e, path) {
    contextMenu(e, [
      ["Table view", () => this.navigate(`table:${path}@0`)],
      ["Tree view", () => this.navigate(`items:${path}`)],
    ]);
  }

  /** Breadcrumbs for a path: the root, then each segment, each a link. */
  crumbs(path, kind) {
    const root = this.current.file.schema.root.name;
    const segs = path ? path.split(".") : [];
    const parts = [h("a", { href: "#", onclick: (e) => (e.preventDefault(), this.navigate(`tree:@${this.current.file.version}`)) }, root)];
    segs.forEach((s, i) => {
      const p = segs.slice(0, i + 1).join(".");
      const k = this.kindOf(p);
      parts.push(h("span.sep", {}, " › "));
      if (i === segs.length - 1) parts.push(h("b", {}, s));
      else if (k === "list") parts.push(h("a", { href: "#", onclick: (e) => (e.preventDefault(), this.navigate(`table:${p}@0`)), oncontextmenu: (e) => this.listMenu(e, p) }, s));
      else parts.push(h("a", { href: "#", onclick: (e) => (e.preventDefault(), this.navigate(`tree:${p}`)) }, s));
    });
    return h("span.crumbs", { title: kind }, parts);
  }

  // Status, follow and the request log.

  setStatus(text, error = false) {
    this.status.querySelector(".info").textContent = text;
    this.status.classList.toggle("error", error);
  }

  // Whole records after bytes that aren't one: the file is damaged, and what is
  // shown ends before the damage. Bytes after the last record that hold none are a
  // torn append, which a crash leaves, and lose nothing finished.
  async checkDamage(o) {
    const f = o.file;
    o.damage = f.blocks.size > f.size ? await f.damage() : null;
  }

  drawStatus() {
    const o = this.current;
    const notice = document.getElementById("notice");
    notice.hidden = !o?.damage;
    if (!o) return;
    const f = o.file;
    const rest = f.blocks.size - f.size;
    if (o.damage) {
      notice.textContent = `This file is damaged at byte ${fmtInt(f.size)}, so only part of it is shown: the ${fmtInt(f.version)} versions before the damage. The ${fmtBytes(rest)} after it hold more records, which can't be read.`;
      notice.title = o.damage.message;
    }
    const tail = rest <= 0 ? "" : o.damage ? ` · damaged, ${fmtBytes(rest)} not shown` : ` · ${fmtInt(rest)} bytes of torn tail ignored`;
    this.setStatus(`${f.magic} · ${fmtBytes(f.size)} · ${fmtInt(f.version)} versions · opened in ${o.openMs.toFixed(0)} ms${tail}`, !!o.damage);
  }

  logRequest(r) {
    this.reqCount++;
    this.reqBytes += r.bytes;
    this.requests.push({ n: this.reqCount, at: performance.now(), ...r });
    if (this.requests.length > 500) this.requests.splice(0, this.requests.length - 500);
    document.getElementById("debug-toggle").textContent = `${fmtInt(this.reqCount)} requests · ${fmtBytes(this.reqBytes)}`;
    if (!this.debug.hidden) this.drawDebug();
  }

  toggleDebug() {
    this.debug.hidden = !this.debug.hidden;
    if (!this.debug.hidden) this.drawDebug();
  }

  drawDebug() {
    const rows = this.requests
      .slice(-200)
      .reverse()
      .map((r) =>
        h(
          "tr",
          {},
          h("td", {}, fmtInt(r.n)),
          h("td", {}, fmtInt(r.ranges.length)),
          h("td", {}, fmtBytes(r.bytes)),
          h("td", {}, `${r.ms.toFixed(1)} ms`),
          h("td.ranges", {}, r.ranges.map(([o, n]) => `${fmtInt(o)}+${fmtInt(n)}`).join("  ")),
        ),
      );
    this.debug.querySelector("tbody").replaceChildren(...rows);
  }

  toggleFollow() {
    this.following = !this.following;
    document.getElementById("follow").classList.toggle("on", this.following);
    clearInterval(this.timer);
    if (this.following) this.timer = setInterval(() => this.poll(), 2000);
  }

  async poll() {
    const o = this.current;
    if (!o || this.polling) return;
    this.polling = true;
    try {
      const size = o.file.blocks.size;
      const changed = await o.file.refresh();
      if (o.file.blocks.size !== size) await this.checkDamage(o);
      this.drawStatus();
      if (changed) await Promise.all(o.tabs.map((t) => t.view.refresh?.()));
    } catch (e) {
      this.setStatus(String(e.message ?? e), true);
    } finally {
      this.polling = false;
    }
  }
}

const app = new App();
window.trakApp = app;

document.getElementById("picker-close").addEventListener("click", () => document.getElementById("picker").close());
document.getElementById("pick-local").addEventListener("change", (e) => {
  const f = e.target.files?.[0];
  if (f) app.openLocal(f);
  e.target.value = "";
});
