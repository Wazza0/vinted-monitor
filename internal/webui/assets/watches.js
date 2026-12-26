// Watches tab: watch editor with live preview, alert channels, mute list and polling.
import {
  $, api, busy, deleteButton, empty, fail, fill, h, iconButton, money, openDialog, parseAmount, plural, setOptions, splitList, toast,
} from "./ui.js";
import { marketPairs, on, refreshState, saveMute, setConfig, store } from "./store.js";
import { listingCard, toItem } from "./items.js";

// --- Watches ---

function describe(w) {
  const cur = w.currency || w.query?.currency || null;
  const price = (v) => (cur ? money(v, cur, { whole: Number.isInteger(v) }) : String(v));
  const max = w.max_price ?? w.query?.price_to;
  const min = w.min_price ?? w.query?.price_from;
  return [
    w.mode === "seller" && `seller ${w.seller_id}`,
    w.query?.search_text && `“${w.query.search_text}”`,
    w.brands?.length && w.brands.join(", "),
    w.include_any?.length && `any of ${w.include_any.join(", ")}`,
    w.include_all?.length && `all of ${w.include_all.join(", ")}`,
    w.exclude?.length && `not ${w.exclude.join(", ")}`,
    min != null && `from ${price(min)}`,
    max != null && `up to ${price(max)}`,
    w.resale_price != null && `sells for ${price(w.resale_price)}`,
    (w.auto_save_deal || w.auto_queue_offer) && [w.auto_save_deal && "saves deals", w.auto_queue_offer && "drafts offers"].filter(Boolean).join(" and "),
    w.query?.attribute_ids && plural(Object.keys(w.query.attribute_ids).length, "Vinted filter"),
    w.notifiers?.length && `alerts ${w.notifiers.join(", ")}`,
  ].filter(Boolean).join(" · ") || "Every new listing";
}

async function saveWatches(watches, message, undo) {
  setConfig(await api("/api/watches", { method: "PUT", body: { watches } }));
  refreshState().catch(() => {});
  toast(message, undo && { action: { label: "Undo", run: () => saveWatches(undo, "Watch restored").catch(fail) } });
}

const copyWatches = () => structuredClone(store.config.watches || []);

function drawWatches(watches) {
  const box = $("watches-list");
  if (!watches.length) {
    fill(box, empty("No watches yet", "Paste a Vinted search URL above, or build one from scratch."));
    return;
  }
  fill(box, ...watches.map((w, i) => {
    const toggle = h("input", { type: "checkbox", class: "switch", "aria-label": `${w.name} enabled` });
    toggle.checked = w.enabled;
    toggle.addEventListener("change", async () => {
      const next = copyWatches();
      next[i].enabled = toggle.checked;
      try {
        await saveWatches(next, `${w.name} ${toggle.checked ? "enabled" : "disabled"}`);
      } catch (err) {
        toggle.checked = !toggle.checked;
        fail(err);
      }
    });
    return h("div", { class: `row${w.enabled ? "" : " off"}` },
      toggle,
      h("button", { type: "button", class: "row-main", onclick: () => editWatch(w, i) },
        h("strong", null, w.name, h("span", { class: "tag" }, w.market.toUpperCase())),
        h("small", null, describe(w))),
      h("div", { class: "row-actions" },
        iconButton("edit", `Edit ${w.name}`, () => editWatch(w, i)),
        iconButton("copy", `Duplicate ${w.name}`, () => editWatch({ ...structuredClone(w), name: freeName(w.name) }, -1)),
        deleteButton(`Delete ${w.name}`, () => {
          const before = copyWatches();
          return saveWatches(before.filter((_, j) => j !== i), `Deleted ${w.name}`, before);
        })));
  }));
}

function freeName(base) {
  const names = new Set((store.config?.watches || []).map((w) => w.name));
  let name = `${base} copy`;
  for (let n = 2; names.has(name); n++) name = `${base} copy ${n}`;
  return name;
}

