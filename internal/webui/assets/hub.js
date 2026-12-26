// Everything after the match: search, deals, inventory, orders, inbox, analytics and tools.
import {
  $, ago, api, busy, cell, deleteButton, empty, emptyRow, extLink, fail, fill, h, icon, iconButton, money, moneyInput, openDialog, options,
  parseAmount, photo, plural, round2, safeURL, setOptions, shortDate, signedMoney, status, timeAgo, toast,
} from "./ui.js";
import { cash, currency, go, marketPairs, on, refreshState, store } from "./store.js";
import { priceHistogram, profitChart, summarize } from "./charts.js";
import * as bridge from "./bridge.js";
import { listingCard, setSaved, toItem } from "./items.js";
import { editWatch } from "./watches.js";

const { ext, vinted } = bridge;

const onSubmit = (id, run) => $(id).addEventListener("submit", (e) => {
  e.preventDefault();
  busy(e.submitter, run);
});

const onClick = (id, run) => $(id).addEventListener("click", (e) => busy(e.currentTarget, run));

const counts = () => refreshState().catch(() => {});

/** Filter buttons with counts. Returns a getter for the active value. */
function segments(id, defs, draw) {
  let active = defs[0][0];
  const buttons = defs.map(([value, label]) => {
    const count = h("span", { class: "count" });
    const btn = h("button", { type: "button", "aria-pressed": String(value === active), onclick: () => {
      active = value;
      buttons.forEach((b) => b.btn.setAttribute("aria-pressed", String(b.value === active)));
      draw();
    } }, label, count);
    return { value, btn, count };
  });
  $(id).replaceChildren(...buttons.map((b) => b.btn));
  return {
    get value() { return active; },
    count(fn) {
      for (const b of buttons) {
        const n = fn(b.value);
        b.count.textContent = n || "";
      }
    },
  };
}

const itemCell = (image, title, sub, url) =>
  cell("Item", { class: "col-item" }, h("div", { class: "item" }, photo(image, "thumb"),
    h("div", null, extLink(url, { class: "item-title", title }, title), h("small", null, sub))));

function statusSelect(label, pairs, value, onsave) {
  const select = h("select", { class: "cell-select", "aria-label": label, data: { value } }, options(pairs, value));
  select.addEventListener("change", () => onsave(select.value));
  return select;
}

const profitText = (value, cur) => (value == null ? "—" : h("strong", { class: value >= 0 ? "pos" : "neg" }, signedMoney(value, cur)));

// --- Search ---

const search = { params: null, items: [], page: 1, median: 0 };

function searchParams() {
  const value = (id) => $(id).value.trim();
  return {
    q: value("search-q"), market: $("search-market").value || "uk", order: $("search-order").value, per_page: $("search-per-page").value,
    price_from: value("search-price-from"), price_to: value("search-price-to"),
    status_ids: $("search-condition").value, color_ids: $("search-color").value, catalog_ids: $("search-category").value,
  };
}

async function fetchSearch(page) {
  const params = new URLSearchParams(Object.entries({ ...search.params, page: String(page) }).filter(([, v]) => v));
  return api(`/api/search?${params}`);
}

async function runSearch() {
  search.params = searchParams();
  search.page = 1;
  fill($("search-empty"), h("p", { class: "muted loading" }, "Searching"));
  fill($("search-results"));
  $("search-comps-bar").hidden = true;
  $("btn-search-more").hidden = true;
  try {
    const res = await fetchSearch(1);
    search.items = res.items.map((raw) => toItem(raw, res.market));
    drawSearch(res);
  } catch (err) {
    fill($("search-empty"), empty("Search didn't work", err.message));
  }
}

async function moreResults() {
  const res = await fetchSearch(++search.page);
  const known = new Set(search.items.map((i) => i.key));
  search.items.push(...res.items.map((raw) => toItem(raw, res.market)).filter((i) => !known.has(i.key)));
  drawSearch(res);
}

function drawSearch(res) {
  const items = search.items;
  const cur = items[0]?.currency || currency();
  const stats = summarize(items.filter((i) => i.currency === cur).map((i) => i.price));
  search.median = stats?.count >= 5 ? stats.median : 0;
  fill($("search-empty"), items.length ? "" : empty("No listings found", "Try fewer words or a wider price range."));
  fill($("search-results"), ...items.map((it) => listingCard(it, { median: search.median, list: () => search.items })));
  const pages = res.pagination?.total_pages || 0;
  $("btn-search-more").hidden = !res.items.length || (pages > 0 && search.page >= pages);

  const bar = $("search-comps-bar");
  bar.hidden = !search.median;
  if (!search.median) return;
  const chart = h("div", { class: "comps-chart" });
  fill(bar,
    h("dl", { class: "comps" },
      ...[["Median asking price", money(stats.median, cur)], ["Lowest", money(stats.low, cur)],
        ["Middle half", `${money(stats.p25, cur, { whole: true })} – ${money(stats.p75, cur, { whole: true })}`], ["Listings", stats.count.toLocaleString()],
      ].map(([k, v]) => h("div", null, h("dt", null, k), h("dd", null, v)))),
    chart);
  priceHistogram(chart, stats, { currency: cur });
}

function searchToWatch() {
  const p = searchParams();
  const ids = Object.fromEntries([["status", p.status_ids], ["color", p.color_ids], ["catalog", p.catalog_ids]].filter(([, v]) => v).map(([k, v]) => [k, [Number(v)]]));
  const query = { search_text: p.q || undefined, price_from: parseAmount(p.price_from) ?? undefined, price_to: parseAmount(p.price_to) ?? undefined, attribute_ids: Object.keys(ids).length ? ids : undefined };
  const narrow = Object.values(query).some((v) => v !== undefined);
  editWatch({
    name: `${p.q || "New"} ${p.market.toUpperCase()}`, market: p.market, mode: narrow ? "query" : "broad", per_page: 48, query: narrow ? query : undefined,
    resale_price: search.median ? round2(search.median) : undefined,
  });
}

function openSearch({ q, market }) {
  go("search");
  $("search-q").value = q;
  if (market) $("search-market").value = market;
  for (const id of ["search-price-from", "search-price-to", "search-condition", "search-color", "search-category"]) $(id).value = "";
  return runSearch();
}

// --- Deals ---

const DEAL_STATUS = [["watching", "Watching"], ["offered", "Offered"], ["bought", "Bought"], ["passed", "Passed"]];
let deals = [];
let dealFilter;

async function loadDeals() {
  deals = (await api("/api/hub/deals")).deals || [];
  setSaved(deals);
  drawDeals();
}

