// Entry point: routing, connection status, command palette, theme and shortcuts.
import { $, busy, fail, fill, h, icon, initOverlays, openDialog, prefs } from "./ui.js";
import { emit, go, loadConfig, on, refreshState, store } from "./store.js";
import { initItems } from "./items.js";
import { connected, initLive, monitorTab, onConnection, streamKey, togglePause } from "./live.js";
import { editWatch, initWatches, watchesTab } from "./watches.js";
import { hubTabs, initHub, newInventoryItem, newOrder } from "./hub.js";

const TABS = { monitor: monitorTab, watches: watchesTab, ...hubTabs };
let active = null;

// --- Navigation ---

function show(tab) {
  if (tab !== active) {
    active = tab;
    for (const btn of document.querySelectorAll(".nav-btn")) {
      const on = btn.dataset.tab === tab;
      btn.classList.toggle("active", on);
      if (on) btn.setAttribute("aria-current", "page");
      else btn.removeAttribute("aria-current");
    }
    for (const panel of document.querySelectorAll(".tab-panel")) panel.hidden = panel.dataset.panel !== tab;
    $("active-tab-title").textContent = TABS[tab].title;
    window.scrollTo(0, 0);
  }
  document.body.classList.remove("nav-open");
  return load();
}

const load = async () => {
  try {
    await TABS[active].load();
  } catch (err) {
    fail(err);
  }
};

