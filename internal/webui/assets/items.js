// Listing cards and the inspector: price check, flip calculator and offer ladder.
import {
  $, amountOf, api, busy, copyText, extLink, fail, fill, h, icon, iconButton, money, openDialog, parseAmount, photo, plural, prefs,
  round2, safeURL, signedMoney, timeAgo, toast,
} from "./ui.js";
import { emit, go, postage, saveMute, store } from "./store.js";
import { priceHistogram, summarize } from "./charts.js";

const num = (v) => {
  const n = Number(v);
  return v != null && v !== "" && Number.isFinite(n) ? n : null;
};

/** Matches, search results and previews arrive in slightly different shapes; views use this one. */
export function toItem(raw, market) {
  const code = raw.market || market || "uk";
  const price = num(raw.price) ?? 0;
  return {
    key: `${code}:${raw.item_id}`,
    id: raw.item_id,
    market: code,
    title: raw.title || `Item ${raw.item_id}`,
    brand: raw.brand || "",
    details: raw.details || "",
    seller: raw.seller || "",
    url: raw.url || "",
    image: raw.image_url || "",
    currency: raw.currency || "GBP",
    price,
    total: num(raw.total_price) || price,
    favourites: raw.favourite_count || 0,
    photos: raw.photo_count || 0,
    business: Boolean(raw.business),
    promoted: Boolean(raw.promoted),
    resale: num(raw.resale_price),
    watches: raw.watch ? [raw.watch] : [],
    at: raw.detected_at ? new Date(raw.detected_at).getTime() : null,
  };
}

/** Estimated profit after buyer protection and the user's usual postage. */
export const profitOf = (it) => (it.resale == null ? null : round2(it.resale - it.total - postage()));

// --- Saved and viewed state ---

export const saved = new Set();
const viewed = new Set(prefs.get("viewed", []));

export function setSaved(deals) {
  saved.clear();
  for (const d of deals) if (d.item_id) saved.add(`${d.market}:${d.item_id}`);
  document.querySelectorAll(".listing").forEach(markCard);
}

function markCard(card) {
  card.classList.toggle("viewed", viewed.has(card.dataset.key));
  const btn = card.querySelector(".save-btn");
  if (!btn) return;
  const isSaved = saved.has(card.dataset.key);
  btn.classList.toggle("on", isSaved);
  btn.title = isSaved ? "Saved to deals" : "Save to deals (s)";
  btn.setAttribute("aria-label", btn.title);
}

const markCards = (key) => document.querySelectorAll(`.listing[data-key="${CSS.escape(key)}"]`).forEach(markCard);

export function markViewed(it) {
  viewed.delete(it.key);
  viewed.add(it.key);
  while (viewed.size > 400) viewed.delete(viewed.values().next().value);
  prefs.set("viewed", [...viewed]);
  markCards(it.key);
}

// --- Actions ---

export async function saveDeal(it, { sell, pay } = {}) {
  const usual = postage();
  await api("/api/hub/deals", {
    method: "POST",
    body: {
      item_id: Number(it.id) || 0, market: it.market, title: it.title, brand: it.brand, details: it.details, seller: it.seller,
      url: it.url, image_url: it.image, listed_price: it.price, total_price: it.total, currency: it.currency,
      target_buy_price: pay ?? (usual ? round2(it.total + usual) : undefined),
      est_resale_price: sell ?? it.resale ?? undefined, watch: it.watches[0] || "", status: "watching",
    },
  });
  saved.add(it.key);
  markCards(it.key);
  emit("deals");
  toast("Saved to deals", { action: { label: "View", run: () => go("watchlist") } });
}

export async function muteSeller(login) {
  const before = store.config.mute;
  const sellers = before.sellers || [];
  if (sellers.includes(login.toLowerCase())) return;
  await saveMute({ ...before, sellers: [...sellers, login] });
  toast(`Muted @${login}`, { action: { label: "Undo", run: () => saveMute(before).catch(fail) } });
}

export function openListing(it) {
  const url = safeURL(it.url);
  if (!url) return;
  markViewed(it);
  window.open(url, "_blank", "noopener,noreferrer");
}

// --- Cards ---

export function profitChip(value, currency) {
  if (value == null) return null;
  const kind = value > 0 ? "pos" : "neg";
  return h("span", { class: `chip ${kind}`, title: "Estimated profit after buyer protection and postage" }, signedMoney(value, currency, { whole: Math.abs(value) >= 10 }));
}

