/**
 * Vinted Monitor Hub — Manifest V3 Background Service Worker
 *
 * Bridges user-initiated requests from the local Vinted Monitor Hub dashboard
 * and popup to an already-open Vinted browser tab across all 28 supported
 * regional Vinted markets.
 *
 * Security & session design:
 *  - Executes fetch() inside the user's own Vinted tab with credentials: "include"
 *    so cookies stay strictly in the browser (never extracted or sent to disk).
 *  - Never exchanges single-use OAuth refresh tokens (which would log out the browser).
 *  - Never bypasses anti-bot protections, CAPTCHAs, or rate limits.
 *  - Enforces a strict Vinted API path allowlist and explicitly blocks bump/follow spam.
 */

const DEFAULT_HUB_URL = "http://127.0.0.1:8080";

/** All 28 production Vinted markets, synchronized with internal/vinted/domains.go. */
const VINTED_MARKETS = [
  { code: "at", domain: "vinted.at" },
  { code: "au", domain: "vinted.com.au" },
  { code: "be", domain: "vinted.be" },
  { code: "bg", domain: "vinted.bg" },
  { code: "cz", domain: "vinted.cz" },
  { code: "de", domain: "vinted.de" },
  { code: "dk", domain: "vinted.dk" },
  { code: "ee", domain: "vinted.ee" },
  { code: "es", domain: "vinted.es" },
  { code: "fi", domain: "vinted.fi" },
  { code: "fr", domain: "vinted.fr" },
  { code: "gr", domain: "vinted.gr" },
  { code: "hr", domain: "vinted.hr" },
  { code: "hu", domain: "vinted.hu" },
  { code: "ie", domain: "vinted.ie" },
  { code: "it", domain: "vinted.it" },
  { code: "lt", domain: "vinted.lt" },
  { code: "lu", domain: "vinted.lu" },
  { code: "lv", domain: "vinted.lv" },
  { code: "nl", domain: "vinted.nl" },
  { code: "pl", domain: "vinted.pl" },
  { code: "pt", domain: "vinted.pt" },
  { code: "ro", domain: "vinted.ro" },
  { code: "se", domain: "vinted.se" },
  { code: "si", domain: "vinted.si" },
  { code: "sk", domain: "vinted.sk" },
  { code: "uk", domain: "vinted.co.uk" },
  { code: "us", domain: "vinted.com" },
];

const VINTED_URL_PATTERNS = VINTED_MARKETS.map((m) => `https://www.${m.domain}/*`);

/** Method-scoped allowlist of legitimate Vinted account/seller API routes. */
const ALLOWED_API_RULES = [
  { methods: ["GET"], pattern: /^\/api\/v2\/users\/current(\?.*)?$/ },
  { methods: ["GET"], pattern: /^\/api\/v2\/users\/\d+(\?.*)?$/ },
  { methods: ["GET"], pattern: /^\/api\/v2\/catalog\/items(\?.*)?$/ },
  { methods: ["GET"], pattern: /^\/api\/v2\/wardrobe\/\d+\/items(\?.*)?$/ },
  { methods: ["GET"], pattern: /^\/api\/v2\/my_orders(\?.*)?$/ },
  { methods: ["GET"], pattern: /^\/api\/v2\/inbox(\?.*)?$/ },
  { methods: ["GET", "POST"], pattern: /^\/api\/v2\/conversations(\?.*)?$/ },
  { methods: ["GET"], pattern: /^\/api\/v2\/conversations\/\d+(\?.*)?$/ },
  { methods: ["POST"], pattern: /^\/api\/v2\/conversations\/\d+\/replies(\?.*)?$/ },
  { methods: ["GET"], pattern: /^\/api\/v2\/user_feedbacks(\/summary)?(\?.*)?$/ },
  { methods: ["PUT"], pattern: /^\/api\/v2\/user_feedbacks\/\d+\/comment(\?.*)?$/ },
  { methods: ["GET", "DELETE"], pattern: /^\/api\/v2\/transactions\/\d+(\?.*)?$/ },
  { methods: ["POST"], pattern: /^\/api\/v2\/transactions\/\d+\/(accept|reject|offer_requests)(\?.*)?$/ },
  { methods: ["PUT"], pattern: /^\/api\/v2\/transactions\/\d+\/shipment\/order(\?.*)?$/ },
  { methods: ["GET"], pattern: /^\/api\/v2\/shipments\/\d+\/label_url(\?.*)?$/ },
  { methods: ["GET"], pattern: /^\/api\/v2\/user_addresses\/default_shipping_address(\?.*)?$/ },
  { methods: ["GET"], pattern: /^\/api\/v2\/item_upload\/catalogs(\?.*)?$/ },
  { methods: ["GET", "PUT"], pattern: /^\/api\/v2\/item_upload\/items\/\d+(\?.*)?$/ },
  { methods: ["GET", "DELETE"], pattern: /^\/api\/v2\/items\/\d+(\?.*)?$/ },
  { methods: ["GET"], pattern: /^\/api\/v2\/items\/\d+\/interested_users(\?.*)?$/ },
];