const patchDeal = async (deal, patch) => {
  await api(`/api/hub/deals/${deal.id}`, { method: "PATCH", body: patch }).catch(fail);
  await loadDeals();
  counts();
};

function drawDeals() {
  dealFilter.count((v) => (v === "open" ? deals.filter((d) => d.status === "watching" || d.status === "offered").length : deals.filter((d) => !v || d.status === v).length));
  const list = deals.filter((d) => (dealFilter.value === "open" ? d.status === "watching" || d.status === "offered" : !dealFilter.value || d.status === dealFilter.value));
  if (!list.length) {
    fill($("deals-body"), emptyRow(7, deals.length ? "No deals here" : "No saved deals", deals.length ? null : "Save a listing from Live or Search to track its price and profit."));
    return;
  }
  fill($("deals-body"), ...list.map((d) => {
    const listed = d.total_price || d.listed_price;
    return h("tr", null,
      itemCell(d.image_url, d.title, [d.brand, d.details, d.seller && `@${d.seller}`].filter(Boolean).join(" · "), d.url),
      cell("Listed", { class: "num", title: d.total_price ? `${money(d.listed_price, d.currency)} before buyer protection` : null }, money(listed, d.currency)),
      cell("You pay", { class: "num" }, moneyInput("What you'd pay", d.target_buy_price, { placeholder: listed.toFixed(2), onsave: (n) => patchDeal(d, n == null ? { clear_target_buy_price: true } : { target_buy_price: n }) })),
      cell("Sells for", { class: "num" }, moneyInput("Selling price", d.est_resale_price, { placeholder: "Add", onsave: (n) => patchDeal(d, n == null ? { clear_est_resale_price: true } : { est_resale_price: n }) })),
      cell("Est. profit", { class: "num" }, profitText(d.est_profit, d.currency), d.est_roi_percent != null && h("small", null, `${Math.round(d.est_roi_percent)}%`)),
      cell("Status", null, statusSelect("Deal status", DEAL_STATUS, d.status, (v) => patchDeal(d, { status: v }))),
      cell("", { class: "col-actions" }, h("div", { class: "row-actions" },
        d.inventory_id
          ? h("span", { class: "muted" }, "In stock")
          : h("button", { type: "button", class: "link-btn", title: "Add to inventory and mark as bought", onclick: (e) => busy(e.currentTarget, async () => {
            await api(`/api/hub/deals/${d.id}/promote`, { method: "POST", body: {} });
            toast(`Added to inventory`, { action: { label: "View", run: () => go("inventory") } });
            await loadDeals();
            counts();
          }) }, "Add to stock"),
        deleteButton("Delete deal", async () => {
          await api(`/api/hub/deals/${d.id}`, { method: "DELETE" });
          await loadDeals();
          counts();
        }))));
  }));
}

// --- Inventory ---

const STOCK_STATUS = [["draft", "Draft"], ["active", "Active"], ["sold", "Sold"], ["archived", "Archived"]];
let stock = [];
let stockFilter;

async function loadInventory() {
  stock = (await api("/api/hub/inventory")).items || [];
  drawInventory();
}

const patchStock = async (item, patch, message) => {
  try {
    await api(`/api/hub/inventory/${item.id}`, { method: "PATCH", body: patch });
    if (message) toast(message);
  } catch (err) {
    fail(err);
  }
  await loadInventory();
  counts();
};

const inStock = (item, filter) => {
  if (filter === "stock") return item.status === "active" || item.status === "draft";
  if (filter === "needs_review") return item.needs_review;
  return !filter || item.status === filter;
};

function drawInventory() {
  stockFilter.count((v) => stock.filter((i) => inStock(i, v)).length);
  const words = $("inv-search").value.toLowerCase().split(/\s+/).filter(Boolean);
  const list = stock.filter((i) => inStock(i, stockFilter.value) && words.every((w) => `${i.title} ${i.brand} ${i.category} ${i.sku} ${i.size}`.toLowerCase().includes(w)));
  if (!list.length) {
    fill($("inventory-body"), emptyRow(8, stock.length ? "No items here" : "No inventory yet", stock.length ? null : "Add an item, or sync your Vinted wardrobe with the browser extension."));
    return;
  }
  fill($("inventory-body"), ...list.map((i) => {
    const margin = i.buy_price != null ? round2((i.status === "sold" && i.sold_price != null ? i.sold_price : i.price) - i.buy_price) : null;
    const since = i.listed_at || i.created_at;
    const days = Math.floor((Date.now() - new Date(since)) / 86400000);
    return h("tr", null,
      itemCell(i.photos?.[0], i.title, [i.brand, i.size, i.sku].filter(Boolean).join(" · "), i.vinted_url),
      cell("Status", null, statusSelect("Item status", STOCK_STATUS, i.status, (v) => patchStock(i, { status: v }))),
      cell("Price", { class: "num" }, moneyInput("Price", i.price, { required: true, onsave: async (n) => {
        await patchStock(i, { price: n });
        if (i.vinted_item_id) toast(`Price saved in the hub`, { action: { label: "Update on Vinted", run: () => pushPrice({ ...i, price: n }).catch(fail) } });
      } })),
      cell("Cost", { class: "num" }, h("span", { class: i.needs_review && i.buy_price == null ? "needs" : "" }, moneyInput("Cost", i.buy_price, { placeholder: "Add", onsave: (n) => patchStock(i, n == null ? { clear_buy_price: true } : { buy_price: n }) }))),
      cell("Margin", { class: "num" }, profitText(margin, i.currency)),
      cell("Views", { class: "num", title: plural(i.favourites || 0, "favourite") }, (i.views || 0).toLocaleString(), i.favourites > 0 && h("small", { class: "favs" }, icon("heart"), i.favourites)),
      cell("Listed", { class: `num${i.status === "active" && days >= 30 ? " warn-text" : ""}`, title: i.status === "draft" ? null : new Date(since).toLocaleDateString() }, i.status === "draft" ? "—" : ago(since)),
      cell("", { class: "col-actions" }, h("div", { class: "row-actions" },
        i.status !== "sold" && h("button", { type: "button", class: "link-btn", onclick: () => editOrder(i) }, "Sell"),
        iconButton("edit", `Edit ${i.title}`, () => editStock(i)),
        deleteButton(`Delete ${i.title}`, async () => {
          await api(`/api/hub/inventory/${i.id}`, { method: "DELETE" });
          await loadInventory();
          counts();
        }))));
  }));
}