/**
 * @param it item from toItem
 * @param opts.median marks listings well below the median asking price
 * @param opts.list returns the items the inspector should step through
 */
export function listingCard(it, { median, list } = {}) {
  const under = median && it.price > 0 && it.price <= median * 0.75 ? Math.round((1 - it.price / median) * 100) : 0;
  const open = () => markViewed(it);
  const card = h("article", { class: "listing", tabindex: "-1", data: { key: it.key } },
    h("button", { type: "button", class: "listing-photo", "aria-label": `Check ${it.title}`, onclick: () => inspect(it, list) },
      photo(it.image, "listing-img"),
      it.at && h("span", { class: "listing-age" }, timeAgo(it.at)),
      h("span", { class: "listing-chips" },
        profitChip(profitOf(it), it.currency),
        under > 0 && h("span", { class: "chip pos", title: "Compared with the median asking price in these results" }, `${under}% under`))),
    h("div", { class: "listing-body" },
      h("div", { class: "listing-price" }, h("strong", null, money(it.price, it.currency)),
        it.total > it.price && h("span", { title: "Including buyer protection" }, money(it.total, it.currency))),
      extLink(it.url, { class: "listing-title", onclick: open, onauxclick: open }, it.title),
      h("div", { class: "listing-meta" }, [it.brand, it.details].filter(Boolean).join(" · ")),
      h("div", { class: "listing-foot" },
        it.watches.length ? h("span", { title: it.watches.join(", ") }, it.watches.join(", ")) : h("span", null, it.seller && `@${it.seller}`),
        it.favourites > 0 && h("span", { class: "favs", title: plural(it.favourites, "favourite") }, icon("heart"), it.favourites))),
    h("div", { class: "listing-actions" },
      iconButton("bookmark", "Save to deals (s)", (e) => busy(e.currentTarget, () => saveDeal(it)), "save-btn"),
      iconButton("scale", "Check price and profit (c)", () => inspect(it, list)),
      it.seller && iconButton("mute", `Mute @${it.seller} (m)`, (e) => busy(e.currentTarget, () => muteSeller(it.seller))),
      iconButton("external", "Open on Vinted (o)", () => openListing(it))));
  markCard(card);
  return card;
}

/** Update a list in place so photos, focus and hover survive live updates. */
export function reconcile(box, items, cache, build) {
  const seen = new Set();
  let cursor = box.firstElementChild;
  for (const it of items) {
    seen.add(it.key);
    let el = cache.get(it.key);
    if (!el || el._item !== it || el._rev !== it.rev) {
      const next = build(it);
      next._item = it;
      next._rev = it.rev;
      if (el === cursor) cursor = cursor?.nextElementSibling ?? null;
      el?.remove();
      cache.set(it.key, next);
      el = next;
    }
    if (el === cursor) cursor = cursor.nextElementSibling;
    else box.insertBefore(el, cursor);
  }
  for (const [key, el] of cache) {
    if (seen.has(key)) continue;
    el.remove();
    cache.delete(key);
  }
}

// --- Inspector ---

let current = null;
let getList = () => [];
let edited = {};
let ladder = null;
let checkId = 0;
const compsCache = new Map();

const FILLER = new Set(["the", "a", "and", "with", "in", "for", "of", "size", "mens", "womens", "men", "women", "new", "very", "good", "condition", "rare", "bnwt", "bnwot", "uk", "eu", "us", "xs", "s", "m", "l", "xl", "xxl", "small", "medium", "large", "worn", "once", "genuine", "authentic"]);

