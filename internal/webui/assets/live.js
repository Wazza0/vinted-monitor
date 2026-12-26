// Live tab: feed health, the match stream and alerts.
import {
  $, ago, amountOf, api, bytes, duration, empty, emptyRow, fail, fill, h, icon, iconButton, money, parseAmount, plural, prefs, safeURL,
  setOptions, signedMoney, status,
} from "./ui.js";
import { go, on, store } from "./store.js";
import { sparkline } from "./charts.js";
import { inspect, inspected, listingCard, muteSeller, openListing, profitOf, reconcile, saveDeal, saveInspected, stepInspector, toItem } from "./items.js";

const MAX_ITEMS = 200;
const items = new Map();
const cards = new Map();
let pending = [];
let paused = false;
let hovering = false;
let unread = 0;
let drawQueued = false;
let shown = [];

// --- Stream ---

function add(record) {
  const it = toItem(record);
  const known = items.get(it.key);
  if (known) {
    // The same listing can match several watches; show it once with every watch named.
    for (const w of it.watches) {
      if (known.watches.includes(w)) continue;
      known.watches.push(w);
      if (it.resale != null) known.resale = Math.max(known.resale ?? 0, it.resale);
      known.rev = (known.rev || 0) + 1;
    }
    return known;
  }
  items.set(it.key, it);
  return it;
}

function trim() {
  if (items.size <= MAX_ITEMS) return;
  const oldest = [...items.values()].sort((a, b) => a.at - b.at).slice(0, items.size - MAX_ITEMS);
  for (const it of oldest) items.delete(it.key);
}

const scrolledIn = () => !$("matches-list").closest(".tab-panel").hidden && $("matches-list").getBoundingClientRect().top < -40;

/** Hold new cards back while the user is aiming at one, so nothing moves under the pointer. */
const holding = () => paused || hovering || scrolledIn() || $("inspector").open;

function receive(records) {
  const fresh = records.filter((r) => !isMuted(r));
  if (holding()) {
    pending.push(...fresh);
    if (pending.length > MAX_ITEMS) pending = pending.slice(-MAX_ITEMS);
    drawPending();
    return;
  }
  fresh.forEach(add);
  draw();
}

function flush() {
  pending.forEach(add);
  pending = [];
  drawPending();
  draw();
}

const maybeFlush = () => {
  if (pending.length && !holding()) flush();
};

function drawPending() {
  const btn = $("btn-stream-new");
  const n = new Set(pending.map((r) => `${r.market}:${r.item_id}`)).size;
  btn.hidden = n === 0;
  btn.textContent = `Show ${n} new`;
}

function isMuted(record) {
  const { sellers = [], keywords = [] } = store.config?.mute || {};
  if (record.seller && sellers.includes(record.seller.toLowerCase())) return true;
  if (!keywords.length) return false;
  const text = `${record.title} ${record.brand} ${record.details}`.toLowerCase();
  return keywords.some((k) => text.includes(k));
}

const FILTERS = ["filter-match-text", "filter-watch", "filter-market", "filter-max-price"];

function visible() {
  const words = $("filter-match-text").value.toLowerCase().split(/\s+/).filter(Boolean);
  const watch = $("filter-watch").value;
  const market = $("filter-market").value;
  const max = amountOf("filter-max-price");
  const sort = $("filter-sort").value;
  const list = [...items.values()].filter((it) => {
    if (watch && !it.watches.includes(watch)) return false;
    if (market && it.market !== market) return false;
    if (max != null && it.total > max) return false;
    if (!words.length) return true;
    const text = `${it.title} ${it.brand} ${it.details} ${it.seller}`.toLowerCase();
    return words.every((w) => text.includes(w));
  });
  const newest = (a, b) => b.at - a.at || b.id - a.id;
  if (sort === "profit") list.sort((a, b) => (profitOf(b) ?? -Infinity) - (profitOf(a) ?? -Infinity) || newest(a, b));
  else if (sort === "price") list.sort((a, b) => a.total - b.total || newest(a, b));
  else list.sort(newest);
  return list;
}