function drawMode() {
  const mode = $("watch-mode").value;
  $("watch-query-fields").hidden = mode !== "query";
  $("watch-seller-field").hidden = mode !== "seller";
  $("watch-mode-hint").textContent = {
    query: "Uses its own request. Best for rare items and exact Vinted filters.",
    seller: "Checks their profile at most once a minute.",
  }[mode] || "Shares one request with every other watch in the same market.";
}

// --- Filter lookup ---

async function findFilters() {
  const box = $("watch-find-results");
  const type = $("watch-find-type").value;
  const q = $("watch-find-text").value.trim();
  const params = new URLSearchParams({ market: $("watch-market").value, type, q });
  if (type === "size" || type === "material") {
    const [catalog] = parseAttributes($("watch-q-attrs").value).catalog || [];
    if (!catalog && type === "size") {
      fill(box, h("p", { class: "muted" }, "Add a category first, because each one has its own sizes."));
      return;
    }
    if (catalog) params.set("catalog_id", catalog);
  }
  fill(box, h("p", { class: "muted loading" }, "Looking it up"));
  let res;
  try {
    res = await api(`/api/filters/search?${params}`);
  } catch (err) {
    fill(box, h("p", { class: "neg" }, err.message));
    return;
  }
  if (!res.options.length) {
    fill(box, h("p", { class: "muted" }, "Nothing by that name."));
    return;
  }
  fill(box, ...res.options.slice(0, 12).map((o) => h("button", { type: "button", class: "btn", title: o.group || null, onclick: () => addFilter(res.attribute, o) }, o.title)));
}

function addFilter(attribute, option) {
  try {
    const attrs = parseAttributes($("watch-q-attrs").value);
    attrs[attribute] = [...new Set([...(attrs[attribute] || []), option.id])];
    $("watch-q-attrs").value = formatAttributes(attrs);
    toast(`Added ${option.title}`);
  } catch (err) {
    fail(err);
  }
}

/** Open the editor; index -1 creates a new watch from the given values. */
export function editWatch(w = {}, index = -1) {
  const q = w.query || {};
  const text = (id, value) => { $(id).value = value ?? ""; };
  text("watch-edit-index", index);
  $("watch-form-title").textContent = index >= 0 ? "Edit watch" : "New watch";
  text("watch-name", w.name);
  $("watch-market").value = w.market || store.config?.watches?.[0]?.market || "uk";
  $("watch-mode").value = w.mode || "broad";
  text("watch-per-page", w.per_page || 96);
  text("watch-brands", (w.brands || []).join(", "));
  text("watch-include-any", (w.include_any || []).join(", "));
  text("watch-include-all", (w.include_all || []).join(", "));
  text("watch-exclude", (w.exclude || []).join(", "));
  text("watch-min-price", w.min_price);
  text("watch-max-price", w.max_price);
  text("watch-resale-price", w.resale_price);
  text("watch-auto-min-profit", w.auto_save_min_profit);
  $("watch-auto-save").checked = Boolean(w.auto_save_deal);
  $("watch-auto-offer").checked = Boolean(w.auto_queue_offer);
  text("watch-seller-id", w.seller_id);
  text("watch-find-text");
  fill($("watch-find-results"));
  text("watch-currency", w.currency);
  $("watch-enabled").checked = w.enabled !== false;
  $("watch-exclude-promoted").checked = Boolean(w.exclude_promoted);
  text("watch-q-search", q.search_text);
  text("watch-q-price-from", q.price_from);
  text("watch-q-price-to", q.price_to);
  text("watch-q-currency", q.currency);
  text("watch-q-attrs", formatAttributes(q.attribute_ids || {}));
  const selected = new Set(w.notifiers || []);
  fill($("watch-notifiers-boxes"), ...(store.config?.notifiers || []).map((n) => {
    const box = h("input", { type: "checkbox", value: n.name });
    box.checked = selected.has(n.name);
    return h("label", null, box, n.name);
  }));
  $("watch-preview").hidden = true;
  drawMode();
  openDialog($("watch-drawer"));
  $("watch-form").querySelector(".drawer-body").scrollTop = 0;
  if (index < 0 && !w.name) $("watch-name").focus();
}