function editStock(i = {}) {
  $("inventory-form").reset();
  $("inventory-form-title").textContent = i.id ? "Edit item" : "Add item";
  $("inv-id").value = i.id || "";
  for (const [id, key] of [["inv-title", "title"], ["inv-brand", "brand"], ["inv-category", "category"], ["inv-price", "price"], ["inv-buy-price", "buy_price"], ["inv-size", "size"], ["inv-sku", "sku"], ["inv-notes", "notes"]]) {
    $(id).value = i[key] ?? "";
  }
  if (i.condition) $("inv-condition").value = i.condition;
  $("inv-status").value = i.status || "draft";
  openDialog($("inventory-drawer"));
}

async function saveStock() {
  const id = $("inv-id").value;
  const cost = parseAmount($("inv-buy-price").value);
  const text = (field) => $(field).value.trim();
  const body = {
    title: text("inv-title"), brand: text("inv-brand"), category: text("inv-category"), price: Number($("inv-price").value), condition: $("inv-condition").value,
    size: text("inv-size"), sku: text("inv-sku"), status: $("inv-status").value, notes: text("inv-notes"),
    ...(cost != null ? { buy_price: cost } : id ? { clear_buy_price: true } : {}),
  };
  await api(id ? `/api/hub/inventory/${id}` : "/api/hub/inventory", { method: id ? "PATCH" : "POST", body: id ? body : { ...body, currency: currency() } });
  $("inventory-drawer").close();
  toast(id ? "Item saved" : "Item added");
  await loadInventory();
  counts();
}

async function pushPrice(item) {
  const payload = { item_id: item.vinted_item_id, price: item.price, currency: item.currency || currency() };
  if (!ext.ready) {
    await queueAction("update_price", payload);
    return;
  }
  await bridge.updateListing(item.vinted_item_id, { price: Number(item.price) });
  toast(`Vinted price is now ${money(item.price, item.currency)}`);
}

async function syncWardrobe() {
  const uid = encodeURIComponent(await bridge.currentUserId());
  const items = [];
  for (let page = 1; page <= 5; page++) {
    let res;
    try {
      res = await vinted("GET", `/api/v2/wardrobe/${uid}/items?page=${page}&per_page=96&order=relevance`);
    } catch {
      // Some markets still serve the older catalogue route.
      res = await vinted("GET", `/api/v2/catalog/items?user_ids[]=${uid}&page=${page}&per_page=96`);
    }
    const batch = res.data?.items || [];
    for (const it of batch) {
      const image = it.photo?.url || it.photos?.[0]?.url;
      const path = it.url || (it.id ? `/items/${it.id}` : "");
      items.push({
        vinted_item_id: String(it.id || ""), title: it.title || "", price: bridge.amount(it.price), currency: bridge.currencyOf(it.price, it.currency),
        brand: it.brand_title || it.brand || it.item_box?.first_line || "", size: it.size_title || it.size || "",
        vinted_url: path.startsWith("http") ? path : `${res.baseUrl || "https://www.vinted.co.uk"}${path}`, market: res.market || "uk",
        views: Number(it.view_count || 0), favourites: Number(it.favourite_count || 0), status: it.is_closed ? "sold" : "active", photos: image ? [image] : [],
      });
    }
    if (batch.length < 96) break;
  }
  const { summary = {} } = await api("/api/hub/sync/wardrobe", { method: "POST", body: { items } });
  toast(`Synced ${plural(summary.total || 0, "listing")}, ${summary.created || 0} new`);
  await loadInventory();
  counts();
}

// --- Orders ---

const ORDER_STATUS = [["pending_shipment", "To ship"], ["shipped", "Shipped"], ["delivered", "Delivered"], ["completed", "Completed"], ["cancelled", "Cancelled"]];
let orders = [];
let orderFilter;

async function loadOrders() {
  orders = (await api("/api/hub/orders")).orders || [];
  drawOrders();
}

const patchOrder = async (order, patch) => {
  await api(`/api/hub/orders/${order.id}`, { method: "PATCH", body: patch }).catch(fail);
  await loadOrders();
  counts();
};

const orderMatches = (o, filter) => (filter === "moving" ? o.status === "shipped" || o.status === "delivered" : !filter || o.status === filter);

function drawOrders() {
  orderFilter.count((v) => orders.filter((o) => orderMatches(o, v)).length);
  const list = orders.filter((o) => orderMatches(o, orderFilter.value));
  if (!list.length) {
    fill($("orders-body"), emptyRow(9, orders.length ? "No orders here" : "No sales yet", orders.length ? null : "Record a sale, or sync them from Vinted with the browser extension."));
    return;
  }
  fill($("orders-body"), ...list.map((o) => h("tr", null,
    itemCell(o.item_photo, o.item_title, [o.buyer_username ? `@${o.buyer_username}` : o.buyer_name, o.platform_order_id && `#${o.platform_order_id}`].filter(Boolean).join(" · ")),
    cell("Date", { class: "num", title: new Date(o.created_at).toLocaleString() }, shortDate(o.created_at)),
    cell("Sale", { class: "num" }, money(o.sale_price, o.currency)),
    cell("Postage", { class: "num" }, moneyInput("Postage you paid", o.shipping_cost || null, { placeholder: "0", onsave: (n) => patchOrder(o, { shipping_cost: n ?? 0 }) })),
    cell("Cost", { class: "num" }, moneyInput("Cost", o.buy_price_at_sale, { placeholder: "Add", onsave: (n) => patchOrder(o, n == null ? { clear_buy_price_at_sale: true } : { buy_price_at_sale: n }) })),
    cell("Profit", { class: "num" }, profitText(o.profit, o.currency)),
    cell("Status", null, statusSelect("Order status", ORDER_STATUS, o.status, (v) => patchOrder(o, { status: v }))),
    cell("Tracking", null, o.label_url
      ? h("button", { type: "button", class: "link-btn", onclick: (e) => busy(e.currentTarget, () => openLabel(o.label_url)) }, "Label")
      : trackingInput(o)),
    cell("", { class: "col-actions" }, h("div", { class: "row-actions" }, deleteButton("Delete order", async () => {
      await api(`/api/hub/orders/${o.id}`, { method: "DELETE" });
      await loadOrders();
      counts();
    }))))));
}

function trackingInput(o) {
  const input = h("input", { type: "text", class: "cell-input left", "aria-label": "Tracking number", placeholder: "Add", value: o.tracking_number || "" });
  input.addEventListener("keydown", (e) => e.key === "Enter" && input.blur());
  input.addEventListener("change", () => patchOrder(o, { tracking_number: input.value.trim() }));
  return input;
}