export function draw() {
  if (drawQueued) return;
  drawQueued = true;
  requestAnimationFrame(() => {
    drawQueued = false;
    trim();
    shown = visible();
    const filtered = FILTERS.some((id) => $(id).value);
    $("btn-filter-reset").hidden = !filtered;
    $("stream-count").textContent = filtered ? `${shown.length} of ${items.size}` : items.size ? plural(items.size, "listing") : "";
    reconcile($("matches-list"), shown, cards, (it) => {
      const card = listingCard(it, { list: () => shown });
      if (Date.now() - it.at < 6000) card.classList.add("fresh");
      return card;
    });
    const box = $("stream-empty");
    box.hidden = shown.length > 0;
    if (shown.length) return;
    if (filtered) fill(box, empty("Nothing matches these filters", null, h("button", { type: "button", class: "btn", onclick: resetFilters }, "Reset filters")));
    else if (!store.state?.feeds?.length) fill(box, empty("No watches are running", "Add one to start seeing listings here.", h("button", { type: "button", class: "btn btn-primary", onclick: () => go("watches") }, "Set up a watch")));
    else fill(box, empty("Watching for new listings", "Matches appear here the moment they're found."));
  });
}

function resetFilters() {
  for (const id of FILTERS) $(id).value = "";
  prefs.set("filters", {});
  draw();
}

function setPaused(value) {
  paused = value;
  fill($("btn-stream-pause"), icon(paused ? "play" : "pause"), h("span", null, paused ? "Resume" : "Pause"));
  $("btn-stream-pause").classList.toggle("on", paused);
  if (!paused) flush();
}

export const togglePause = () => setPaused(!paused);

function setDensity(mode) {
  prefs.set("density", mode);
  const next = mode === "list" ? "grid" : "list";
  $("matches-list").classList.toggle("as-list", mode === "list");
  fill($("btn-density"), icon(next));
  $("btn-density").title = `Switch to ${next}`;
  $("btn-density").setAttribute("aria-label", `Switch to ${next}`);
}

// --- Alerts ---

let audio = null;
let alertQueue = [];
const alertPrefs = () => ({ sound: false, desktop: false, min: null, ...prefs.get("alerts", {}) });

function chime() {
  audio ||= new AudioContext();
  audio.resume().then(() => {
    [[880, 0], [1318.5, 0.11]].forEach(([freq, delay]) => {
      const osc = audio.createOscillator();
      const gain = audio.createGain();
      const start = audio.currentTime + delay;
      osc.frequency.value = freq;
      gain.gain.setValueAtTime(0, start);
      gain.gain.linearRampToValueAtTime(0.16, start + 0.012);
      gain.gain.exponentialRampToValueAtTime(0.0001, start + 0.32);
      osc.connect(gain).connect(audio.destination);
      osc.start(start);
      osc.stop(start + 0.34);
    });
  }).catch(() => {});
}

function notifyDesktop(list) {
  if (!("Notification" in window) || Notification.permission !== "granted") return;
  const best = [...list].sort((a, b) => (profitOf(b) ?? -Infinity) - (profitOf(a) ?? -Infinity))[0];
  const profit = profitOf(best);
  const line = [money(best.total, best.currency), profit != null && `${signedMoney(profit, best.currency)} est. profit`, best.details].filter(Boolean).join(" · ");
  const n = new Notification(list.length > 1 ? `${list.length} new matches` : best.title, {
    body: list.length > 1 ? `${best.title}\n${line}` : line, icon: safeURL(best.image) || undefined, tag: best.key,
  });
  n.onclick = () => {
    window.focus();
    openListing(best);
    n.close();
  };
}

function alertFor(it) {
  const { sound, desktop, min } = alertPrefs();
  if (!sound && !desktop) return;
  if (min != null && (profitOf(it) ?? -Infinity) < min) return;
  alertQueue.push(it);
  if (alertQueue.length > 1) return; // A timer is already collecting this burst.
  setTimeout(() => {
    const batch = alertQueue;
    alertQueue = [];
    if (sound) chime();
    if (desktop && !document.hasFocus()) notifyDesktop(batch);
  }, 350);
}

function initAlerts() {
  const paint = () => {
    const p = alertPrefs();
    $("alert-sound").checked = p.sound;
    $("alert-desktop").checked = p.desktop && "Notification" in window && Notification.permission === "granted";
    $("alert-min-profit").value = p.min ?? "";
    $("btn-alerts").classList.toggle("on", p.sound || $("alert-desktop").checked);
  };
  const update = (patch) => {
    prefs.set("alerts", { ...alertPrefs(), ...patch });
    paint();
  };
  $("alert-sound").addEventListener("change", (e) => {
    update({ sound: e.target.checked });
    if (e.target.checked) chime();
  });
  $("alert-desktop").addEventListener("change", async (e) => {
    const want = e.target.checked;
    if (want && !("Notification" in window)) fail("This browser doesn't support notifications");
    else if (want && (await Notification.requestPermission()) !== "granted") fail("Allow notifications for this page in your browser's site settings");
    else {
      update({ desktop: want });
      return;
    }
    update({ desktop: false });
  });
  $("alert-min-profit").addEventListener("change", (e) => {
    const n = parseAmount(e.target.value);
    update({ min: Number.isNaN(n) ? null : n });
  });
  $("btn-alert-test").addEventListener("click", () => {
    chime();
    const sample = shown[0];
    if (sample && alertPrefs().desktop) notifyDesktop([sample]);
  });
  paint();
}