const formatAttributes = (attrs) => Object.entries(attrs).map(([k, ids]) => `${k}=${ids.join(",")}`).join("\n");

function parseAttributes(raw) {
  const attrs = {};
  for (const line of raw.split(/\r?\n/).map((l) => l.trim()).filter(Boolean)) {
    const [key, ids] = line.split(/=(.*)/s);
    const parsed = splitList(ids || "").map(Number);
    if (!key.trim() || !parsed.length || parsed.some((n) => !Number.isInteger(n) || n <= 0)) {
      throw new Error(`“${line}” should look like brand=53,14`);
    }
    attrs[key.trim()] = parsed;
  }
  return attrs;
}

function readWatch() {
  const amount = (id) => parseAmount($(id).value) ?? undefined;
  const mode = $("watch-mode").value;
  const watch = {
    name: $("watch-name").value.trim(),
    market: $("watch-market").value,
    enabled: $("watch-enabled").checked,
    mode,
    per_page: Number($("watch-per-page").value) || 96,
    brands: splitList($("watch-brands").value),
    include_any: splitList($("watch-include-any").value),
    include_all: splitList($("watch-include-all").value),
    exclude: splitList($("watch-exclude").value),
    exclude_promoted: $("watch-exclude-promoted").checked,
    min_price: amount("watch-min-price"),
    max_price: amount("watch-max-price"),
    resale_price: amount("watch-resale-price"),
    auto_save_deal: $("watch-auto-save").checked || undefined,
    auto_save_min_profit: amount("watch-auto-min-profit"),
    auto_queue_offer: $("watch-auto-offer").checked || undefined,
    currency: $("watch-currency").value.trim().toUpperCase() || undefined,
    notifiers: [...$("watch-notifiers-boxes").querySelectorAll("input:checked")].map((c) => c.value),
  };
  if (mode === "seller") {
    watch.seller_id = Number($("watch-seller-id").value.trim());
    if (!Number.isInteger(watch.seller_id) || watch.seller_id <= 0) throw new Error("Enter the seller's ID, or import their profile address.");
  }
  if (mode === "query") {
    const attrs = parseAttributes($("watch-q-attrs").value);
    watch.query = {
      search_text: $("watch-q-search").value.trim() || undefined,
      price_from: amount("watch-q-price-from"),
      price_to: amount("watch-q-price-to"),
      currency: $("watch-q-currency").value.trim().toUpperCase() || undefined,
      attribute_ids: Object.keys(attrs).length ? attrs : undefined,
    };
  }
  return watch;
}

async function previewWatch() {
  const box = $("watch-preview");
  box.hidden = false;
  fill(box, h("p", { class: "muted loading" }, "Checking the newest listings"));
  box.scrollIntoView({ block: "nearest" });
  let res;
  let watch;
  try {
    watch = readWatch();
    res = await api("/api/watches/preview", { method: "POST", body: { watch } });
  } catch (err) {
    fill(box, h("p", { class: "neg" }, err.message));
    return;
  }
  const items = res.items.map((raw) => toItem({ ...raw, resale_price: watch.resale_price }, res.market));
  const found = h("strong", null, `${res.matched} of the ${res.fetched} newest listings match`);
  const median = res.price_comps?.median > 0 && h("span", { class: "muted" }, `Median ${money(res.price_comps.median, res.price_comps.currency)}`);
  const hint = !res.matched
    ? "Nothing right now. That's normal for a rare item; loosen the words or price if it should be common."
    : res.matched > res.fetched * 0.5 && res.fetched > 20 && "Very broad. Expect a lot of alerts.";
  fill(box,
    h("p", { class: "preview-head" }, found, median),
    hint && h("p", { class: "muted" }, hint),
    res.muted > 0 && h("p", { class: "muted" }, `${plural(res.muted, "more match", "more matches")} hidden by your mute list`),
    h("div", { class: "listings as-list compact" }, items.slice(0, 8).map((it) => listingCard(it, { list: () => items }))),
  );
  box.scrollIntoView({ block: "nearest" });
}