function editOrder(item) {
  $("order-form").reset();
  $("ord-inventory-id").value = item?.id || "";
  $("ord-title").value = item?.title || "";
  $("ord-sale-price").value = item?.price ?? "";
  $("ord-buy-price").value = item?.buy_price ?? "";
  $("ord-title").readOnly = Boolean(item);
  openDialog($("order-drawer"));
  $(item ? "ord-sale-price" : "ord-title").focus();
}

async function saveOrder() {
  const item = stock.find((i) => String(i.id) === $("ord-inventory-id").value);
  await api("/api/hub/orders", {
    method: "POST",
    body: {
      inventory_item_id: item?.id, item_photo: item?.photos?.[0], market: item?.market, currency: item?.currency || currency(),
      item_title: $("ord-title").value.trim(), buyer_username: $("ord-buyer").value.trim(), sale_price: Number($("ord-sale-price").value),
      buy_price_at_sale: parseAmount($("ord-buy-price").value) ?? undefined, shipping_cost: Number($("ord-shipping").value || 0),
      status: $("ord-status").value, tracking_number: $("ord-tracking").value.trim(),
    },
  });
  $("order-drawer").close();
  toast("Sale recorded", item && { action: { label: "View", run: () => go("orders") } });
  await Promise.all([loadOrders(), loadInventory()]);
  counts();
}

async function syncOrders() {
  const synced = [];
  for (let page = 1; page <= 3; page++) {
    const res = await vinted("GET", `/api/v2/my_orders?type=sold&page=${page}&per_page=20`);
    const batch = res.data?.my_orders || [];
    for (const o of batch) {
      const txn = o.transaction_id || o.id;
      const price = o.price || o.total_amount_without_tax || {};
      synced.push({
        platform_order_id: txn ? String(txn) : "", vinted_item_id: o.item?.id ? String(o.item.id) : "", item_title: o.title || o.item?.title || `Order #${txn}`,
        item_photo: o.photo?.url || o.item?.photos?.[0]?.url || "", market: res.market || "uk", buyer_username: o.buyer?.login || "",
        buyer_name: o.buyer?.real_name || o.buyer?.login || "", sale_price: bridge.amount(price), currency: bridge.currencyOf(price, o.currency),
        status: o.status || "completed", created_at: isoDate(o.date || o.created_at),
      });
    }
    if (batch.length < 20) break;
  }
  const { summary = {} } = await api("/api/hub/sync/orders", { method: "POST", body: { orders: synced } });
  toast(`Synced ${plural(summary.total || 0, "sale")}, ${summary.created || 0} new`);
  await loadOrders();
  counts();
}

/** Vinted sends ISO strings, seconds or milliseconds depending on the endpoint. */
function isoDate(raw) {
  if (raw == null || raw === "") return undefined;
  const n = Number(raw);
  const date = new Date(Number.isFinite(n) ? (n < 1e12 ? n * 1000 : n) : String(raw).trim());
  return Number.isNaN(date.getTime()) ? undefined : date.toISOString();
}

/** The server only approves label URLs on known carrier and Vinted hosts. */
async function openLabel(url) {
  const res = await api("/api/hub/shipping/validate-label", { method: "POST", body: { url } });
  if (res.trusted && safeURL(res.url)) window.open(safeURL(res.url), "_blank", "noopener,noreferrer");
}

async function loadLabels() {
  const list = $("pending-labels-list");
  const res = await vinted("GET", "/api/v2/my_orders?type=sold&status=current&page=1&per_page=20");
  const waiting = res.data?.my_orders || [];
  $("pending-labels-panel").hidden = false;
  if (!waiting.length) {
    fill(list, empty("Nothing waiting to ship"));
    return;
  }
  fill(list, h("p", { class: "muted loading" }, "Looking up labels"));
  const rows = [];
  for (const o of waiting) {
    const txn = o.transaction_id || o.id;
    let shipment = null;
    let url = "";
    try {
      shipment = txn && (await vinted("GET", `/api/v2/transactions/${encodeURIComponent(txn)}`)).data?.transaction?.shipment?.id;
      if (shipment) url = await bridge.labelURL(shipment);
    } catch {
      // No label has been generated yet.
    }
    rows.push(h("div", { class: "row" },
      h("div", { class: "row-main" }, h("strong", null, o.title || o.item?.title || `Order #${txn}`), h("small", null, [o.buyer?.login && `@${o.buyer.login}`, `#${txn}`].filter(Boolean).join(" · "))),
      h("div", { class: "row-actions" }, labelButton(txn, shipment, url))));
  }
  fill(list, ...rows);
}

function labelButton(txn, shipment, url) {
  let label = url;
  const btn = h("button", { type: "button", class: "btn", onclick: () => busy(btn, async () => {
    if (!label) {
      await bridge.generateLabel(txn);
      if (shipment) {
        await new Promise((resolve) => setTimeout(resolve, 1500));
        label = await bridge.labelURL(shipment);
      }
      if (!label) {
        toast("Label requested. Vinted can take a minute, so check again shortly.");
        return;
      }
      btn.textContent = "Open label";
    }
    await openLabel(label);
  }) }, url ? "Open label" : "Create label");
  return btn;
}

// --- Inbox, offers, reviews ---

let thread = null;

function showView(view) {
  for (const btn of $("comms-views").children) btn.setAttribute("aria-pressed", String(btn.dataset.view === view));
  for (const el of document.querySelectorAll("[data-comms]")) el.hidden = el.dataset.comms !== view;
}

const needsExtension = (what) => empty(`${what} come from your Vinted tab`, "Connect the browser extension to load them.",
  h("button", { type: "button", class: "btn", onclick: () => go("extension") }, "Set up extension"));

async function loadInbox() {
  const list = $("inbox-list");
  fill(list, h("p", { class: "muted loading" }, "Loading messages"));
  let conversations;
  try {
    conversations = (await vinted("GET", "/api/v2/inbox?page=1&per_page=20")).data?.conversations || [];
  } catch (err) {
    fill(list, ext.ready ? empty("Couldn't load messages", err.message) : needsExtension("Messages"));
    return;
  }
  fill(list, ...(conversations.length ? conversations.map((c) => {
    const who = c.opposite_user?.login || "unknown";
    return h("button", { type: "button", class: "row row-main conversation", data: { id: c.id }, onclick: (e) => busy(e.currentTarget, () => openThread(c.id, who)) },
      h("strong", null, `@${who}`, c.unread && h("span", { class: "dot on", title: "Unread" })),
      h("small", null, c.description || c.last_message?.body || c.item?.title || `Conversation ${c.id}`));
  }) : [empty("No messages")]));
}

