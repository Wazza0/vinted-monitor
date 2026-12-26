// Shared client state and a tiny event bus between views.
import { api, money, prefs } from "./ui.js";

export const store = { state: null, config: null, online: true };

const bus = new EventTarget();
export const on = (type, fn) => bus.addEventListener(type, (e) => fn(e.detail));
export const emit = (type, detail) => bus.dispatchEvent(new CustomEvent(type, { detail }));

export const go = (tab) => {
  window.location.hash = `#/${tab}`;
};

export async function refreshState() {
  try {
    store.state = await api("/api/state");
    store.online = true;
    emit("state", store.state);
  } catch (err) {
    store.online = false;
    emit("offline", err);
    throw err;
  }
}

export function setConfig(config) {
  store.config = config;
  emit("config", config);
}

export const loadConfig = async () => setConfig(await api("/api/config"));

export const currency = () => store.state?.default_currency || "GBP";
export const cash = (value, opts) => money(value, currency(), opts);

export function marketPairs(long = true) {
  return (store.state?.markets || []).map((m) => [m.code, long ? `${m.code.toUpperCase()} · ${m.domain}` : m.code.toUpperCase()]);
}

/** What the user typically pays to have a purchase delivered; subtracted from estimated profit. */
export const postage = () => Number(prefs.get("postage", 0)) || 0;

export async function saveMute(mute) {
  setConfig(await api("/api/mute", { method: "PUT", body: mute }));
  emit("mute", store.config.mute);
}
