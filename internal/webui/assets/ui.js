// DOM, formatting and feedback helpers shared by every view.
// Listing text comes from strangers, so nothing here ever parses HTML.

export const $ = (id) => document.getElementById(id);

const SVG_NS = "http://www.w3.org/2000/svg";

function append(el, kids) {
  for (const kid of kids.flat(Infinity)) {
    if (kid != null && kid !== false) el.append(kid);
  }
  return el;
}

/** Build an element: h("button", { class: "btn", onclick: fn }, "Save"). */
export function h(tag, props, ...kids) {
  const el = document.createElement(tag);
  let value;
  for (const [key, val] of Object.entries(props || {})) {
    if (val == null || val === false) continue;
    if (key === "class") el.className = val;
    else if (key === "value") value = val;
    else if (key === "data") Object.assign(el.dataset, val);
    else if (key === "vars") for (const [name, v] of Object.entries(val)) el.style.setProperty(`--${name}`, v);
    else if (key.startsWith("on")) el.addEventListener(key.slice(2), val);
    else el.setAttribute(key, val === true ? "" : String(val));
  }
  append(el, kids);
  if (value !== undefined) el.value = value; // After children, so <select> can match an option.
  return el;
}

/** Replace an element's children; like h(), it skips null and false. */
export function fill(el, ...kids) {
  el.replaceChildren();
  return append(el, kids);
}

export function svg(tag, attrs, ...kids) {
  const el = document.createElementNS(SVG_NS, tag);
  for (const [key, val] of Object.entries(attrs || {})) {
    if (val != null) el.setAttribute(key, String(val));
  }
  return append(el, kids);
}

export const icon = (name) =>
  svg("svg", { class: "icon", "aria-hidden": "true" }, svg("use", { href: `/assets/icons.svg#${name}` }));

export function iconButton(name, label, onclick, cls = "") {
  return h("button", { type: "button", class: `icon-btn ${cls}`.trim(), title: label, "aria-label": label, onclick }, icon(name));
}

export const options = (pairs, selected) =>
  pairs.map(([value, label]) => {
    const opt = h("option", { value }, label);
    opt.selected = value === selected;
    return opt;
  });

export function setOptions(select, pairs) {
  const prev = select.value;
  select.replaceChildren(...options(pairs));
  if (pairs.some(([value]) => value === prev)) select.value = prev;
}

/** Only http(s) links survive; anything else becomes null and renders as plain text. */
export function safeURL(raw) {
  if (!raw) return null;
  try {
    const url = new URL(raw, window.location.origin);
    if (url.protocol === "https:" || url.protocol === "http:") return url.href;
  } catch {
    // Not a URL.
  }
  return null;
}

export function extLink(url, props, ...kids) {
  const href = safeURL(url);
  return href
    ? h("a", { ...props, href, target: "_blank", rel: "noopener noreferrer" }, ...kids)
    : h("span", props, ...kids);
}

export function photo(url, cls, alt = "") {
  const src = safeURL(url);
  if (!src) return h("span", { class: `${cls} no-photo` }, icon("image"));
  const img = h("img", { class: cls, src, alt, loading: "lazy", decoding: "async", referrerpolicy: "no-referrer" });
  img.addEventListener("error", () => img.replaceWith(h("span", { class: `${cls} no-photo` }, icon("image"))), { once: true });
  return img;
}

// --- Formatting ---

const moneyFormats = new Map();

export function money(value, currency = "GBP", { whole = false } = {}) {
  const n = Number(value);
  if (value == null || !Number.isFinite(n)) return "—";
  const key = `${currency}|${whole}`;
  if (!moneyFormats.has(key)) {
    const digits = whole ? 0 : 2;
    let fmt;
    try {
      fmt = new Intl.NumberFormat(undefined, {
        style: "currency", currency, currencyDisplay: "narrowSymbol", minimumFractionDigits: digits, maximumFractionDigits: digits,
      });
    } catch {
      fmt = { format: (v) => `${v.toFixed(digits)} ${currency}` };
    }
    moneyFormats.set(key, fmt);
  }
  return moneyFormats.get(key).format(n);
}