async function openThread(id, who) {
  const res = await vinted("GET", `/api/v2/conversations/${encodeURIComponent(id)}?page=1&per_page=30`);
  const convo = res.data?.conversation || {};
  thread = { id, who };
  $("thread-title").textContent = `@${who}`;
  $("thread-panel").hidden = false;
  document.querySelectorAll(".conversation").forEach((el) => el.classList.toggle("on", el.dataset.id === String(id)));

  const mine = String(ext.session?.user_id || "");
  const messages = convo.messages || res.data?.messages || [];
  fill($("thread-messages"), ...(messages.length ? messages.map((m) => {
    const sender = String(m.entity?.user_id || m.user?.id || "");
    const body = m.entity?.body || m.body || m.text;
    return h("p", { class: `bubble${mine && sender === mine ? " me" : ""}${body ? "" : " system"}` }, body || "Order update");
  }) : [empty("No messages in this conversation")]));
  $("thread-messages").scrollTop = $("thread-messages").scrollHeight;
  drawOffer(convo);
}

function drawOffer(convo) {
  const bar = $("thread-offer-bar");
  const txn = convo.transaction;
  bar.hidden = !txn?.id;
  if (!txn?.id) return;
  const price = txn.offer?.price ?? txn.price;
  const offer = bridge.amount(price);
  const cur = bridge.currencyOf(price);
  const asking = bridge.amount(convo.item?.price);
  const reload = () => openThread(thread.id, thread.who);
  const action = (label, cls, run, done) => h("button", { type: "button", class: `btn ${cls}`, onclick: (e) => busy(e.currentTarget, async () => {
    await run();
    toast(done);
    await reload();
  }) }, label);
  const counter = h("input", { type: "text", inputmode: "decimal", class: "input-short", "aria-label": "Counter-offer", placeholder: "Counter",
    value: asking && offer ? round2((asking + offer) / 2).toFixed(2) : "" });
  fill(bar,
    h("span", null, offer ? h("strong", null, `${money(offer, cur)} offer`) : `Order #${txn.id}`, asking > 0 && h("span", { class: "muted" }, ` on ${money(asking, cur)}`)),
    action("Accept", "btn-primary", () => bridge.acceptOffer(txn.id), "Offer accepted"),
    action("Decline", "", () => bridge.rejectOffer(txn.id), "Offer declined"),
    counter,
    action("Send counter", "", () => {
      const n = parseAmount(counter.value);
      if (!n) throw new Error("Enter a counter-offer price");
      return bridge.sendOffer(txn.id, n, cur);
    }, "Counter-offer sent"),
    asking > 0 && offer > 0 && h("button", { type: "button", class: "link-btn", onclick: () => {
      showView("offers");
      $("eval-asking").value = asking;
      $("eval-offer").value = offer;
      $("offer-eval-form").requestSubmit();
    } }, "Should I accept?"));
}

async function loadReviews() {
  const list = $("reviews-list");
  fill(list, h("p", { class: "muted loading" }, "Loading reviews"));
  let reviews;
  try {
    const uid = encodeURIComponent(await bridge.currentUserId());
    const res = await vinted("GET", `/api/v2/user_feedbacks?user_id=${uid}&page=1&per_page=20&by=all`);
    reviews = res.data?.user_feedbacks || res.data?.feedbacks || (Array.isArray(res.data) ? res.data : []);
    vinted("GET", `/api/v2/user_feedbacks/summary?user_id=${uid}`).then((r) => {
      const s = r.data?.user_feedback_summary || r.data?.user_feedbacks_summary || r.data || {};
      if (s.feedback_count != null) $("reviews-summary-bar").textContent = `${plural(s.feedback_count, "review")}${s.feedback_rating != null ? `, ${s.feedback_rating} average` : ""}`;
    }).catch(() => {});
  } catch (err) {
    fill(list, ext.ready ? empty("Couldn't load reviews", err.message) : needsExtension("Reviews"));
    return;
  }
  fill(list, ...(reviews.length ? reviews.map((r) => {
    const reply = (typeof r.comment === "object" ? r.comment?.comment : r.comment) || r.reply || r.seller_reply || "";
    const rating = Math.round(Number(r.rating ?? r.stars ?? 5));
    const input = h("input", { type: "text", "aria-label": "Reply", value: "Thank you for your order!" });
    return h("div", { class: "row review" },
      h("div", { class: "row-main" },
        h("strong", null, `@${r.user?.login || r.localized_from || r.user_id || "buyer"}`, h("span", { class: "stars", title: `${rating} of 5` }, "★".repeat(rating))),
        h("p", null, r.feedback || r.localized_feedback || r.body || r.text || "No comment"),
        h("small", null, reply ? `You replied: ${reply}` : r.item_title || r.item?.title || "")),
      !reply && h("form", { class: "inline-form bare", onsubmit: (e) => {
        e.preventDefault();
        busy(e.submitter, async () => {
          if (!input.value.trim()) return;
          await bridge.replyToReview(r.id, input.value.trim());
          toast("Reply posted");
          await loadReviews();
        });
      } }, input, h("button", { type: "submit", class: "btn" }, "Reply")));
  }) : [empty("No reviews yet")]));
}

let offerSettings = {};

async function loadOfferSettings() {
  offerSettings = await api("/api/hub/offers/settings");
  const s = offerSettings;
  $("os-disc-min").value = s.discount_min;
  $("os-disc-max").value = s.discount_max;
  $("os-max-price").value = s.max_price ?? "";
  $("os-accept-pct").value = s.auto_accept_min_percent;
  $("os-accept-enabled").checked = s.auto_accept_enabled;
  $("os-currency").value = s.default_currency;
}

async function saveOfferSettings() {
  await api("/api/hub/offers/settings", {
    method: "PUT",
    body: {
      ...offerSettings, discount_min: Number($("os-disc-min").value), discount_max: Number($("os-disc-max").value), max_price: parseAmount($("os-max-price").value),
      auto_accept_min_percent: Number($("os-accept-pct").value), auto_accept_enabled: $("os-accept-enabled").checked,
      default_currency: $("os-currency").value.trim().toUpperCase(),
    },
  });
  toast("Offer rules saved");
  await Promise.all([loadOfferSettings(), counts()]);
}