// --- Alert channels ---

const CHANNELS = { discord: "Discord", telegram: "Telegram", slack: "Slack", webhook: "Webhook", stdout: "Terminal" };

/** Sanitised config never includes secrets; the server keeps stored ones when they are omitted. */
const toPayload = (n) => ({
  name: n.name, type: n.type, enabled: n.enabled, format: n.format, url_env: n.url_env, bot_token_env: n.bot_token_env,
  chat_id: n.chat_id, thread_id: n.thread_id, api_base_url: n.api_base_url, timeout: n.timeout,
});

async function saveNotifiers(list, message) {
  setConfig(await api("/api/notifiers", { method: "PUT", body: { notifiers: list } }));
  toast(message);
}

function describeChannel(n) {
  if (n.type === "stdout") return `${n.format === "json" ? "JSON" : "Text"} in the terminal`;
  const parts = [];
  if (n.url_env) parts.push(`URL from ${n.url_env}`);
  else if (n.url_configured) parts.push(n.url_preview);
  if (n.type === "telegram") {
    if (n.bot_token_env) parts.push(`token from ${n.bot_token_env}`);
    else if (n.bot_token_configured) parts.push("token saved");
    if (n.chat_id) parts.push(`chat ${n.chat_id}`);
    if (n.thread_id) parts.push(`topic ${n.thread_id}`);
  }
  return parts.join(" · ") || "Not set up";
}

function drawNotifiers(list) {
  fill($("notifiers-list"), ...list.map((n, i) => {
    const toggle = h("input", { type: "checkbox", class: "switch", "aria-label": `${n.name} enabled` });
    toggle.checked = n.enabled;
    toggle.addEventListener("change", async () => {
      const next = list.map(toPayload);
      next[i].enabled = toggle.checked;
      try {
        await saveNotifiers(next, `${n.name} ${toggle.checked ? "enabled" : "disabled"}`);
      } catch (err) {
        toggle.checked = !toggle.checked;
        fail(err);
      }
    });
    return h("div", { class: `row${n.enabled ? "" : " off"}` },
      toggle,
      h("button", { type: "button", class: "row-main", onclick: () => editNotifier(n, i) },
        h("strong", null, n.name, h("span", { class: "tag" }, CHANNELS[n.type] || n.type)), h("small", null, describeChannel(n))),
      h("div", { class: "row-actions" },
        h("button", { type: "button", class: "link-btn", onclick: (e) => busy(e.currentTarget, async () => {
          await api("/api/notifiers/test", { method: "POST", body: { name: n.name } });
          toast(`Test alert sent to ${n.name}`);
        }) }, "Test"),
        iconButton("edit", `Edit ${n.name}`, () => editNotifier(n, i)),
        list.length > 1 && deleteButton(`Delete ${n.name}`, () => saveNotifiers(list.filter((_, j) => j !== i).map(toPayload), `Deleted ${n.name}`))));
  }));
}

let telegramURL = false;

function drawNotifierFields() {
  const type = $("notifier-type").value;
  for (const el of document.querySelectorAll("[data-notifier-field]")) {
    const field = el.dataset.notifierField;
    // Telegram can also use a full sendMessage URL; only show that when one is already set up.
    el.hidden = field === "url" ? type === "stdout" || (type === "telegram" && !telegramURL) : field !== type;
  }
}