export const signedMoney = (value, currency, opts) => (value > 0 ? "+" : "") + money(value, currency, opts);

export const plural = (n, one, many = `${one}s`) => `${n.toLocaleString()} ${n === 1 ? one : many}`;

export const round2 = (n) => Math.round(n * 100) / 100;

export function ago(when, { long = false } = {}) {
  const secs = Math.max(0, Math.round((Date.now() - new Date(when).getTime()) / 1000));
  if (!Number.isFinite(secs)) return "—";
  if (secs < 5) return "now";
  const [n, unit] =
    secs < 60 ? [secs, "s"] : secs < 3600 ? [Math.floor(secs / 60), "m"] : secs < 86400 ? [Math.floor(secs / 3600), "h"] : [Math.floor(secs / 86400), "d"];
  return `${n}${unit}${long ? " ago" : ""}`;
}

export function timeAgo(when, opts) {
  const el = h("time", { datetime: new Date(when).toISOString(), title: new Date(when).toLocaleString() }, ago(when, opts));
  el._ago = opts || {};
  return el;
}

setInterval(() => {
  if (document.hidden) return;
  for (const el of document.querySelectorAll("time[datetime]")) {
    if (!el._ago) continue;
    const text = ago(el.dateTime, el._ago);
    if (el.textContent !== text) el.textContent = text;
  }
}, 1000);

export const shortDate = (when) =>
  new Date(when).toLocaleDateString(undefined, { day: "numeric", month: "short", ...(new Date(when).getFullYear() === new Date().getFullYear() ? {} : { year: "2-digit" }) });

export function duration(ms) {
  if (ms == null) return "—";
  if (ms < 1000) return `${ms} ms`;
  if (ms < 60000) return `${(ms / 1000).toFixed(ms < 10000 ? 1 : 0)} s`;
  return `${(ms / 60000).toFixed(1)} min`;
}

export const bytes = (n) => (n >= 1024 ? `${(n / 1024).toFixed(1)} KB` : `${n || 0} B`);

/** "" -> null, invalid or negative -> NaN, otherwise the number. */
export function parseAmount(raw) {
  const text = String(raw ?? "").trim().replace(",", ".");
  if (!text) return null;
  const n = Number(text);
  return Number.isFinite(n) && n >= 0 ? n : NaN;
}

export const amountOf = (id) => {
  const n = parseAmount($(id).value);
  return Number.isNaN(n) ? null : n;
};

export const splitList = (text) => text.split(",").map((s) => s.trim()).filter(Boolean);

// --- Preferences ---

export const prefs = {
  get(key, fallback) {
    try {
      const raw = localStorage.getItem(`vmh.${key}`);
      return raw == null ? fallback : JSON.parse(raw);
    } catch {
      return fallback;
    }
  },
  set(key, value) {
    try {
      localStorage.setItem(`vmh.${key}`, JSON.stringify(value));
    } catch {
      // Private mode or full storage: the preference just lasts for this page.
    }
  },
};

// --- Requests ---

export async function api(path, { method = "GET", body } = {}) {
  let res;
  try {
    res = await fetch(path, {
      method,
      headers: body === undefined ? undefined : { "Content-Type": "application/json" },
      body: body === undefined ? undefined : JSON.stringify(body),
    });
  } catch {
    throw new Error("Can't reach the hub. Is vinted-monitor still running?");
  }
  const text = await res.text();
  let data = {};
  if (text) {
    try {
      data = JSON.parse(text);
    } catch {
      data = { error: text };
    }
  }
  if (!res.ok) throw new Error(data.error || `Request failed (HTTP ${res.status})`);
  return data;
}

// --- Feedback ---