async function evaluateOffer() {
  const offer = Number($("eval-offer").value);
  const res = await api("/api/hub/offers/evaluate", {
    method: "POST", body: { asking_price: Number($("eval-asking").value), offer_price: offer, item_min_accept_price: parseAmount($("eval-min-price").value) ?? undefined },
  });
  // The rule may be switched off, but the floor it would use still answers the question.
  const accept = offer >= res.min_acceptable_price;
  $("offer-eval-result").hidden = false;
  fill($("offer-eval-result"),
    h("strong", { class: accept ? "pos" : "" }, accept ? "Accept" : `Counter at ${cash(res.suggested_counter)}`),
    h("p", { class: "muted" }, `${Math.round(res.offer_percent)}% of your price. Your floor is ${cash(res.min_acceptable_price)}.`));
}

async function calculateOffer() {
  const resale = parseAmount($("calc-resale").value);
  const res = await api("/api/hub/offers/calculate", {
    method: "POST",
    body: { asking_price: Number($("calc-asking").value), est_resale_price: resale ?? undefined, listing_age_days: Number($("calc-age").value || 0), favourites: Number($("calc-favs").value || 0) },
  });
  $("offer-calc-result").hidden = false;
  fill($("offer-calc-result"),
    h("strong", null, `Offer ${cash(res.recommended_offer)}`),
    h("p", { class: "muted" }, `${Math.round(res.discount_percent)}% off. ${res.reasoning}.`),
    h("p", { class: "muted" }, `Bold ${cash(res.aggressive_offer)} · Fair ${cash(res.fair_offer)} · Safe ${cash(res.conservative_offer)}`),
    res.est_profit != null && h("p", null, profitText(res.est_profit, currency()), " before buyer protection and postage"));
}

// --- Analytics ---

let period = 30;

/** Daily bars stop being readable past a month, so longer periods group by week or month. */
function bucket(daily) {
  if (period <= 31) {
    return daily.map((d) => ({ ...d, label: shortDate(`${d.date}T12:00`), full: new Date(`${d.date}T12:00`).toLocaleDateString(undefined, { weekday: "short", day: "numeric", month: "short" }) }));
  }
  const groups = new Map();
  for (const d of daily) {
    const date = new Date(`${d.date}T12:00`);
    if (period <= 90) date.setDate(date.getDate() - ((date.getDay() + 6) % 7));
    else date.setDate(1);
    const key = date.toDateString();
    const name = period <= 90 ? shortDate(date) : date.toLocaleDateString(undefined, { month: "short" });
    const g = groups.get(key) || { label: name, full: period <= 90 ? `Week of ${name}` : date.toLocaleDateString(undefined, { month: "long", year: "numeric" }), revenue: 0, profit: 0, sales: 0 };
    g.revenue += d.revenue;
    g.profit += d.profit;
    g.sales += d.sales;
    groups.set(key, g);
  }
  return [...groups.values()];
}

const meter = (label, value, share, detail) => h("div", { class: "meter" },
  h("span", null, label), h("span", { class: "num" }, value, detail && h("small", null, detail)), h("div", { class: "meter-track" }, h("i", { vars: { w: `${Math.min(100, Math.max(0, share))}%` } })));

async function loadAnalytics() {
  const { seller: s, monitor: m } = await api(`/api/hub/analytics?days=${period}`);
  const cur = s.currency;
  $("analytics-notice").hidden = !s.other_currency_orders;
  $("analytics-notice").textContent = `Showing ${cur} only. ${plural(s.other_currency_orders, "order")} in other currencies ${s.other_currency_orders === 1 ? "isn't" : "aren't"} included.`;

  fill($("analytics-kpis"), ...[
    ["Profit", money(s.total_profit, cur), s.sales_count ? `${Math.round(s.roi_percent)}% return on cost` : "no sales yet"],
    ["Revenue", money(s.revenue, cur), plural(s.sales_count, "sale")],
    ["Average profit", s.sales_count ? money(s.avg_profit_per_sale, cur) : "—", s.orders_missing_cost ? `${plural(s.orders_missing_cost, "sale")} missing a cost` : "per sale"],
    ["Stock value", money(s.inventory_list_value, cur), `${plural(s.active_inventory, "item")}, ${money(s.inventory_cost_basis, cur, { whole: true })} cost`],
    ["Sell-through", `${Math.round(s.sell_through_rate)}%`, `${s.sold_items} sold`],
  ].map(([label, value, sub]) => h("div", { class: "stat" }, h("span", null, label), h("strong", null, value), h("small", null, sub))));

  const points = bucket(s.daily || []);
  if (s.sales_count) profitChart($("analytics-chart"), points, cur);
  else fill($("analytics-chart"), empty("No sales in this period"));
  fill($("analytics-chart-table"), h("table", { class: "table" },
    h("thead", null, h("tr", null, h("th", null, "Period"), h("th", { class: "num" }, "Sales"), h("th", { class: "num" }, "Revenue"), h("th", { class: "num" }, "Profit"))),
    h("tbody", null, points.map((p) => h("tr", null, h("td", null, p.full), h("td", { class: "num" }, p.sales), h("td", { class: "num" }, money(p.revenue, cur)), h("td", { class: "num" }, money(p.profit, cur)))))));

  const aging = s.aging || [];
  const oldest = Math.max(1, ...aging.map((a) => a.count));
  const stale = aging.filter((a) => a.min_days >= 60).reduce((sum, a) => sum + a.list_value, 0);
  $("aging-summary").textContent = stale > 0 ? `${money(stale, cur, { whole: true })} listed for over 60 days` : "";
  fill($("analytics-aging"), ...(aging.some((a) => a.count) ? aging.map((a) => meter(a.label, plural(a.count, "item"), (a.count / oldest) * 100, money(a.list_value, cur, { whole: true }))) : [empty("No active stock")]));

  const categories = (s.categories || []).slice(0, 8);
  fill($("analytics-categories"), ...(categories.length ? categories.map((c) => meter(c.category, `${Math.round(c.sell_through_rate)}%`, c.sell_through_rate, `${c.sold} of ${c.total}`)) : [empty("No inventory yet")]));

  const matches = m.matches_by_watch || {};
  const byWatch = new Map((s.watches || []).map((w) => [w.watch, w]));
  for (const name of Object.keys(matches)) if (!byWatch.has(name)) byWatch.set(name, { watch: name, saved: 0, bought: 0, est_profit: 0 });
  const watchRows = [...byWatch.values()].sort((a, b) => b.est_profit - a.est_profit || (matches[b.watch] || 0) - (matches[a.watch] || 0)).slice(0, 10);
  fill($("analytics-watches"), ...(watchRows.length ? watchRows.map((w) => h("tr", null,
    h("td", { class: "clip" }, w.watch || "Search"), h("td", { class: "num" }, (matches[w.watch] || 0).toLocaleString()), h("td", { class: "num" }, w.saved), h("td", { class: "num" }, w.bought),
    h("td", { class: "num" }, w.est_profit ? profitText(w.est_profit, cur) : "—"))) : [emptyRow(5, "No matches yet")]));

  const top = s.top_by_views || [];
  fill($("analytics-top-items"), ...(top.length ? top.map((t) => h("tr", null, h("td", { class: "clip" }, extLink(t.vinted_url, null, t.title)), h("td", { class: "num" }, t.views.toLocaleString()), h("td", { class: "num" }, t.favourites.toLocaleString()))) : [emptyRow(3, "No active listings")]));
}