/** Titles are too specific to search verbatim; brand plus the first few meaningful words finds real comparables. */
export function compsQuery(it) {
  const plain = (s) => s.toLowerCase().normalize("NFKD").replace(/[\u0300-\u036f'’]/g, "");
  const words = plain(it.title).split(/[^\p{L}\p{N}]+/u).filter((w) => w.length > 1 && !FILLER.has(w));
  const brand = plain(it.brand).split(/[^\p{L}\p{N}]+/u).filter(Boolean);
  return [...new Set([...brand, ...words.filter((w) => !brand.includes(w)).slice(0, 3)])].join(" ");
}

export function inspect(it, list) {
  if (list) getList = list;
  current = it;
  edited = {};
  ladder = null;
  markViewed(it);
  renderInspector();
  if (!$("inspector").open) {
    openDialog($("inspector"));
    $("inspector-item").querySelector("a")?.focus();
  }
  $("inspector").querySelector(".drawer-body").scrollTop = 0;
  checkComps(true).catch(fail);
}

export function stepInspector(delta) {
  const items = getList();
  const next = items[items.findIndex((i) => i.key === current?.key) + delta];
  if (next) inspect(next);
}

export const inspected = () => ($("inspector").open ? current : null);

const flip = () => {
  const pay = amountOf("flip-buy");
  const post = amountOf("flip-postage") ?? 0;
  const sell = amountOf("flip-sell");
  if (pay == null) return null;
  const cost = round2(pay + post);
  return { pay, post, sell, cost, profit: sell == null ? null : round2(sell - cost) };
};

export async function saveInspected() {
  const f = flip();
  await saveDeal(current, { sell: f?.sell ?? undefined, pay: f && (edited.buy || f.post > 0) ? f.cost : undefined });
}

function renderInspector() {
  const it = current;
  const items = getList();
  const index = items.findIndex((i) => i.key === it.key);
  $("btn-inspect-prev").disabled = index <= 0;
  $("btn-inspect-next").disabled = index < 0 || index >= items.length - 1;

  fill($("inspector-item"),
    h("div", { class: "inspect-head" },
      photo(it.image, "inspect-img"),
      h("div", null,
        h("h2", { id: "inspector-title" }, it.title),
        h("p", { class: "muted" }, [it.brand, it.details].filter(Boolean).join(" · ")),
        h("p", { class: "inspect-price" }, h("strong", null, money(it.price, it.currency)),
          it.total > it.price && h("span", { class: "muted" }, `${money(it.total, it.currency)} with buyer protection`)),
        h("p", { class: "muted" }, [
          it.seller && `@${it.seller}${it.business ? " (business)" : ""}`, it.market.toUpperCase(), it.photos > 0 && plural(it.photos, "photo"), it.favourites > 0 && plural(it.favourites, "favourite"), it.at && timeAgo(it.at, { long: true }),
        ].filter(Boolean).flatMap((part, i) => (i ? [" · ", part] : [part]))))),
    h("div", { class: "btn-row" },
      extLink(it.url, { class: "btn btn-primary" }, icon("external"), "Open on Vinted"),
      h("button", { type: "button", class: "btn", onclick: (e) => busy(e.currentTarget, saveInspected) }, icon("bookmark"), "Save deal"),
      iconButton("copy", "Copy link", () => copyText(safeURL(it.url) || "", "Link copied")),
      it.seller && iconButton("mute", `Mute @${it.seller}`, (e) => busy(e.currentTarget, () => muteSeller(it.seller)))));

  $("flip-buy").value = it.total.toFixed(2);
  $("flip-postage").value = postage() ? postage().toFixed(2) : "";
  $("flip-sell").value = it.resale != null ? it.resale.toFixed(2) : "";
  $("comps-q").value = compsQuery(it);
  renderFlip();
  loadLadder().catch(() => fill($("offer-ladder")));
}

function renderFlip() {
  const f = flip();
  const cur = current.currency;
  const box = $("flip-result");
  if (!f) fill(box, h("span", { class: "muted" }, "Enter what you'd pay."));
  else if (f.profit == null) fill(box, h("span", { class: "muted" }, `Break even at ${money(f.cost, cur)}. Add a selling price to see profit.`));
  else {
    const roi = f.cost > 0 ? Math.round((f.profit / f.cost) * 100) : null;
    fill(box,
      h("strong", { class: f.profit >= 0 ? "pos" : "neg" }, `${signedMoney(f.profit, cur)} profit`),
      h("span", { class: "muted" }, `${roi == null ? "" : `${roi}% return · `}break even at ${money(f.cost, cur)}`));
  }
  renderLadder();
}

async function loadLadder() {
  const it = current;
  fill($("offer-ladder"));
  if (it.price <= 0) return;
  const res = await api("/api/hub/offers/calculate", { method: "POST", body: { asking_price: it.price, favourites: it.favourites } });
  if (current !== it) return;
  ladder = [["Bold", res.aggressive_offer], ["Fair", res.fair_offer], ["Safe", res.conservative_offer]];
  renderLadder();
}

function renderLadder() {
  if (!ladder) return;
  const it = current;
  const f = flip();
  fill($("offer-ladder"), ...ladder.map(([name, offer]) => {
    // Buyer protection shrinks slightly with the price; keeping it fixed errs on the cautious side.
    const profit = f?.sell != null ? round2(f.sell - offer - (it.total - it.price) - f.post) : null;
    return h("button", { type: "button", class: "offer", title: "Copy amount", onclick: () => copyText(offer.toFixed(2), `Copied ${money(offer, it.currency)}`) },
      h("span", { class: "muted" }, name),
      h("strong", null, money(offer, it.currency)),
      h("span", { class: "muted" }, `${Math.round((1 - offer / it.price) * 100)}% off`),
      profit != null && h("span", { class: profit >= 0 ? "pos" : "neg" }, signedMoney(profit, it.currency)));
  }));
}

/** Prices of other live listings for a query, remembered for ten minutes. */
async function askingPrices(it, query) {
  const cacheKey = `${it.market}|${query}`;
  let hit = compsCache.get(cacheKey);
  if (!hit || Date.now() - hit.at > 600000) {
    const params = new URLSearchParams({ market: it.market, q: query, order: "relevance", per_page: "96" });
    hit = { at: Date.now(), items: (await api(`/api/search?${params}`)).items || [] };
    compsCache.set(cacheKey, hit);
    if (compsCache.size > 60) compsCache.delete(compsCache.keys().next().value);
  }
  return summarize(hit.items.filter((i) => i.item_id !== it.id && i.currency === it.currency).map((i) => Number(i.price)));
}

/** With broaden set, a suggested query that finds too little drops its last word and tries again. */
async function checkComps(broaden = false) {
  const it = current;
  const id = ++checkId;
  const box = $("comps-result");
  let words = $("comps-q").value.trim().split(/\s+/).filter(Boolean);
  if (!words.length) {
    fill(box);
    return;
  }
  fill(box, h("p", { class: "muted loading" }, "Checking live listings"));
  let stats;
  try {
    stats = await askingPrices(it, words.join(" "));
    while (broaden && (stats?.count ?? 0) < 5 && words.length > 2 && id === checkId) {
      words = words.slice(0, -1);
      stats = await askingPrices(it, words.join(" "));
    }
  } catch (err) {
    if (id === checkId) fill(box, h("p", { class: "muted" }, err.message));
    return;
  }
  if (id !== checkId || current !== it) return;
  const query = words.join(" ");
  if (broaden) $("comps-q").value = query;
  if (!stats || stats.count < 3) {
    fill(box, h("p", { class: "muted" }, "Not enough similar listings. Try fewer or broader words."));
    return;
  }
  const dearer = stats.sorted.filter((p) => p > it.price).length;
  const verdict = dearer === stats.count ? "The cheapest one listed" : `Cheaper than ${Math.floor((dearer / stats.count) * 100)}% of them`;
  const chart = h("div");
  fill(box,
    h("dl", { class: "comps" },
      ...[["Median", stats.median], ["Lowest", stats.low]].map(([k, v]) => h("div", null, h("dt", null, k), h("dd", null, money(v, it.currency)))),
      h("div", null, h("dt", null, "Middle half"), h("dd", null, `${money(stats.p25, it.currency, { whole: true })} – ${money(stats.p75, it.currency, { whole: true })}`))),
    chart,
    h("p", { class: "comps-note" }, `${verdict}. Based on ${plural(stats.count, "asking price")}, not sales.`),
    h("div", { class: "btn-row" },
      h("button", { type: "button", class: "link-btn", onclick: () => { $("flip-sell").value = stats.median.toFixed(2); renderFlip(); } }, "Sell at median"),
      h("button", { type: "button", class: "link-btn", onclick: () => { $("inspector").close(); emit("search", { q: query, market: it.market }); } }, "See listings")));
  priceHistogram(chart, stats, { currency: it.currency, marker: it.price });
}

export function initItems() {
  $("flip-buy").addEventListener("input", () => { edited.buy = true; renderFlip(); });
  $("flip-sell").addEventListener("input", renderFlip);
  $("flip-postage").addEventListener("input", () => {
    const n = parseAmount($("flip-postage").value);
    if (!Number.isNaN(n)) prefs.set("postage", n ?? 0);
    renderFlip();
  });
  $("flip-postage").addEventListener("change", () => emit("postage"));
  $("comps-form").addEventListener("submit", (e) => {
    e.preventDefault();
    checkComps().catch(fail);
  });
  $("btn-inspect-prev").addEventListener("click", () => stepInspector(-1));
  $("btn-inspect-next").addEventListener("click", () => stepInspector(1));
}

