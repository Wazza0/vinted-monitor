/**
 * Vinted Monitor Hub — Extension Popup Controller
 */

const DEFAULT_HUB_URL = "http://127.0.0.1:8080";

const state = {
  hubUrl: DEFAULT_HUB_URL,
  hubSecret: "",
  hubReachable: false,
  hubAuthError: false,
  tabStatus: null,
};

const $ = (id) => document.getElementById(id);

function setStatus(message, kind = "wait") {
  const el = $("statusBox");
  el.textContent = message;
  el.className = `status ${kind}`;
}

function setHubIndicator(ok, label) {
  $("hubDot").className = ok ? "dot ok" : "dot";
  $("hubLabel").textContent = label;
}

async function loadSavedHubConfig() {
  try {
    const stored = await chrome.storage.local.get(["hubUrl", "hubSecret"]);
    if (stored?.hubUrl) {
      state.hubUrl = stored.hubUrl;
    }
    if (typeof stored?.hubSecret === "string") {
      state.hubSecret = stored.hubSecret;
    }
  } catch {
    // Fallback to defaults.
  }
  $("hubUrlInput").value = state.hubUrl;
  if ($("hubSecretInput")) {
    $("hubSecretInput").value = state.hubSecret;
  }
}

async function checkHubHealth() {
  state.hubAuthError = false;
  try {
    const headers = { "X-Vinted-Hub-Ext": "1" };
    if (state.hubSecret) {
      headers["X-Extension-Secret"] = state.hubSecret;
    }
    const resp = await fetch(`${state.hubUrl}/api/ext/ping`, {
      signal: AbortSignal.timeout(2500),
      headers,
    });
    if (resp.ok) {
      state.hubReachable = true;
      setHubIndicator(true, "Hub Online");
      return true;
    }
    if (resp.status === 403) {
      state.hubAuthError = true;
      state.hubReachable = false;
      setHubIndicator(false, "Secret Required");
      return false;
    }
  } catch {
    // Offline or unreachable.
  }
  state.hubReachable = false;
  setHubIndicator(false, "Hub Offline");
  return false;
}

async function refreshPopupState() {
  const [hubOk, tabStatus] = await Promise.all([
    checkHubHealth(),
    chrome.runtime.sendMessage({ action: "getTabStatus" }),
  ]);
  state.tabStatus = tabStatus || {};

  const hasTab = Boolean(state.tabStatus.hasVintedTab);
  const canWatch = Boolean(hubOk && state.tabStatus.activeIsCatalog && state.tabStatus.activeCatalogUrl);

  $("connectBtn").disabled = !(hubOk && hasTab);
  $("watchBtn").disabled = !canWatch;

  if (state.hubAuthError) {
    setStatus("Hub rejected request (403). Enter matching Extension Secret and click Save.", "err");
  } else if (!hubOk) {
    setStatus(`Local Hub not reachable at ${state.hubUrl}. Start vinted-monitor with -web.`, "err");
  } else if (!hasTab) {
    setStatus("Hub online. Open a logged-in Vinted tab to connect your account.", "wait");
  } else if (canWatch) {
    setStatus(
      `Ready (${state.tabStatus.market.toUpperCase()}). Active Vinted search detected — click "Watch Current Vinted Search" or Connect.`,
      "ok"
    );
  } else {
    setStatus(
      `Vinted tab detected (${state.tabStatus.market.toUpperCase()} · ${state.tabStatus.baseUrl}). Click Connect to sync.`,
      "ok"
    );
  }
}

document.addEventListener("DOMContentLoaded", async () => {
  await loadSavedHubConfig();
  await refreshPopupState();

  $("saveHubBtn").addEventListener("click", async () => {
    const raw = $("hubUrlInput").value.trim().replace(/\/+$/, "");
    const secret = ($("hubSecretInput")?.value || "").trim();
    try {
      const parsed = new URL(raw);
      if (parsed.protocol !== "http:" || (parsed.hostname !== "127.0.0.1" && parsed.hostname !== "localhost")) {
        setStatus("Only http://localhost or http://127.0.0.1 Hub URLs are permitted.", "err");
        return;
      }
      state.hubUrl = parsed.origin;
      state.hubSecret = secret;
      $("hubUrlInput").value = state.hubUrl;
      await chrome.storage.local.set({ hubUrl: state.hubUrl, hubSecret: state.hubSecret });
      await refreshPopupState();
    } catch {
      setStatus("Enter a valid Hub URL (e.g. http://127.0.0.1:8080).", "err");
    }
  });

  $("connectBtn").addEventListener("click", async () => {
    const btn = $("connectBtn");
    btn.disabled = true;
    btn.textContent = "Syncing...";
    setStatus("Verifying Vinted account session...", "wait");

    const res = await chrome.runtime.sendMessage({
      action: "syncSessionToHub",
      hubUrl: state.hubUrl,
      hubSecret: state.hubSecret,
    });
    if (res?.ok) {
      const user = res.session?.username || res.user?.login || "connected";
      setStatus(`Connected as @${user} (${(res.session?.market || "").toUpperCase()})`, "ok");
      btn.textContent = "Re-sync Vinted Account";
      btn.disabled = false;
    } else {
      setStatus(res?.error || "Connection failed.", "err");
      btn.textContent = "Connect & Sync Vinted Account";
      btn.disabled = false;
    }
  });

  $("watchBtn").addEventListener("click", async () => {
    const btn = $("watchBtn");
    btn.disabled = true;
    btn.textContent = "Adding Watch...";
    const res = await chrome.runtime.sendMessage({
      action: "watchCatalogUrl",
      hubUrl: state.hubUrl,
      hubSecret: state.hubSecret,
      url: state.tabStatus?.activeCatalogUrl || "",
    });
    if (res?.ok) {
      const name = res.watch?.name || "watch";
      setStatus(
        res.created ? `Added live watch "${name}" to Hub.` : `Watch "${name}" is already monitored.`,
        "ok"
      );
      btn.textContent = "Watch Added";
    } else {
      setStatus(res?.error || "Failed to add watch.", "err");
      btn.textContent = "Watch Current Vinted Search";
      btn.disabled = false;
    }
  });

  $("openHubBtn").addEventListener("click", () => {
    chrome.tabs.create({ url: state.hubUrl });
  });
});