function route() {
  const tab = window.location.hash.replace(/^#\/?/, "");
  if (tab === "main") return; // The skip link.
  show(TABS[tab] ? tab : "monitor");
}

// --- Status ---

function drawConnection() {
  const [kind, text] = !store.online ? ["err", "Hub offline"] : connected ? ["ok", "Connected"] : ["warn", "Reconnecting"];
  const el = $("sse-status");
  if (el.textContent !== text) el.textContent = text;
  el.className = `status status-${kind}`;
}

function badge(id, n) {
  $(id).hidden = !n;
  $(id).textContent = n > 999 ? "999+" : n || "";
}

function drawBadges(st) {
  badge("nav-badge-deals", st.hub_counts?.open_deals);
  badge("nav-badge-orders", st.hub_counts?.to_ship);
  badge("nav-badge-inventory", st.hub_counts?.needs_cost);
  badge("nav-badge-queue", (st.queue_stats?.pending || 0) + (st.queue_stats?.draft || 0));
}

async function pollState() {
  await refreshState().catch(() => {});
  setTimeout(pollState, document.hidden ? 15000 : 3000);
}

// --- Theme ---

function setTheme(theme) {
  document.documentElement.dataset.theme = theme;
  prefs.set("theme", theme);
  fill($("btn-theme"), icon(theme === "dark" ? "sun" : "moon"));
}

const toggleTheme = () => setTheme(document.documentElement.dataset.theme === "dark" ? "light" : "dark");

// --- Command palette ---

let entries = [];
let selected = 0;

const commands = () => [
  ...[...document.querySelectorAll(".nav-btn")].map((btn, i) => ({ icon: btn.querySelector("use").getAttribute("href").split("#")[1], label: TABS[btn.dataset.tab].title, hint: String(i + 1), run: () => go(btn.dataset.tab) })),
  { icon: "plus", label: "New watch", run: () => { go("watches"); editWatch(); } },
  { icon: "plus", label: "Add inventory item", run: () => { go("inventory"); newInventoryItem(); } },
  { icon: "plus", label: "Record sale", run: () => { go("orders"); newOrder(); } },
  { icon: "pause", label: "Pause or resume stream", hint: "p", run: togglePause },
  { icon: "sun", label: "Switch theme", hint: "t", run: toggleTheme },
  { icon: "list", label: "Keyboard shortcuts", hint: "?", run: () => openDialog($("shortcuts")) },
  ...(store.config?.watches || []).map((w, i) => ({ icon: "edit", label: `Edit watch: ${w.name}`, run: () => { go("watches"); editWatch(w, i); } })),
];

function drawPalette() {
  const query = $("palette-input").value.trim();
  const words = query.toLowerCase().split(/\s+/).filter(Boolean);
  entries = commands().filter((c) => words.every((w) => c.label.toLowerCase().includes(w)));
  if (query) entries.push({ icon: "search", label: `Search Vinted for “${query}”`, run: () => emit("search", { q: query }) });
  selected = Math.min(selected, entries.length - 1);
  fill($("palette-list"), ...entries.map((entry, i) => h("li", {
    id: `palette-${i}`, role: "option", "aria-selected": String(i === selected), onclick: () => choose(i),
    onpointermove: () => { if (selected !== i) { selected = i; markSelected(); } },
  }, icon(entry.icon), h("span", null, entry.label), entry.hint && h("kbd", null, entry.hint))));
  markSelected();
}

function markSelected() {
  [...$("palette-list").children].forEach((li, i) => li.setAttribute("aria-selected", String(i === selected)));
  $("palette-input").setAttribute("aria-activedescendant", `palette-${selected}`);
  $(`palette-${selected}`)?.scrollIntoView({ block: "nearest" });
}

function choose(i) {
  const entry = entries[i];
  $("palette").close();
  entry?.run();
}

function openPalette() {
  $("palette-input").value = "";
  selected = 0;
  openDialog($("palette"));
  drawPalette();
}

// --- Keyboard ---

const SHORTCUTS = [
  ["Ctrl K", "Search or jump to"], ["1 – 9", "Switch page"], ["/", "Filter the stream"], ["p", "Pause or resume"], ["j  k", "Next or previous listing"],
  ["o", "Open on Vinted"], ["c", "Check price and profit"], ["s", "Save deal"], ["m", "Mute seller"], ["t", "Switch theme"], ["?", "This list"],
];

function onKey(e) {
  if ((e.ctrlKey || e.metaKey) && !e.altKey && e.key.toLowerCase() === "k") {
    e.preventDefault();
    if (!document.querySelector("dialog[open]")) openPalette();
    return;
  }
  if (e.ctrlKey || e.metaKey || e.altKey || e.target.closest?.("input, select, textarea, [contenteditable]")) return;
  const dialog = document.querySelector("dialog[open]");
  if (dialog && dialog.id !== "inspector") return;
  const key = e.key.length === 1 ? e.key.toLowerCase() : e.key;
  if (active === "monitor" || dialog) {
    if (streamKey(key)) {
      e.preventDefault();
      return;
    }
  }
  if (dialog) return;
  const tab = document.querySelectorAll(".nav-btn")[Number(key) - 1];
  if (tab) go(tab.dataset.tab);
  else if (key === "t") toggleTheme();
  else if (key === "?") openDialog($("shortcuts"));
  else if (key === "/") {
    e.preventDefault();
    const field = { monitor: "filter-match-text", search: "search-q", inventory: "inv-search" }[active];
    if (field) $(field).focus();
    else openPalette();
  }
}

// --- Start ---

function wire() {
  initOverlays();
  setTheme(document.documentElement.dataset.theme);
  for (const btn of document.querySelectorAll(".nav-btn")) {
    btn.title = TABS[btn.dataset.tab].title;
    btn.addEventListener("click", () => (btn.dataset.tab === active ? show(active) : go(btn.dataset.tab)));
  }
  $("btn-menu").addEventListener("click", () => document.body.classList.toggle("nav-open"));
  $("scrim").addEventListener("click", () => document.body.classList.remove("nav-open"));
  $("btn-theme").addEventListener("click", toggleTheme);
  $("btn-palette").addEventListener("click", openPalette);
  $("btn-refresh").addEventListener("click", (e) => busy(e.currentTarget, async () => {
    await Promise.all([refreshState(), loadConfig()]);
    await load();
  }));
  $("palette-input").addEventListener("input", () => { selected = 0; drawPalette(); });
  $("palette-input").addEventListener("keydown", (e) => {
    const step = { ArrowDown: 1, ArrowUp: -1 }[e.key];
    if (step) {
      e.preventDefault();
      selected = (selected + step + entries.length) % entries.length;
      markSelected();
    } else if (e.key === "Enter") {
      e.preventDefault();
      choose(selected);
    }
  });
  fill($("shortcuts-list"), ...SHORTCUTS.map(([keys, label]) => h("div", null, h("dt", null, keys.split("  ").map((k) => h("kbd", null, k))), h("dd", null, label))));
  document.addEventListener("keydown", onKey);
  window.addEventListener("hashchange", route);
}

async function start() {
  wire();
  onConnection(drawConnection);
  on("state", drawConnection);
  on("state", drawBadges);
  on("offline", drawConnection);
  initItems();
  initWatches();
  initHub();
  await Promise.all([loadConfig(), refreshState()]);
  await initLive();
  emit("state", store.state);
  route();
  setTimeout(pollState, 3000);
}

start().catch((err) => {
  fail(err);
  drawConnection();
  route();
  // The hub may still be starting or restarting; come back as soon as it answers.
  const retry = setInterval(() => refreshState().then(() => { clearInterval(retry); window.location.reload(); }).catch(() => {}), 3000);
});