/**
 * Resolve a Vinted market entry from a tab URL.
 * @param {string} rawUrl
 * @returns {{ code: string, domain: string, origin: string } | null}
 */
function detectMarketFromUrl(rawUrl) {
  if (!rawUrl) return null;
  try {
    const parsed = new URL(rawUrl);
    if (parsed.protocol !== "https:") return null;
    const host = parsed.hostname.toLowerCase().replace(/^www\./, "");
    const match = VINTED_MARKETS.find((m) => m.domain === host);
    if (!match) return null;
    return { code: match.code, domain: match.domain, origin: parsed.origin };
  } catch {
    return null;
  }
}

/**
 * Validate HTTP method and relative Vinted API path against the strict allowlist.
 * @param {string} method
 * @param {string} path
 * @returns {boolean}
 */
function isAllowedVintedRequest(method, path) {
  const upperMethod = String(method || "GET").toUpperCase();
  if (typeof path !== "string" || !path.startsWith("/api/v2/")) return false;
  if (path.includes("..") || path.includes("//") || /[\r\n]/.test(path)) return false;
  // Explicitly block account-ban or session-breaking routes.
  if (/\/(bump|follow|unfollow|oauth\/token)\b/i.test(path)) return false;
  return ALLOWED_API_RULES.some((rule) => rule.methods.includes(upperMethod) && rule.pattern.test(path));
}

/**
 * Normalize and validate a configured local Hub URL.
 * Only loopback http://localhost or http://127.0.0.1 origins are permitted
 * (matching manifest.json host_permissions).
 * @param {string} rawUrl
 * @returns {string}
 */
function normalizeHubUrl(rawUrl) {
  const candidate = String(rawUrl || DEFAULT_HUB_URL).trim().replace(/\/+$/, "");
  try {
    const parsed = new URL(candidate);
    if (parsed.protocol !== "http:") {
      return DEFAULT_HUB_URL;
    }
    const host = parsed.hostname.toLowerCase();
    if (host !== "127.0.0.1" && host !== "localhost") {
      return DEFAULT_HUB_URL;
    }
    return parsed.origin;
  } catch {
    return DEFAULT_HUB_URL;
  }
}

/**
 * Build standard headers for local Hub /api/ext/* requests, attaching the
 * optional X-Extension-Secret when configured in extension storage.
 * @param {string} [overrideSecret]
 * @returns {Promise<Record<string, string>>}
 */
async function buildHubHeaders(overrideSecret) {
  let secret = typeof overrideSecret === "string" ? overrideSecret.trim() : "";
  if (!secret) {
    try {
      const stored = await chrome.storage.local.get(["hubSecret"]);
      if (typeof stored?.hubSecret === "string") {
        secret = stored.hubSecret.trim();
      }
    } catch {
      // Ignore storage read errors.
    }
  }
  const headers = {
    "Content-Type": "application/json",
    "X-Vinted-Hub-Ext": "1",
  };
  if (secret) {
    headers["X-Extension-Secret"] = secret;
  }
  return headers;
}

/**
 * Locate an open Vinted browser tab, preferring the active tab or requested market.
 * @param {string} [preferredMarket]
 * @returns {Promise<chrome.tabs.Tab | null>}
 */