export function toast(message, { kind = "ok", action, timeout } = {}) {
  const box = $("toasts");
  const el = h("div", { class: `toast toast-${kind}` }, icon(kind === "err" ? "alert" : "check"), h("span", null, message));
  const close = () => el.remove();
  if (action) {
    el.append(h("button", { type: "button", class: "link-btn", onclick: () => { close(); action.run(); } }, action.label));
  }
  el.append(iconButton("x", "Dismiss", close));
  while (box.childElementCount >= 4) box.firstElementChild.remove();
  box.append(el);
  // Re-entering the top layer keeps toasts above any dialog opened since.
  if (box.matches(":popover-open")) box.hidePopover();
  box.showPopover();
  setTimeout(close, timeout ?? (kind === "err" ? 8000 : action ? 7000 : 3500));
}

export const fail = (err) => toast(err?.message || String(err), { kind: "err" });

/** Run an async action with its button disabled and errors surfaced as a toast. */
export async function busy(button, run) {
  if (button) {
    if (button.getAttribute("aria-busy") === "true") return undefined;
    button.setAttribute("aria-busy", "true");
  }
  try {
    return await run();
  } catch (err) {
    fail(err);
    return undefined;
  } finally {
    button?.removeAttribute("aria-busy");
  }
}

/** Two-step delete: the first click arms the button, the second confirms. */
export function deleteButton(label, run) {
  const btn = iconButton("trash", label, null, "danger");
  let timer;
  const disarm = () => {
    clearTimeout(timer);
    btn.classList.remove("armed");
    btn.replaceChildren(icon("trash"));
    btn.setAttribute("aria-label", label);
  };
  btn.addEventListener("click", () => {
    if (btn.classList.contains("armed")) {
      disarm();
      busy(btn, run);
      return;
    }
    btn.classList.add("armed");
    btn.replaceChildren("Delete?");
    btn.setAttribute("aria-label", `Confirm: ${label}`);
    timer = setTimeout(disarm, 3500);
  });
  btn.addEventListener("blur", disarm);
  return btn;
}

export function empty(title, hint, action) {
  return h("div", { class: "empty" }, h("strong", null, title), hint && h("p", null, hint), action);
}

export const emptyRow = (cols, ...args) => h("tr", { class: "empty-row" }, h("td", { colspan: cols }, empty(...args)));

export const cell = (label, props, ...kids) => h("td", { ...props, data: { label } }, ...kids);

export function moneyInput(label, value, { placeholder = "", required = false, onsave }) {
  const initial = value != null ? Number(value).toFixed(2) : "";
  const input = h("input", { class: "cell-input", type: "text", inputmode: "decimal", autocomplete: "off", "aria-label": label, placeholder, value: initial });
  input.addEventListener("focus", () => input.select());
  input.addEventListener("keydown", (e) => {
    if (e.key === "Enter") input.blur();
    if (e.key === "Escape") {
      input.value = initial;
      input.blur();
    }
  });
  input.addEventListener("change", () => {
    const n = parseAmount(input.value);
    if (Number.isNaN(n) || (required && n == null)) {
      input.value = initial;
      toast(`${label} must be a number`, { kind: "err" });
      return;
    }
    onsave(n);
  });
  return input;
}

export const status = (kind, text, props) => h("span", { ...props, class: `status status-${kind}` }, text);

// --- Dialogs and menus ---

export function openDialog(dialog) {
  if (!dialog.open) dialog.showModal();
}

export function initOverlays() {
  document.addEventListener("click", (e) => {
    const closer = e.target.closest?.("[data-close]");
    if (closer) closer.closest("dialog")?.close();
    if (e.target instanceof HTMLDialogElement) e.target.close(); // The dialog box itself is only hit on its backdrop.
    for (const menu of document.querySelectorAll("details.menu[open]")) {
      if (!menu.contains(e.target)) menu.open = false;
    }
  });
  document.addEventListener("keydown", (e) => {
    if (e.key !== "Escape") return;
    for (const menu of document.querySelectorAll("details.menu[open]")) {
      menu.open = false;
      menu.querySelector("summary").focus();
    }
  });
}

export async function copyText(text, message) {
  try {
    await navigator.clipboard.writeText(text);
    toast(message);
  } catch {
    toast("The browser blocked clipboard access", { kind: "err" });
  }
}