// --- Server-sent events ---

let source = null;
let wasConnected = false;

async function loadMatches() {
  const { matches = [] } = await api(`/api/matches?limit=${MAX_ITEMS}`);
  return matches;
}

/** Listings found while the connection was down. */
async function catchUp() {
  const queued = new Set(pending.map((r) => `${r.market}:${r.item_id}`));
  const missed = (await loadMatches()).filter((r) => !items.has(`${r.market}:${r.item_id}`) && !queued.has(`${r.market}:${r.item_id}`));
  if (missed.length) receive(missed.reverse());
}

export let connected = false;
const connectionListeners = [];
export const onConnection = (fn) => connectionListeners.push(fn);
const setConnected = (value) => {
  connected = value;
  connectionListeners.forEach((fn) => fn());
};

function connect() {
  source?.close();
  source = new EventSource("/api/events");
  source.onopen = () => {
    setConnected(true);
    if (wasConnected) catchUp().catch(() => {});
    wasConnected = true;
  };
  source.onerror = () => {
    setConnected(false);
    if (source.readyState === EventSource.CLOSED) setTimeout(connect, 4000);
  };
  source.addEventListener("match", (e) => {
    let record;
    try {
      record = JSON.parse(e.data);
    } catch {
      return;
    }
    const key = `${record.market}:${record.item_id}`;
    const isNew = !items.has(key) && !pending.some((r) => `${r.market}:${r.item_id}` === key);
    receive([record]);
    if (!isNew || isMuted(record)) return;
    alertFor(toItem(record));
    if (document.hidden) {
      unread++;
      document.title = `(${unread}) vinted-monitor`;
    }
  });
}

// --- Feeds ---

const feedRows = new Map();
const latency = new Map();

const FEED_STATUS = {
  ok: ["ok", "Healthy"], pending: ["idle", "Starting"], throttled: ["warn", "Throttled"], challenge: ["warn", "Challenged"], error: ["err", "Error"],
};

const BLOCKS = {
  cloudflare: "Cloudflare challenge", datadome: "DataDome challenge", waf_html: "Blocked page", challenge: "Verification challenge",
  rate_limit: "Rate limit", soft_block: "Refused reply", auth: "Refused session",
};

function feedName(f) {
  if (f.seller_id) return `${f.market.toUpperCase()} seller ${f.seller_id}`;
  const search = new URLSearchParams(f.query || "").get("search_text");
  return `${f.market.toUpperCase()} · ${search ? `“${search}”` : "newest listings"}`;
}

function feedRow(key) {
  const cells = Object.fromEntries(["name", "status", "latency", "interval", "items", "matches"].map((k) => [k, h("td", { class: ["interval", "items", "matches"].includes(k) ? "num" : "" })]));
  const facts = h("dl", { class: "facts wide" });
  const detail = h("tr", { class: "detail-row", hidden: true }, h("td", { colspan: 7 }, facts));
  const toggle = iconButton("chevron", "Show details", () => {
    detail.hidden = !detail.hidden;
    toggle.classList.toggle("open", !detail.hidden);
    toggle.setAttribute("aria-expanded", String(!detail.hidden));
    toggle.setAttribute("aria-label", detail.hidden ? "Show details" : "Hide details");
  }, "toggle");
  toggle.setAttribute("aria-expanded", "false");
  const row = h("tr", { data: { feed: key } }, ...Object.values(cells), h("td", { class: "col-toggle" }, toggle));
  return { row, detail, cells, facts };
}