function editNotifier(n = {}, index = -1) {
  const text = (id, value) => { $(id).value = value ?? ""; };
  text("notifier-edit-index", index);
  $("notifier-form-title").textContent = index >= 0 ? "Edit channel" : "New channel";
  text("notifier-name", n.name);
  // Secrets are stored by name, so renaming a channel would silently drop them.
  $("notifier-name").readOnly = index >= 0 && Boolean(n.url_configured || n.bot_token_configured);
  $("notifier-name").title = $("notifier-name").readOnly ? "Saved secrets are tied to this name" : "";
  $("notifier-type").value = n.type || "discord";
  $("notifier-format").value = n.format || "text";
  text("notifier-timeout", n.timeout || "8s");
  $("notifier-enabled").checked = n.enabled !== false;
  text("notifier-url");
  $("notifier-url").placeholder = n.url_configured ? "Saved. Leave blank to keep it" : "https://";
  text("notifier-url-env", n.url_env);
  text("notifier-bot-token");
  $("notifier-bot-token").placeholder = n.bot_token_configured ? "Saved. Leave blank to keep it" : "From @BotFather";
  text("notifier-bot-token-env", n.bot_token_env);
  text("notifier-chat-id", n.chat_id);
  text("notifier-thread-id", n.thread_id);
  text("notifier-api-base", n.api_base_url);
  $("notifier-clear-url").checked = false;
  $("notifier-clear-token").checked = false;
  telegramURL = n.type === "telegram" && Boolean(n.url_configured || n.url_env);
  drawNotifierFields();
  openDialog($("notifier-drawer"));
}

function readNotifier() {
  const value = (id) => $(id).value.trim() || undefined;
  const out = { name: value("notifier-name"), type: $("notifier-type").value, enabled: $("notifier-enabled").checked, timeout: value("notifier-timeout") || "8s" };
  if (out.type === "stdout") return { ...out, format: $("notifier-format").value };
  const url = { url: value("notifier-url"), url_env: value("notifier-url-env"), clear_url: $("notifier-clear-url").checked };
  if (out.type === "telegram") {
    return {
      ...out, ...url, bot_token: value("notifier-bot-token"), bot_token_env: value("notifier-bot-token-env"), clear_bot_token: $("notifier-clear-token").checked,
      chat_id: value("notifier-chat-id"), thread_id: value("notifier-thread-id"), api_base_url: value("notifier-api-base"),
    };
  }
  return { ...out, ...url };
}

// --- Mute list ---

function drawMute(mute) {
  const chip = (kind, value) => h("span", { class: "chip-item" }, kind === "sellers" ? `@${value}` : `“${value}”`,
    iconButton("x", `Unmute ${value}`, (e) => busy(e.currentTarget, () => saveMute({ ...mute, [kind]: mute[kind].filter((v) => v !== value) }))));
  const chips = [...(mute.sellers || []).map((v) => chip("sellers", v)), ...(mute.keywords || []).map((v) => chip("keywords", v))];
  fill($("mute-list"), ...(chips.length ? chips : [h("p", { class: "muted" }, "Nobody muted. You can also mute a seller from any listing.")]));
}

// --- Polling ---

function drawPacing(cfg) {
  const p = cfg.pacing;
  $("pace-interval").value = p.interval;
  $("pace-max-interval").value = p.max_interval;
  $("pace-jitter").value = p.jitter_ratio ?? 0.15;
  $("pace-step-down").value = p.step_down_after ?? 5;
  $("pace-min-per-page").value = p.min_per_page ?? 24;
  $("pace-catchup").value = p.max_catchup_pages ?? 2;
  $("pace-cooldown").value = cfg.challenge_cooldown;
  $("pace-adaptive").checked = Boolean(p.adaptive_per_page);
  $("pace-cache-bust").checked = p.cache_bust !== false;
  $("pacing-summary").textContent = `Every ${p.interval}, slowing to ${p.max_interval} when throttled`;
}