async function findVintedTab(preferredMarket) {
  const tabs = await chrome.tabs.query({ url: VINTED_URL_PATTERNS });
  if (!tabs || tabs.length === 0) return null;

  if (preferredMarket) {
    const wanted = String(preferredMarket).toLowerCase().trim();
    const byMarket = tabs.find((t) => detectMarketFromUrl(t.url)?.code === wanted);
    if (byMarket) return byMarket;
  }

  const active = tabs.find((t) => t.active);
  return active || tabs[0];
}

/**
 * Execute a Vinted API request inside the user's open Vinted tab using the browser's
 * existing authenticated session cookies and page CSRF token.
 * @param {string} method
 * @param {string} path
 * @param {unknown} [body]
 * @param {string} [preferredMarket]
 */
async function callVintedAPI(method, path, body, preferredMarket) {
  const upperMethod = String(method || "GET").toUpperCase();
  if (!isAllowedVintedRequest(upperMethod, path)) {
    return { ok: false, error: `Disallowed Vinted API request: ${upperMethod} ${path}` };
  }

  const tab = await findVintedTab(preferredMarket);
  if (!tab || !tab.id) {
    return { ok: false, error: "No open Vinted tab found. Open a logged-in Vinted tab first." };
  }

  const market = detectMarketFromUrl(tab.url);
  try {
    const [execResult] = await chrome.scripting.executeScript({
      target: { tabId: tab.id },
      world: "MAIN",
      args: [upperMethod, path, body ?? null],
      func: async (reqMethod, reqPath, reqBody) => {
        try {
          const readCsrfToken = () => {
            const metaSelectors = [
              'meta[name="csrf-token"]',
              'meta[name="csrf_token"]',
              'meta[name="_csrf-token"]',
            ];
            for (const sel of metaSelectors) {
              const val = document.querySelector(sel)?.getAttribute("content");
              if (val) return val;
            }
            const csrfPattern = /\\?"CSRF_TOKEN\\?"\s*:\s*\\?"([^"\\]+)\\?"/;
            for (const script of document.querySelectorAll("script")) {
              const text = script.textContent;
              if (!text) continue;
              const match = text.match(csrfPattern);
              if (match && match[1]) return match[1];
            }
            return "";
          };

          const headers = {
            Accept: "application/json, text/plain, */*",
            "X-Requested-With": "XMLHttpRequest",
          };
          if (reqMethod !== "GET" || reqPath.startsWith("/api/v2/item_upload/")) {
            headers["X-Upload-Form"] = "true";
            headers["X-enable-multiple-size-groups"] = "true";
          }
          if (reqMethod !== "GET") {
            const csrf = readCsrfToken();
            if (csrf) headers["X-CSRF-Token"] = csrf;
          }

          const init = {
            method: reqMethod,
            credentials: "include",
            headers,
          };
          if (reqBody !== null && reqMethod !== "GET") {
            headers["Content-Type"] = "application/json";
            init.body = typeof reqBody === "string" ? reqBody : JSON.stringify(reqBody);
          }

          const resp = await fetch(reqPath, init);
          const rawText = await resp.text();
          let data = null;
          try {
            data = JSON.parse(rawText);
          } catch {
            // Non-JSON response preserved as truncated text.
          }

          return {
            ok: resp.ok,
            status: resp.status,
            data,
            text: data ? undefined : rawText.slice(0, 400),
          };
        } catch (err) {
          return { ok: false, error: err?.message || String(err) };
        }
      },
    });

    const result = execResult?.result || { ok: false, error: "Empty script result" };
    return {
      ...result,
      market: market?.code || "",
      baseUrl: market?.origin || "",
    };
  } catch (err) {
    return { ok: false, error: err?.message || String(err) };
  }
}

/**
 * Inspect the current open Vinted tab and optionally check the active tab for a catalog URL.
 */
async function getTabStatus() {
  const [activeTab] = await chrome.tabs.query({ active: true, currentWindow: true });
  const activeMarket = detectMarketFromUrl(activeTab?.url || "");
  const isCatalogUrl = Boolean(
    activeMarket &&
      activeTab?.url &&
      (() => {
        try {
          const u = new URL(activeTab.url);
          return u.pathname === "/catalog" || u.pathname.startsWith("/catalog/");
        } catch {
          return false;
        }
      })()
  );

  const vintedTab = await findVintedTab(activeMarket?.code);
  const vintedMarket = detectMarketFromUrl(vintedTab?.url || "");
  return {
    ok: true,
    version: chrome.runtime.getManifest().version,
    hasVintedTab: Boolean(vintedTab),
    vintedUrl: vintedTab?.url || "",
    market: vintedMarket?.code || "",
    baseUrl: vintedMarket?.origin || "",
    activeIsCatalog: isCatalogUrl,
    activeCatalogUrl: isCatalogUrl ? activeTab.url : "",
  };
}

