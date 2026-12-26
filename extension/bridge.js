/**
 * Vinted Monitor Hub — Dashboard Content Script Bridge (ISOLATED world)
 *
 * Activates exclusively on local Vinted Monitor Hub pages declaring:
 *   <meta name="vinted-monitor-hub" content="1">
 *
 * Relays same-origin window.postMessage commands between the Hub Web UI and
 * the Manifest V3 background service worker using correlation request IDs.
 */

(() => {
  const VERSION = chrome.runtime.getManifest().version;
  let active = false;

  function isHubPage() {
    return Boolean(document.querySelector('meta[name="vinted-monitor-hub"][content="1"]'));
  }

  function announceReady() {
    if (!active) return;
    window.postMessage(
      {
        type: "vmh:ready",
        version: VERSION,
      },
      window.location.origin
    );
  }

  function activateIfHub() {
    if (active) return true;
    if (!isHubPage()) return false;
    active = true;
    announceReady();
    setTimeout(announceReady, 300);
    setTimeout(announceReady, 1200);
    return true;
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", activateIfHub, { once: true });
  } else {
    activateIfHub();
  }

  window.addEventListener("message", async (event) => {
    if (event.source !== window || event.origin !== window.location.origin) {
      return;
    }
    const msg = event.data;
    if (!msg || typeof msg !== "object" || typeof msg.type !== "string") {
      return;
    }
    if (!msg.type.startsWith("vmh:")) {
      return;
    }
    if (!activateIfHub()) {
      return;
    }

    if (msg.type === "vmh:ping") {
      announceReady();
      return;
    }

    const requestId = msg.requestId || null;
    const reply = (result) => {
      window.postMessage(
        {
          type: "vmh:response",
          requestId,
          result,
        },
        window.location.origin
      );
    };

    try {
      let response;
      switch (msg.type) {
        case "vmh:version":
          response = await chrome.runtime.sendMessage({ action: "getVersion" });
          break;
        case "vmh:tab-status":
          response = await chrome.runtime.sendMessage({ action: "getTabStatus" });
          break;
        case "vmh:vinted-call":
          response = await chrome.runtime.sendMessage({
            action: "callVintedAPI",
            method: msg.method || "GET",
            path: msg.path || "",
            body: msg.body ?? null,
            market: msg.market || "",
          });
          break;
        case "vmh:sync-session":
          response = await chrome.runtime.sendMessage({
            action: "syncSessionToHub",
            hubUrl: window.location.origin,
          });
          break;
        default:
          return;
      }
      reply(response);
    } catch (err) {
      reply({ ok: false, error: err?.message || String(err) });
    }
  });
})();