// --- Tools ---

function drawExtension() {
  const session = ext.session || {};
  const linked = Boolean(session.connected);
  const [kind, title, sub] = ext.ready
    ? linked ? ["ok", `@${session.username || "connected"}`, `${(session.market || "").toUpperCase()} · extension active`] : ["warn", "Extension ready", "Connect your account"]
    : linked ? ["idle", `@${session.username || "account"}`, "Extension not active here"] : ["idle", "Extension", "Not set up"];
  $("sidebar-ext-dot").className = `dot ${kind}`;
  $("sidebar-ext-title").textContent = title;
  $("sidebar-ext-sub").textContent = sub;
  $("ext-status-pill").className = `status status-${kind}`;
  $("ext-status-pill").textContent = ext.ready ? (linked ? "Connected" : "Ready") : "Not detected";
  $("ext-installed-ver").textContent = ext.version || session.extension_version || "—";
  $("ext-account-user").textContent = linked ? `@${session.username || "unknown"}` : "Not connected";
  $("ext-account-origin").textContent = session.base_url ? new URL(session.base_url).host : "—";
  $("ext-steps").hidden = ext.ready;
  $("btn-ext-disconnect").hidden = !linked;
  $("btn-ext-sync").textContent = linked ? "Refresh account" : "Connect account";
}

const ACTIONS = {
  update_price: (p) => `Set item ${p.item_id} to ${money(p.price, p.currency)}`, send_offer: (p) => `Offer ${money(p.offer_price, p.currency)} on ${p.title || `order ${p.transaction_id}`}`,
  send_message: () => "Send a message", reply_review: () => "Reply to a review", accept_offer: (p) => `Accept offer ${p.transaction_id}`,
  reject_offer: (p) => `Decline offer ${p.transaction_id}`, generate_label: (p) => `Create label for order ${p.transaction_id}`, delete_listing: (p) => `Delete listing ${p.item_id}`,
};

async function queueAction(action, payload) {
  await api("/api/hub/queue", { method: "POST", body: { action, payload } });
  toast("Queued until the extension is connected", { action: { label: "View", run: () => go("extension") } });
  await loadQueue();
  counts();
}

const QUEUE_STATUS = { pending: ["idle", "Waiting"], completed: ["ok", "Done"], failed: ["err", "Failed"] };

/** Drafts come from watches and agents. They only run once approved here. */
function draftButtons(q) {
  const update = (state, message) => (e) => busy(e.currentTarget, async () => {
    await api(`/api/hub/queue/${q.id}`, { method: "PATCH", body: { status: state } });
    toast(message);
    await loadQueue();
    counts();
  });
  if (!q.missing?.length) return [h("button", { type: "button", class: "link-btn", onclick: update("pending", "Approved. Use Run all to send it.") }, "Approve")];
  // Vinted only takes offers inside a conversation, so a new listing's offer is sent by hand.
  return [
    safeURL(q.payload?.url) && extLink(q.payload.url, { class: "link-btn" }, "Open listing"),
    h("button", { type: "button", class: "link-btn", onclick: update("completed", "Marked as done") }, "Mark done"),
  ];
}

function queueNote(q) {
  const p = q.payload || {};
  if (q.error) return q.error;
  if (q.status !== "draft") return timeAgo(q.created_at, { long: true });
  const from = q.source === "agent" ? "Drafted by an agent" : p.watch ? `Drafted by ${p.watch}` : "Draft";
  return [`${from}, ${ago(q.created_at, { long: true })}`, p.est_profit != null && `about ${money(p.est_profit, p.currency)} profit`].filter(Boolean).join(", ");
}

async function loadQueue() {
  const { items = [], stats = {} } = await api("/api/hub/queue");
  $("btn-drain-queue").hidden = !stats.pending;
  const list = [...items.filter((q) => q.status === "draft").reverse(), ...items.filter((q) => q.status !== "draft")];
  fill($("queue-list"), ...(list.length ? list.map((q) => h("div", { class: "row" },
    h("div", { class: "row-main" }, h("strong", null, ACTIONS[q.action]?.(q.payload || {}) || q.action), h("small", null, queueNote(q))),
    q.status === "draft"
      ? h("div", { class: "row-actions" }, ...draftButtons(q))
      : status(...(QUEUE_STATUS[q.status] || ["idle", q.status])),
    deleteButton("Remove action", async () => {
      await api(`/api/hub/queue/${q.id}`, { method: "DELETE" });
      await loadQueue();
      counts();
    }))) : [empty("Nothing queued", "Drafted offers, and price changes made without the extension, wait here.")]));
}

async function drainQueue() {
  const { items = [] } = await api("/api/hub/queue?status=pending");
  let done = 0;
  for (const q of items) {
    let patch = { status: "completed" };
    try {
      await bridge.tabStatus(); // Fails fast when the extension is missing, leaving the action queued.
    } catch (err) {
      fail(err);
      break;
    }
    try {
      await bridge.runQueued(q);
      done++;
    } catch (err) {
      patch = { status: "failed", error: err.message };
    }
    await api(`/api/hub/queue/${q.id}`, { method: "PATCH", body: patch });
  }
  if (items.length) toast(`${done} of ${plural(items.length, "action")} completed`, { kind: done === items.length ? "ok" : "err" });
  await loadQueue();
  counts();
}