/**
 * Fetch non-secret account profile from the open Vinted tab and register connection
 * status with the local Vinted Monitor Hub.
 * @param {string} hubUrl
 */
async function syncSessionToHub(hubUrl, hubSecret) {
  const cleanHub = normalizeHubUrl(hubUrl);
  const tabStatus = await getTabStatus();
  if (!tabStatus.hasVintedTab) {
    return { ok: false, error: "Open a logged-in Vinted tab first." };
  }

  const profileResp = await callVintedAPI("GET", "/api/v2/users/current", null, tabStatus.market);
  if (!profileResp.ok || !profileResp.data?.user) {
    const code = profileResp.status ? ` (HTTP ${profileResp.status})` : "";
    return {
      ok: false,
      error: profileResp.error || `Not logged in on Vinted tab${code}. Sign in and try again.`,
    };
  }

  const user = profileResp.data.user;
  const payload = {
    username: String(user.login || ""),
    user_id: user.id != null ? String(user.id) : "",
    market: tabStatus.market,
    base_url: tabStatus.baseUrl,
    extension_version: chrome.runtime.getManifest().version,
    has_vinted_tab: true,
  };

  try {
    const headers = await buildHubHeaders(hubSecret);
    const resp = await fetch(`${cleanHub}/api/ext/connect`, {
      method: "POST",
      headers,
      body: JSON.stringify(payload),
    });
    const body = await resp.json().catch(() => ({}));
    if (!resp.ok) {
      return { ok: false, error: body.error || `Hub returned HTTP ${resp.status}` };
    }
    return { ok: true, session: body.session || payload, user };
  } catch (err) {
    return { ok: false, error: `Could not reach Hub at ${cleanHub}: ${err.message}` };
  }
}

/**
 * Send the active Vinted /catalog tab URL to the local Hub to create & activate a watch.
 * @param {string} hubUrl
 * @param {string} catalogUrl
 * @param {string} [hubSecret]
 */
async function sendCatalogUrlToHub(hubUrl, catalogUrl, hubSecret) {
  const cleanHub = normalizeHubUrl(hubUrl);
  if (!catalogUrl) {
    return { ok: false, error: "Active tab is not a Vinted catalog search page." };
  }
  try {
    const headers = await buildHubHeaders(hubSecret);
    const resp = await fetch(`${cleanHub}/api/ext/watch-url`, {
      method: "POST",
      headers,
      body: JSON.stringify({ url: catalogUrl }),
    });
    const body = await resp.json().catch(() => ({}));
    if (!resp.ok) {
      return { ok: false, error: body.error || `Hub returned HTTP ${resp.status}` };
    }
    return { ok: true, watch: body.watch, created: body.created };
  } catch (err) {
    return { ok: false, error: `Could not reach Hub at ${cleanHub}: ${err.message}` };
  }
}

chrome.runtime.onMessage.addListener((message, _sender, sendResponse) => {
  (async () => {
    const action = message?.action;
    switch (action) {
      case "getVersion":
        return { ok: true, version: chrome.runtime.getManifest().version, markets: VINTED_MARKETS.length };
      case "getTabStatus":
        return await getTabStatus();
      case "callVintedAPI":
        return await callVintedAPI(message.method, message.path, message.body, message.market);
      case "syncSessionToHub":
        return await syncSessionToHub(message.hubUrl, message.hubSecret);
      case "watchCatalogUrl":
        return await sendCatalogUrlToHub(message.hubUrl, message.url, message.hubSecret);
      default:
        return { ok: false, error: `Unknown action: ${String(action)}` };
    }
  })()
    .then(sendResponse)
    .catch((err) => sendResponse({ ok: false, error: err?.message || String(err) }));
  return true;
});
