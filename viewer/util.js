// Small DOM helpers shared by the views.

/** Create an element: h("div.a.b", {title: "x", onclick}, child, …). */
export function h(spec, attrs = {}, ...children) {
  const [tag, ...classes] = spec.split(".");
  const el = document.createElement(tag || "div");
  if (classes.length) el.className = classes.join(" ");
  for (const [k, v] of Object.entries(attrs ?? {})) {
    if (v == null || v === false) continue;
    if (k.startsWith("on")) el.addEventListener(k.slice(2), v);
    else if (k === "style" && typeof v === "object") Object.assign(el.style, v);
    else if (k in el && k !== "list") el[k] = v;
    else el.setAttribute(k, v === true ? "" : v);
  }
  for (const c of children.flat()) if (c != null && c !== false) el.append(c instanceof Node ? c : String(c));
  return el;
}

export const fmtInt = (n) => n.toLocaleString("en-US");

export function fmtBytes(n) {
  if (n < 1000) return `${n} B`;
  const u = ["KB", "MB", "GB", "TB"];
  let i = -1;
  do {
    n /= 1000;
    i++;
  } while (n >= 1000 && i < u.length - 1);
  return `${n.toFixed(n < 10 ? 1 : 0)} ${u[i]}`;
}

/**
 * A box to go to a row, version or item: "label [   ] Go". Enter or Go hands the number
 * typed, commas, spaces and underscores left out, to onGo. The row box is .row-input,
 * the others .version-input. Returns { el, input }.
 */
export function gotoInput(label, onGo) {
  const input = h(`input.${label === "row" ? "row-input" : "version-input"}`, { type: "text", inputMode: "numeric", "aria-label": `Go to ${label}` });
  const go = () => {
    const n = parseInt(input.value.replace(/[, _]/g, ""), 10);
    if (Number.isFinite(n)) onGo(n);
  };
  input.addEventListener("keydown", (e) => e.key === "Enter" && go());
  return { el: h("label.goto", {}, `${label} `, input, h("button", { onclick: go }, "Go")), input };
}

/** "20261113T090000.000Z" → "2026-11-13 09:00:00.000". */
export const fmtStamp = (s) => `${s.slice(0, 4)}-${s.slice(4, 6)}-${s.slice(6, 8)} ${s.slice(9, 11)}:${s.slice(11, 13)}:${s.slice(13, 19)}`;

/** The first line of s, cut to max characters, and whether anything was left out. */
export function firstLine(s, max = 160) {
  let i = s.indexOf("\n");
  let cut = i >= 0;
  let line = cut ? s.slice(0, i) : s;
  if (line.length > max) {
    line = line.slice(0, max);
    cut = true;
  }
  return [line, cut];
}

/** Replace a list path's item numbers with *: sessions.12.turns → sessions.*.turns. */
export const pattern = (path) => path.replace(/(^|\.)\d+(?=\.|$)/g, "$1*");

export function store(key, value) {
  try {
    if (value === undefined) return JSON.parse(localStorage.getItem(key) ?? "null");
    localStorage.setItem(key, JSON.stringify(value));
  } catch {
    return null;
  }
  return value;
}

let menuEl = null;

/** Show a context menu of [label, fn] items at the mouse. */
export function contextMenu(ev, items) {
  ev.preventDefault();
  ev.stopPropagation();
  closeMenu();
  menuEl = h(
    "div.menu",
    { role: "menu", style: { left: `${ev.clientX}px`, top: `${ev.clientY}px` } },
    items.filter(Boolean).map(([label, fn]) =>
      h("button", { role: "menuitem", onclick: () => (closeMenu(), fn()) }, label),
    ),
  );
  document.body.append(menuEl);
  const r = menuEl.getBoundingClientRect();
  if (r.right > innerWidth) menuEl.style.left = `${innerWidth - r.width - 4}px`;
  if (r.bottom > innerHeight) menuEl.style.top = `${innerHeight - r.height - 4}px`;
  menuEl.querySelector("button")?.focus();
}

export function closeMenu() {
  menuEl?.remove();
  menuEl = null;
}
addEventListener("mousedown", (e) => menuEl && !menuEl.contains(e.target) && closeMenu());
addEventListener("keydown", (e) => e.key === "Escape" && closeMenu());
addEventListener("blur", closeMenu);

/** Show text in a dialog. `load` resolves to the full text. */
export function showText(title, load) {
  const body = h("pre.detail-body", {}, "Loading…");
  const dlg = h("dialog.detail", {}, h("header", {}, h("span", {}, title), h("button", { onclick: () => dlg.close(), title: "Close" }, "×")), body);
  dlg.addEventListener("close", () => dlg.remove());
  document.body.append(dlg);
  dlg.showModal();
  Promise.resolve(load()).then(
    (t) => (body.textContent = t),
    (e) => (body.textContent = String(e)),
  );
}

/** Tell tests and the debug panel that a view finished drawing. */
export function rendered(view, start) {
  const ms = performance.now() - start;
  document.dispatchEvent(new CustomEvent("trak:rendered", { detail: { view, ms } }));
  return ms;
}

let measureCtx = null;

/** The width in pixels of text in a CSS font, such as "12px monospace". */
export function textWidth(text, font) {
  measureCtx ??= document.createElement("canvas").getContext("2d");
  measureCtx.font = font;
  return measureCtx.measureText(text).width;
}

/** A font from the page's theme: font("--mono", 12) → "12px ui-monospace, …". */
export function font(family, size, weight = 400) {
  return `${weight} ${size}px ${getComputedStyle(document.documentElement).getPropertyValue(family).trim()}`;
}

/** How a field's type is written in the schema: num, enum(a, b), list(turn), … */
export const typeName = (f) => f?.typeString ?? "";

/** A field's default as the schema writes it, or "". */
export const defaultOf = (f) => (!f?.hasDefault ? "" : ["str", "text"].includes((f.item ?? f).kind) ? JSON.stringify(firstLine(f.default, 60)[0]) : f.default);

/** A field's description, or its type's. */
export const descOf = (f) => f?.desc || f?.type?.desc || f?.item?.type?.desc || "";

let tipEl = null;
let tipTimer = 0;
let tipHidden = 0; // when a tooltip last closed: moving to the next one shows it at once

/** Show a tooltip under el when the pointer rests on it. `content()` returns nodes or text. */
export function tooltip(el, content) {
  el.addEventListener("pointerenter", (e) => {
    if (e.buttons) return;
    clearTimeout(tipTimer);
    tipTimer = setTimeout(() => showTip(el, content()), performance.now() - tipHidden < 400 ? 0 : 300);
  });
  el.addEventListener("pointerleave", hideTip);
  el.addEventListener("pointerdown", hideTip);
}

function showTip(el, content) {
  if (!el.isConnected || content == null || content === "") return;
  tipEl?.remove();
  tipEl = h("div.tip", { role: "tooltip" }, content);
  document.body.append(tipEl);
  const r = el.getBoundingClientRect();
  const t = tipEl.getBoundingClientRect();
  tipEl.style.left = `${Math.max(4, Math.min(r.left, innerWidth - t.width - 4))}px`;
  tipEl.style.top = `${r.bottom + t.height + 6 > innerHeight ? r.top - t.height - 6 : r.bottom + 6}px`;
}

export function hideTip() {
  clearTimeout(tipTimer);
  if (tipEl) tipHidden = performance.now();
  tipEl?.remove();
  tipEl = null;
}
