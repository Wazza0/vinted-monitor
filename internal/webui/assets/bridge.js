// Client for the companion browser extension. The dashboard never sees Vinted cookies:
// it posts a request to the page, the extension runs it in the user's own Vinted tab.
import { api, toast } from "./ui.js";
import { emit } from "./store.js";

export const ext = { ready: false, version: "", session: null };

const pending = new Map();
let nextId = 1;

const post = (message) => window.postMessage(message, window.location.origin);

window.addEventListener("message", (event) => {
  if (event.source !== window || event.origin !== window.location.origin) return;
  const msg = event.data;
  if (!msg || typeof msg !== "object") return;
  if (msg.type === "vmh:ready") {
    ext.ready = true;
    ext.version = msg.version || ext.version;
    emit("ext", ext);
  } else if (msg.type === "vmh:response" && pending.has(msg.requestId)) {
    const { resolve, timer } = pending.get(msg.requestId);
    clearTimeout(timer);
    pending.delete(msg.requestId);
    resolve(msg.result);
  }
});

export const ping = () => post({ type: "vmh:ping" });

async function ensureReady() {
  for (let i = 0; i < 8 && !ext.ready; i++) {
    if (i % 4 === 0) ping();
    await new Promise((resolve) => setTimeout(resolve, 150));
  }
  if (!ext.ready) throw new Error("Browser extension not detected. Install it from Tools, then reload this page.");
}

async function request(type, payload = {}, timeoutMs = 15000) {
  await ensureReady();
  return new Promise((resolve, reject) => {
    const requestId = `req_${Date.now()}_${nextId++}`;
    const timer = setTimeout(() => {
      pending.delete(requestId);
      reject(new Error("The browser extension did not respond. Reload this page and your Vinted tab."));
    }, timeoutMs);
    pending.set(requestId, { resolve, timer });
    post({ type, requestId, ...payload });
  });
}

export function setSession(session) {
  ext.session = session;
  emit("ext", ext);
}

export async function tabStatus() {
  const res = await request("vmh:tab-status", {}, 4000);
  ext.version = res?.version || ext.version;
  emit("ext", ext);
  return res || {};
}

export async function syncSession() {
  const res = await request("vmh:sync-session");
  if (!res?.ok) throw new Error(res?.error || "Couldn't read your Vinted session");
  setSession(res.session);
  toast(`Connected as @${res.session?.username || "unknown"}`);
}

export async function disconnect() {
  setSession((await api("/api/hub/ext/disconnect", { method: "POST", body: {} })).session);
}

/** Call a Vinted endpoint from the user's own logged-in tab. */
export async function vinted(method, path, body = null, market = "") {
  const res = await request("vmh:vinted-call", { method, path, body, market });
  if (!res || res.error) throw new Error(res?.error || "Vinted request failed");
  if (!res.ok) throw new Error(res.data?.message || res.text || `Vinted returned HTTP ${res.status}`);
  if (typeof res.data?.code === "number" && res.data.code !== 0) {
    throw new Error(res.data.message || `Vinted returned error code ${res.data.code}`);
  }
  return res;
}

const id = (value) => encodeURIComponent(String(value));

export const amount = (price) => Number((typeof price === "object" ? price?.amount : price) || 0);
export const currencyOf = (price, fallback) => (typeof price === "object" ? price?.currency_code : fallback) || "GBP";

/**
 * Vinted's item PUT replaces the whole record, so colours, photos and price are read
 * first and sent back with the change.
 */
export async function updateListing(itemId, fields) {
  const path = `/api/v2/item_upload/items/${id(itemId)}`;
  const current = (await vinted("GET", path)).data?.item;
  const item = { ...fields };
  if (current) {
    item.color_ids ||= [current.color1_id, current.color2_id].filter(Boolean);
    if (!item.assigned_photos && current.photos?.length) {
      item.assigned_photos = current.photos.map((p) => ({ id: p.id, orientation: p.orientation || 0 }));
    }
    if (item.price == null && current.price != null) item.price = amount(current.price);
  }
  return vinted("PUT", path, { item });
}

export const acceptOffer = (txn) => vinted("POST", `/api/v2/transactions/${id(txn)}/accept`);

export async function rejectOffer(txn) {
  try {
    return await vinted("POST", `/api/v2/transactions/${id(txn)}/reject`);
  } catch {
    return vinted("DELETE", `/api/v2/transactions/${id(txn)}`);
  }
}

export const sendOffer = (txn, price, currency) =>
  vinted("POST", `/api/v2/transactions/${id(txn)}/offer_requests`, { offer_request: { price: String(price), currency } });

export const sendMessage = (conversation, text) =>
  vinted("POST", `/api/v2/conversations/${id(conversation)}/replies`, {
    reply: { body: text, photo_temp_uuids: null, is_personal_data_sharing_check_skipped: false },
  });

export const replyToReview = (review, text) => vinted("PUT", `/api/v2/user_feedbacks/${id(review)}/comment`, { comment: text });

export async function generateLabel(txn, sellerAddressId, labelType = "printable") {
  let address = sellerAddressId;
  if (!address) {
    const res = await vinted("GET", "/api/v2/user_addresses/default_shipping_address");
    address = res.data?.id || res.data?.user_address?.id;
  }
  if (!address) throw new Error("Set a default shipping address in your Vinted account first.");
  return vinted("PUT", `/api/v2/transactions/${id(txn)}/shipment/order`, {
    seller_address_id: address, drop_off_type: null, label_type: labelType || "printable",
  });
}

export const labelURL = async (shipment) => (await vinted("GET", `/api/v2/shipments/${id(shipment)}/label_url`)).data?.label_url || "";

export async function currentUserId() {
  const uid = (await vinted("GET", "/api/v2/users/current")).data?.user?.id;
  if (!uid) throw new Error("Log in to Vinted in another tab first.");
  return uid;
}

export function runQueued({ action, payload: p = {} }) {
  switch (action) {
    case "update_price":
      return updateListing(p.item_id, { price: Number(p.price) });
    case "send_offer":
      if (!p.transaction_id) throw new Error("send_offer needs a transaction_id");
      return sendOffer(p.transaction_id, p.offer_price, p.currency || "GBP");
    case "send_message":
      return sendMessage(p.conversation_id, p.message);
    case "reply_review":
      return replyToReview(p.review_id, p.reply);
    case "accept_offer":
      return acceptOffer(p.transaction_id);
    case "reject_offer":
      return rejectOffer(p.transaction_id);
    case "generate_label":
      return generateLabel(p.transaction_id, p.seller_address_id, p.label_type);
    case "delete_listing":
      return vinted("DELETE", `/api/v2/items/${id(p.item_id)}`);
    default:
      throw new Error(`Unsupported action: ${action}`);
  }
}