async function savePacing() {
  setConfig(await api("/api/pacing", {
    method: "PUT",
    body: {
      pacing: {
        interval: $("pace-interval").value.trim(), max_interval: $("pace-max-interval").value.trim(), jitter_ratio: Number($("pace-jitter").value),
        step_down_after: Number($("pace-step-down").value), adaptive_per_page: $("pace-adaptive").checked, min_per_page: Number($("pace-min-per-page").value),
        max_catchup_pages: Number($("pace-catchup").value), cache_bust: $("pace-cache-bust").checked,
      },
      challenge_cooldown: $("pace-cooldown").value.trim(),
    },
  }));
  toast("Polling settings applied");
}

// --- Proxies ---

function drawProxies(cfg) {
  const px = cfg.proxies || { mode: "direct", count: 0, scale_interval: true, min_interval: "200ms" };
  $("proxy-mode").value = px.mode === "proxy" ? "proxy" : "direct";
  $("proxy-min-interval").value = px.min_interval || "200ms";
  $("proxy-file").value = px.file || "";
  $("proxy-scale").checked = px.scale_interval !== false;
  $("proxy-urls").value = "";
  $("proxy-market-urls").value = "";
  $("proxy-urls").placeholder = px.urls_masked?.length
    ? `${px.urls_masked.length} saved. Leave blank to keep, or paste to replace`
    : "http://user:pass@host:port\nsocks5://user:pass@host:port\nhost:port:user:pass";
  $("proxy-market-urls").placeholder = px.market_urls_masked && Object.keys(px.market_urls_masked).length
    ? "Saved overrides active. Leave blank to keep, or paste to replace"
    : "fr=http://user:pass@fr-host:port\nus=socks5://user:pass@us-host:port";

  const chips = [
    ...(px.urls_masked || []).map((u) => h("span", { class: "chip-item" }, u)),
    ...Object.entries(px.market_urls_masked || {}).flatMap(([mk, list]) => list.map((u) => h("span", { class: "chip-item" }, `${mk.toUpperCase()}: ${u}`))),
  ];
  fill($("proxies-saved"), ...chips);

  const label = px.mode === "proxy" && (px.count > 0 || px.file)
    ? `Proxy pool (${px.count || "file"}${px.scale_interval !== false ? ", scaled" : ""})`
    : px.count > 0 ? `Direct (${px.count} saved)` : "Direct";
  $("proxies-summary").textContent = label;
}

function parseMarketProxyLines(raw) {
  const out = {};
  for (const line of raw.split(/\r?\n/).map((l) => l.trim()).filter(Boolean)) {
    const idx = line.indexOf("=");
    if (idx <= 0) throw new Error(`"${line}" should look like fr=http://host:port`);
    const mk = line.slice(0, idx).trim().toLowerCase();
    const val = line.slice(idx + 1).trim();
    if (!mk || !val) throw new Error(`"${line}" should look like fr=http://host:port`);
    (out[mk] ||= []).push(val);
  }
  return out;
}

async function saveProxies({ clear = false } = {}) {
  const rawURLs = $("proxy-urls").value.split(/\r?\n/).map((l) => l.trim()).filter(Boolean);
  const rawMarkets = $("proxy-market-urls").value.trim();
  const body = {
    mode: clear ? "direct" : $("proxy-mode").value,
    file: clear ? "" : $("proxy-file").value.trim(),
    scale_interval: $("proxy-scale").checked,
    min_interval: $("proxy-min-interval").value.trim() || "200ms",
    keep_urls: !clear && rawURLs.length === 0,
    keep_market_urls: !clear && rawMarkets === "",
  };
  if (!clear && rawURLs.length) body.urls = rawURLs;
  if (!clear && rawMarkets) body.market_urls = parseMarketProxyLines(rawMarkets);
  setConfig(await api("/api/proxies", { method: "PUT", body }));
  refreshState().catch(() => {});
  toast(clear ? "Switched to direct mode" : "Proxy settings applied");
}