function drawReference(ref) {
  setOptions($("search-condition"), [["", "Any condition"], ...ref.conditions.map((c) => [String(c.id), c.label])]);
  setOptions($("search-color"), [["", "Any colour"], ...ref.colors.map((c) => [String(c.id), c.label])]);
  setOptions($("search-category"), [["", "Any category"], ...ref.categories.map((c) => [String(c.catalog_id), c.normalized])]);
  fill($("category-options"), ...ref.categories.map((c) => h("option", { value: c.normalized })));
  fill($("categories-list"), ...ref.categories.map((c) => h("div", { class: "row slim" },
    h("div", { class: "row-main" }, h("span", null, c.normalized)), h("span", { class: "muted num" }, c.catalog_id),
    deleteButton(`Delete ${c.normalized}`, async () => {
      await api(`/api/hub/categories?normalized=${encodeURIComponent(c.normalized)}`, { method: "DELETE" });
      await loadReferenceData();
    }))));
  fill($("api-reference-body"), ...ref.api_reference.map((r) => h("tr", null, h("td", null, r.category), h("td", null, h("code", null, r.endpoint)), h("td", null, r.notes))));
}

async function loadReferenceData() {
  drawReference(await api("/api/reference"));
}

async function loadActivity() {
  const { entries = [] } = await api("/api/hub/activity?limit=60");
  fill($("activity-list"), ...(entries.length ? entries.map((e) => h("div", { class: "row slim" },
    h("div", { class: "row-main" }, h("span", null, e.message), e.details && h("small", null, e.details)), h("span", { class: "muted" }, timeAgo(e.created_at)))) : [empty("No activity yet")]));
}

// --- Wiring ---

const settle = (...loads) => Promise.allSettled(loads.map((load) => load())).then((results) => {
  const failed = results.find((r) => r.status === "rejected");
  if (failed) throw failed.reason;
});

export const hubTabs = {
  search: { title: "Search", load: () => { if (!search.params) $("search-q").focus(); } },
  watchlist: { title: "Deals", load: loadDeals },
  inventory: { title: "Inventory", load: loadInventory },
  orders: { title: "Orders", load: loadOrders },
  comms: { title: "Inbox", load: loadOfferSettings },
  analytics: { title: "Analytics", load: loadAnalytics },
  extension: { title: "Tools", load: () => settle(loadQueue, loadReferenceData, loadActivity) },
};

export const newInventoryItem = () => editStock();
export const newOrder = () => editOrder();

export function initHub() {
  on("state", (st) => {
    if (!$("search-market").options.length) {
      setOptions($("search-market"), marketPairs());
      $("search-market").value = store.config?.watches?.[0]?.market || "uk";
    }
    $("ext-hub-storage").textContent = st.hub_persisted ? `Saved to ${st.hub_data_path}` : "Kept in memory only. Start with -hub-data to save deals, stock and orders.";
    if (JSON.stringify(st.extension) !== JSON.stringify(ext.session)) bridge.setSession(st.extension);
  });
  on("ext", drawExtension);
  on("search", (query) => openSearch(query).catch(fail));
  on("deals", () => loadDeals().then(counts).catch(fail));

  onSubmit("live-search-form", runSearch);
  onClick("btn-search-more", moreResults);
  $("btn-search-to-watch").addEventListener("click", searchToWatch);
  fill($("search-empty"), empty("See the going rate", "Search any of the 28 markets to compare asking prices and spot listings below the median."));

  dealFilter = segments("filter-deal-status", [["open", "Open"], ["bought", "Bought"], ["passed", "Passed"], ["", "All"]], drawDeals);
  stockFilter = segments("inv-status-filter", [["stock", "In stock"], ["draft", "Drafts"], ["needs_review", "Missing cost"], ["sold", "Sold"], ["archived", "Archived"], ["", "All"]], drawInventory);
  orderFilter = segments("filter-order-status", [["", "All"], ["pending_shipment", "To ship"], ["moving", "On the way"], ["completed", "Completed"], ["cancelled", "Cancelled"]], drawOrders);

  $("inv-search").addEventListener("input", drawInventory);
  $("btn-new-inventory").addEventListener("click", () => editStock());
  onSubmit("inventory-form", saveStock);
  onClick("btn-sync-wardrobe", syncWardrobe);

  $("btn-new-order").addEventListener("click", () => editOrder());
  onSubmit("order-form", saveOrder);
  onClick("btn-sync-orders", syncOrders);
  onClick("btn-fetch-pending-labels", loadLabels);
  $("btn-close-labels").addEventListener("click", () => { $("pending-labels-panel").hidden = true; });

  for (const btn of $("comms-views").children) btn.addEventListener("click", () => showView(btn.dataset.view));
  onClick("btn-load-inbox", loadInbox);
  onClick("btn-load-reviews", loadReviews);
  fill($("inbox-list"), needsExtension("Messages"));
  fill($("reviews-list"), needsExtension("Reviews"));
  $("btn-close-thread").addEventListener("click", () => { $("thread-panel").hidden = true; });
  onSubmit("thread-reply-form", async () => {
    await bridge.sendMessage(thread.id, $("thread-reply-input").value.trim());
    $("thread-reply-input").value = "";
    await openThread(thread.id, thread.who);
  });
  onSubmit("offer-eval-form", evaluateOffer);
  onSubmit("offer-calc-form", calculateOffer);
  onSubmit("offer-settings-form", saveOfferSettings);

  for (const btn of $("analytics-days").children) {
    btn.addEventListener("click", () => busy(btn, async () => {
      period = Number(btn.dataset.days);
      for (const b of $("analytics-days").children) b.setAttribute("aria-pressed", String(b === btn));
      await loadAnalytics();
    }));
  }
  $("btn-chart-table").addEventListener("click", (e) => {
    const table = $("analytics-chart-table").hidden;
    $("analytics-chart-table").hidden = !table;
    $("analytics-chart").hidden = table;
    e.currentTarget.textContent = table ? "Show chart" : "Show table";
    e.currentTarget.setAttribute("aria-pressed", String(table));
  });

  $("sidebar-ext-chip").addEventListener("click", () => go("extension"));
  onClick("btn-ext-sync", bridge.syncSession);
  onClick("btn-ext-disconnect", async () => {
    await bridge.disconnect();
    toast("Account disconnected");
  });
  onClick("btn-ext-ping", async () => {
    const res = await bridge.tabStatus();
    toast(res.hasVintedTab ? `Extension ${res.version} can see your Vinted tab` : `Extension ${res.version} works. Open a Vinted tab to connect.`);
  });
  onClick("btn-drain-queue", drainQueue);
  onSubmit("category-form", async () => {
    const name = $("cat-name").value.trim();
    await api("/api/hub/categories", { method: "POST", body: { normalized: name, catalog_id: Number($("cat-id").value), path: name } });
    $("category-form").reset();
    toast("Category added");
    await loadReferenceData();
  });

  drawExtension();
  bridge.ping();
  loadDeals().catch(() => {});
  loadReferenceData().catch(() => {});
}