function updateFeed(entry, f) {
  const history = latency.get(f.key) || { polls: -1, values: [] };
  if (f.last_latency_ms > 0 && f.poll_count !== history.polls) {
    history.values = [...history.values, f.last_latency_ms].slice(-24);
    history.polls = f.poll_count;
    latency.set(f.key, history);
  }
  const [kind, label] = FEED_STATUS[f.last_status] || ["idle", f.last_status || "Starting"];
  const cooling = f.cooldown_until && new Date(f.cooldown_until) > new Date();
  const { cells } = entry;
  fill(cells.name, h("strong", null, feedName(f)), h("small", { title: (f.watches || []).join(", ") }, (f.watches || []).join(", ")));
  fill(cells.status, status(cooling ? "warn" : kind, cooling ? `Paused until ${new Date(f.cooldown_until).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })}` : label,
    f.last_error ? { title: f.last_error } : null));
  fill(cells.latency, h("span", { class: "latency" }, sparkline(history.values), h("span", null, f.last_latency_ms ? `${f.last_latency_ms} ms` : "—")));
  fill(cells.interval, duration(f.current_interval_ms));
  fill(cells.items, `${f.last_new_items} new`, h("small", null, `of ${f.last_items_fetched}`));
  fill(cells.matches, f.matches_total.toLocaleString());
  if (entry.detail.hidden) return;
  const facts = [
    ["Average latency", `${f.avg_latency_ms} ms`], ["Response size", bytes(f.last_response_bytes)],
    ["Items per page", `${f.active_per_page} of ${f.configured_per_page}`], ["Interval range", `${duration(f.floor_interval_ms)} to ${duration(f.ceiling_interval_ms)}`],
    ["Polls", f.poll_count.toLocaleString()], ["Good polls in a row", f.ok_streak], ["Cached responses in a row", f.cache_streak || 0],
    ["Catch-up pages", f.catchup_pages_total || 0], ["Remembered items", `${f.dedup_size.toLocaleString()} of ${f.dedup_capacity.toLocaleString()}`],
    ["Muted matches", f.muted_total || 0],
    ["Session renewals", f.token_refreshes_total || 0], ["Blocks", f.blocks_total || 0],
    f.last_block_kind && ["Last block", `${BLOCKS[f.last_block_kind] || f.last_block_kind}, ${ago(f.last_block_at, { long: true })}`],
    f.proxies_total > 0 && ["Proxies", `${f.proxies_healthy} of ${f.proxies_total} healthy`],
    ["Endpoint", f.endpoint, true],
    ["Query", decodeURIComponent((f.query || "").replaceAll("+", " ")) || "none", true], f.last_error && ["Last error", f.last_error, true],
  ].filter(Boolean);
  fill(entry.facts, ...facts.map(([k, v, full]) => h("div", { class: full && "full" }, h("dt", null, k), h("dd", null, String(v)))));
}

function drawFeeds(feeds) {
  const body = $("feeds-body");
  const keys = new Set(feeds.map((f) => f.key));
  for (const [key, entry] of feedRows) {
    if (keys.has(key)) continue;
    entry.row.remove();
    entry.detail.remove();
    feedRows.delete(key);
  }
  if (!feeds.length) {
    fill(body, emptyRow(7, "No feeds running", "Enable a watch to start polling."));
    return;
  }
  body.querySelector(".empty-row")?.remove();
  for (const f of feeds) {
    let entry = feedRows.get(f.key);
    if (!entry) {
      entry = feedRow(f.key);
      feedRows.set(f.key, entry);
      body.append(entry.row, entry.detail);
      entry.row.querySelector(".toggle").addEventListener("click", () => updateFeed(entry, entry.last));
    }
    entry.last = f;
    updateFeed(entry, f);
  }
}

function drawState(st) {
  const feeds = st.feeds || [];
  const healthy = feeds.filter((f) => f.last_status === "ok").length;
  const starting = feeds.filter((f) => !["ok", "throttled", "challenge", "error"].includes(f.last_status)).length;
  const timed = feeds.filter((f) => f.avg_latency_ms > 0);
  const avg = timed.length ? Math.round(timed.reduce((sum, f) => sum + f.avg_latency_ms, 0) / timed.length) : null;
  const trouble = feeds.length - healthy - starting;

  $("stat-total-matches").textContent = (st.total_matches ?? 0).toLocaleString();
  $("stat-matches-sub").textContent = st.notifier_dropped > 0 ? `${plural(st.notifier_dropped, "alert")} dropped` : "this session";
  $("kpi-feeds").textContent = feeds.length;
  $("kpi-feeds-sub").textContent = !feeds.length ? "none running" : trouble ? `${trouble} need${trouble === 1 ? "s" : ""} attention` : starting ? "starting up" : "all healthy";
  $("kpi-feeds-sub").className = trouble ? "warn-text" : "";
  $("kpi-latency").textContent = avg == null ? "—" : `${avg} ms`;
  const proxyTotal = feeds.reduce((max, f) => Math.max(max, f.proxies_total || 0), 0);
  const proxyHealthy = feeds.reduce((max, f) => Math.max(max, f.proxies_healthy || 0), 0);
  const gw = st.api_host_mode === "edge" ? "edge gateway" : "regional gateway";
  $("kpi-gateway").textContent = proxyTotal > 0 ? `${gw}, ${proxyHealthy}/${proxyTotal} proxies` : gw;
  $("feeds-summary").textContent = feeds.length ? `${plural(feeds.reduce((n, f) => n + f.poll_count, 0), "poll")} so far` : "";
  drawFeeds(feeds);
}