async function testProxy() {
  const firstLine = $("proxy-urls").value.split(/\r?\n/).map((l) => l.trim()).find(Boolean) || "";
  const market = store.config?.watches?.[0]?.market || "uk";
  const box = $("proxy-test-result");
  box.hidden = false;
  box.textContent = "Testing...";
  try {
    const res = await api("/api/proxies/test", { method: "POST", body: { proxy_url: firstLine, market } });
    box.textContent = `OK ${res.status} via ${res.proxy} in ${res.latency_ms} ms (${res.market.toUpperCase()}${res.currency ? ` ${res.currency}` : ""})`;
  } catch (err) {
    box.textContent = err.message;
  }
}

const onSubmit = (id, run) => $(id).addEventListener("submit", (e) => {
  e.preventDefault();
  busy(e.submitter, run);
});

export const watchesTab = { title: "Watches", load() {} };

export function initWatches() {
  on("config", (cfg) => {
    drawWatches(cfg.watches);
    drawNotifiers(cfg.notifiers);
    drawMute(cfg.mute || {});
    drawPacing(cfg);
    drawProxies(cfg);
  });
  on("state", (st) => {
    if (!$("watch-market").options.length) setOptions($("watch-market"), marketPairs());
    $("config-notice").hidden = st.config_persisted;
    $("config-notice").textContent = "Changes here last until the monitor stops. Start it with a config file to keep them.";
  });

  $("btn-new-watch").addEventListener("click", () => editWatch());
  $("watch-mode").addEventListener("change", drawMode);
  $("btn-watch-find").addEventListener("click", (e) => busy(e.currentTarget, findFilters));
  $("watch-find-text").addEventListener("keydown", (e) => {
    if (e.key !== "Enter") return;
    e.preventDefault(); // Enter would otherwise save the watch.
    $("btn-watch-find").click();
  });
  $("btn-watch-preview").addEventListener("click", (e) => busy(e.currentTarget, previewWatch));
  onSubmit("watch-form", async () => {
    const watch = readWatch();
    const index = Number($("watch-edit-index").value);
    const watches = copyWatches();
    if (index >= 0) watches[index] = watch;
    else watches.push(watch);
    await saveWatches(watches, `Saved ${watch.name}`);
    $("watch-drawer").close();
  });
  onSubmit("import-url-form", async () => {
    const { watch } = await api("/api/watches/import-url", { method: "POST", body: { url: $("import-url-input").value.trim() } });
    $("import-url-form").reset();
    editWatch(watch);
  });

  $("btn-new-notifier").addEventListener("click", () => editNotifier());
  $("notifier-type").addEventListener("change", drawNotifierFields);
  $("btn-notifier-test-draft").addEventListener("click", (e) => busy(e.currentTarget, async () => {
    await api("/api/notifiers/test", { method: "POST", body: { notifier: readNotifier() } });
    toast("Test alert sent");
  }));
  onSubmit("notifier-form", async () => {
    const channel = readNotifier();
    const index = Number($("notifier-edit-index").value);
    const list = store.config.notifiers.map(toPayload);
    if (index >= 0) list[index] = channel;
    else list.push(channel);
    await saveNotifiers(list, `Saved ${channel.name}`);
    $("notifier-drawer").close();
  });

  onSubmit("mute-form", async () => {
    const kind = $("mute-kind").value;
    const mute = store.config.mute || {};
    await saveMute({ ...mute, [kind]: [...(mute[kind] || []), $("mute-value").value.trim()] });
    $("mute-value").value = "";
  });
  onSubmit("pacing-form", savePacing);
  onSubmit("proxies-form", () => saveProxies());
  $("btn-proxy-test").addEventListener("click", (e) => busy(e.currentTarget, testProxy));
  $("btn-proxy-clear").addEventListener("click", (e) => busy(e.currentTarget, () => saveProxies({ clear: true })));
}