export async function loadProfit() {
  const { seller = {} } = await api("/api/hub/analytics?days=30");
  $("kpi-profit").textContent = money(seller.total_profit || 0, seller.currency);
  $("kpi-profit-sub").textContent = seller.sales_count ? `${plural(seller.sales_count, "sale")}, ${Math.round(seller.roi_percent)}% return` : "no sales yet";
}

function drawFilterOptions() {
  const cfg = store.config;
  if (!cfg) return;
  setOptions($("filter-watch"), [["", "All watches"], ...cfg.watches.map((w) => [w.name, w.name])]);
  const markets = [...new Set(cfg.watches.map((w) => w.market))];
  setOptions($("filter-market"), [["", "All markets"], ...markets.map((m) => [m, m.toUpperCase()])]);
  $("filter-market").hidden = markets.length < 2;
  if (markets.length < 2) $("filter-market").value = "";
}

// --- Keyboard ---

const focusedItem = () => items.get(document.activeElement?.closest?.("#matches-list .listing")?.dataset.key);

export function streamKey(key) {
  const target = inspected() || focusedItem();
  switch (key) {
    case "j":
    case "k": {
      const step = key === "j" ? 1 : -1;
      if (inspected()) stepInspector(step);
      else {
        const index = shown.indexOf(focusedItem());
        const next = shown[index < 0 ? 0 : index + step];
        cards.get(next?.key)?.focus();
        cards.get(next?.key)?.scrollIntoView({ block: "nearest" });
      }
      return true;
    }
    case "p":
      togglePause();
      return true;
    case "o":
      if (target) openListing(target);
      return Boolean(target);
    case "c":
      if (target && !inspected()) inspect(target, () => shown);
      return Boolean(target);
    case "s":
      if (target) (inspected() ? saveInspected() : saveDeal(target)).catch(fail);
      return Boolean(target);
    case "m":
      if (target?.seller) muteSeller(target.seller).catch(fail);
      return Boolean(target?.seller);
    default:
      return false;
  }
}

export const monitorTab = { title: "Live", load: () => loadProfit().catch(() => {}) };

export async function initLive() {
  setDensity(prefs.get("density", "grid"));
  initAlerts();
  $("feeds-panel").open = prefs.get("feeds-open", true);
  $("feeds-panel").addEventListener("toggle", (e) => prefs.set("feeds-open", e.target.open));

  $("btn-stream-pause").addEventListener("click", togglePause);
  $("btn-stream-new").addEventListener("click", () => {
    if (scrolledIn()) document.querySelector(".stream").scrollIntoView({ block: "start" });
    flush();
  });
  $("btn-density").addEventListener("click", () => setDensity(prefs.get("density", "grid") === "list" ? "grid" : "list"));
  $("btn-filter-reset").addEventListener("click", resetFilters);

  const restored = prefs.get("filters", {});
  $("filter-sort").value = prefs.get("sort", "new");
  $("filter-match-text").value = restored["filter-match-text"] || "";
  $("filter-max-price").value = restored["filter-max-price"] || "";
  for (const id of FILTERS) {
    $(id).addEventListener("input", () => {
      prefs.set("filters", Object.fromEntries(FILTERS.map((f) => [f, $(f).value])));
      draw();
    });
  }
  $("filter-sort").addEventListener("change", () => {
    prefs.set("sort", $("filter-sort").value);
    draw();
  });

  const list = $("matches-list");
  list.addEventListener("pointerenter", (e) => { hovering = e.pointerType === "mouse"; });
  list.addEventListener("pointerleave", () => { hovering = false; maybeFlush(); });
  window.addEventListener("scroll", maybeFlush, { passive: true });
  $("inspector").addEventListener("close", maybeFlush);

  on("state", drawState);
  on("config", drawFilterOptions);
  on("postage", () => {
    for (const it of items.values()) it.rev = (it.rev || 0) + 1;
    draw();
  });
  on("mute", () => {
    pending = pending.filter((r) => !isMuted(r));
    for (const it of [...items.values()]) if (isMuted(it)) items.delete(it.key);
    drawPending();
    draw();
  });
  document.addEventListener("visibilitychange", () => {
    if (document.hidden) return;
    unread = 0;
    document.title = "vinted-monitor";
  });

  drawFilterOptions();
  for (const [id, value] of Object.entries(restored)) if ([...($(id)?.options || [])].some((o) => o.value === value)) $(id).value = value;
  (await loadMatches()).filter((r) => !isMuted(r)).reverse().forEach(add);
  draw();
  connect();
}
