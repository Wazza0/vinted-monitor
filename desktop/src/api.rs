//! Typed client for the hub's local HTTP API. Every call blocks, so call it off the UI thread.

use std::{
    collections::BTreeMap,
    io::{BufRead, BufReader, Write},
    net::{SocketAddr, TcpStream},
    time::Duration,
};

use anyhow::{Context as _, Result, anyhow, bail};
use jiff::Timestamp;
use serde::{Deserialize, Deserializer, Serialize, de::DeserializeOwned};
use serde_json::{Value, json};

/// How many recent matches the hub keeps, and so how many are worth asking for.
pub const HISTORY: usize = 200;

// --- Models ---

/// Go writes empty lists and maps as `null`.
fn nullable<'de, D: Deserializer<'de>, T: Default + Deserialize<'de>>(d: D) -> Result<T, D::Error> {
    Ok(Option::<T>::deserialize(d)?.unwrap_or_default())
}

#[derive(Clone, Debug, Default, Deserialize)]
#[serde(default)]
pub struct State {
    #[serde(deserialize_with = "nullable")]
    pub feeds: Vec<Feed>,
    #[serde(deserialize_with = "nullable")]
    pub proxy_pools: BTreeMap<String, Pool>,
    pub total_matches: i64,
    pub hub_counts: Counts,
}

#[derive(Clone, Debug, Default, Deserialize)]
#[serde(default)]
pub struct Feed {
    pub market: String,
    pub query: String,
    #[serde(deserialize_with = "nullable")]
    pub watches: Vec<String>,
    pub last_status: String,
    pub last_error: String,
    pub avg_latency_ms: i64,
    pub current_interval_ms: i64,
    pub cooldown_until: Option<Timestamp>,
}

#[derive(Clone, Debug, Default, Deserialize)]
#[serde(default)]
pub struct Pool {
    pub total: usize,
    pub healthy: usize,
    pub proxied: bool,
    #[serde(deserialize_with = "nullable")]
    pub slots: Vec<Slot>,
}

#[derive(Clone, Debug, Default, Deserialize)]
#[serde(default)]
pub struct Slot {
    pub label: String,
    pub healthy: bool,
    pub requests: i64,
    pub errors: i64,
    pub last_latency_ms: i64,
    pub last_status: String,
}

#[derive(Clone, Debug, Default, Deserialize)]
#[serde(default)]
pub struct Counts {
    pub open_deals: usize,
    pub to_ship: usize,
    pub needs_cost: usize,
}

#[derive(Clone, Debug, Default, Deserialize)]
#[serde(default)]
pub struct Config {
    /// Kept as raw JSON so saving a change never drops a field this app does not know about.
    #[serde(deserialize_with = "nullable")]
    pub watches: Vec<Value>,
    pub proxies: Proxies,
}

#[derive(Clone, Debug, Default, Deserialize)]
#[serde(default)]
pub struct Proxies {
    pub mode: String,
    #[serde(deserialize_with = "nullable")]
    pub urls_masked: Vec<String>,
    #[serde(deserialize_with = "nullable")]
    pub market_urls_masked: BTreeMap<String, Vec<String>>,
    pub count: usize,
    pub file: String,
    pub scale_interval: bool,
}

impl Proxies {
    pub fn on(&self) -> bool {
        self.mode == "proxy"
    }

    /// Without any proxies the hub would quietly poll directly, even in proxy mode.
    pub fn usable(&self) -> bool {
        self.count > 0 || !self.file.is_empty()
    }
}

#[derive(Clone, Debug, Default, Deserialize)]
#[serde(default)]
pub struct Match {
    pub watch: String,
    pub market: String,
    pub item_id: i64,
    pub title: String,
    pub price: String,
    pub total_price: String,
    pub currency: String,
    pub brand: String,
    pub details: String,
    pub seller: String,
    pub url: String,
    pub image_url: String,
    pub detected_at: Option<Timestamp>,
    pub resale_price: Option<f64>,
    pub est_profit: Option<f64>,
}

#[derive(Clone, Debug, Default, Deserialize)]
#[serde(default)]
pub struct Deal {
    pub id: i64,
    pub item_id: i64,
    pub market: String,
    pub title: String,
    pub brand: String,
    pub details: String,
    pub url: String,
    pub image_url: String,
    pub listed_price: f64,
    pub total_price: f64,
    pub currency: String,
    pub est_profit: Option<f64>,
    pub est_roi_percent: Option<f64>,
    pub status: String,
}

#[derive(Clone, Debug, Default, Deserialize)]
#[serde(default)]
pub struct Item {
    pub id: i64,
    pub title: String,
    pub price: f64,
    pub buy_price: Option<f64>,
    pub currency: String,
    pub brand: String,
    pub size: String,
    pub status: String,
    pub vinted_url: String,
    pub views: i64,
    pub favourites: i64,
    #[serde(deserialize_with = "nullable")]
    pub photos: Vec<String>,
    pub listed_at: Option<Timestamp>,
    pub created_at: Option<Timestamp>,
}

#[derive(Clone, Debug, Default, Deserialize)]
#[serde(default)]
pub struct Order {
    pub id: i64,
    pub item_title: String,
    pub item_photo: String,
    pub buyer_name: String,
    pub buyer_username: String,
    pub sale_price: f64,
    pub profit: Option<f64>,
    pub currency: String,
    pub status: String,
    pub created_at: Option<Timestamp>,
}

/// The `seller` part of the analytics report.
#[derive(Clone, Debug, Default, Deserialize)]
#[serde(default)]
pub struct Report {
    pub currency: String,
    pub revenue: f64,
    pub total_profit: f64,
    pub roi_percent: f64,
    pub sales_count: i64,
    pub active_inventory: i64,
    pub inventory_list_value: f64,
    pub inventory_cost_basis: f64,
    pub sell_through_rate: f64,
}

/// Everything the selling pages show, read in one go.
#[derive(Clone, Debug, Default)]
pub struct Books {
    pub config: Config,
    pub deals: Vec<Deal>,
    pub items: Vec<Item>,
    pub orders: Vec<Order>,
    pub report: Report,
}

/// `PUT /api/proxies` replaces the whole section, so every field left out here would be wiped.
#[derive(Clone, Debug, Default, Serialize)]
pub struct ProxyUpdate {
    pub mode: &'static str,
    pub keep_urls: bool,
    pub keep_market_urls: bool,
    pub file: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub scale_interval: Option<bool>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub urls: Vec<String>,
    #[serde(skip_serializing_if = "BTreeMap::is_empty")]
    pub market_urls: BTreeMap<String, Vec<String>>,
}

impl ProxyUpdate {
    /// Keeps every saved proxy and setting.
    pub fn keep(current: &Proxies, on: bool) -> Self {
        Self {
            mode: if on { "proxy" } else { "direct" },
            keep_urls: true,
            keep_market_urls: true,
            file: current.file.clone(),
            ..Self::default()
        }
    }
}

// --- Client ---

#[derive(Clone)]
pub struct Api {
    pub addr: SocketAddr,
    agent: ureq::Agent,
}

impl Api {
    pub fn new(addr: SocketAddr) -> Self {
        let agent = ureq::Agent::config_builder()
            .timeout_global(Some(Duration::from_secs(15)))
            .http_status_as_error(false)
            .proxy(None)
            .build()
            .into();
        Self { addr, agent }
    }

    pub fn url(&self, path: &str) -> String {
        format!("http://{}{path}", self.addr)
    }

    fn read<T: DeserializeOwned>(mut res: ureq::http::Response<ureq::Body>) -> Result<T> {
        if res.status().is_success() {
            return res.body_mut().read_json().context("unexpected reply from the hub");
        }
        let status = res.status();
        let body: Value = res.body_mut().read_json().unwrap_or_default();
        match body["error"].as_str() {
            Some(message) => bail!("{message}"),
            None => bail!("the hub replied {status}"),
        }
    }

    fn get<T: DeserializeOwned>(&self, path: &str) -> Result<T> {
        Self::read(self.agent.get(self.url(path)).call()?)
    }

    /// Reads one list out of a reply such as `{"deals": [...], "total": 3}`.
    fn list<T: DeserializeOwned>(&self, path: &str, key: &str) -> Result<Vec<T>> {
        let mut body: Value = self.get(path)?;
        let list = body[key].take();
        Ok(serde_json::from_value::<Option<Vec<T>>>(list)?.unwrap_or_default())
    }

    /// Succeeds only for a vinted-monitor hub, not for whatever else may use the port.
    pub fn probe(&self) -> Result<State> {
        let body: Value = self.get("/api/state")?;
        if !body["hub_persisted"].is_boolean() {
            bail!("{} is used by another program", self.addr);
        }
        Ok(serde_json::from_value(body)?)
    }

    pub fn state(&self) -> Result<State> {
        self.get("/api/state")
    }

    pub fn matches(&self) -> Result<Vec<Match>> {
        self.list(&format!("/api/matches?limit={HISTORY}"), "matches")
    }

    pub fn books(&self) -> Result<Books> {
        let mut analytics: Value = self.get("/api/hub/analytics?days=30")?;
        Ok(Books {
            config: self.get("/api/config")?,
            deals: self.list("/api/hub/deals", "deals")?,
            items: self.list("/api/hub/inventory", "items")?,
            orders: self.list("/api/hub/orders", "orders")?,
            report: serde_json::from_value(analytics["seller"].take()).unwrap_or_default(),
        })
    }

    pub fn put_proxies(&self, update: &ProxyUpdate) -> Result<Config> {
        Self::read(self.agent.put(self.url("/api/proxies")).send_json(update)?)
    }

    /// Fetches one listing through the first saved proxy and returns the latency in milliseconds.
    pub fn test_proxy(&self, market: &str) -> Result<i64> {
        let body = json!({ "market": market });
        let reply: Value = Self::read(self.agent.post(self.url("/api/proxies/test")).send_json(body)?)?;
        Ok(reply["latency_ms"].as_i64().unwrap_or_default())
    }

    pub fn put_watches(&self, watches: &[Value]) -> Result<Config> {
        let body = json!({ "watches": watches });
        Self::read(self.agent.put(self.url("/api/watches")).send_json(body)?)
    }

    /// Turns a Vinted search address into a watch, without saving it.
    pub fn import_watch(&self, address: &str) -> Result<Value> {
        let body = json!({ "url": address });
        let mut reply: Value = Self::read(self.agent.post(self.url("/api/watches/import-url")).send_json(body)?)?;
        match reply["watch"].take() {
            Value::Null => Err(anyhow!("unexpected reply from the hub")),
            watch => Ok(watch),
        }
    }

    pub fn save_deal(&self, deal: &Value) -> Result<()> {
        Self::read::<Value>(self.agent.post(self.url("/api/hub/deals")).send_json(deal)?).map(drop)
    }

    pub fn pass_deal(&self, id: i64) -> Result<()> {
        let path = self.url(&format!("/api/hub/deals/{id}"));
        Self::read::<Value>(self.agent.patch(path).send_json(json!({ "status": "passed" }))?).map(drop)
    }

    /// Marks a deal as bought and moves it into inventory.
    pub fn buy_deal(&self, id: i64) -> Result<()> {
        let path = self.url(&format!("/api/hub/deals/{id}/promote"));
        Self::read::<Value>(self.agent.post(path).send_empty()?).map(drop)
    }

    /// Opens the live match stream. HTTP/1.0 keeps the reply free of chunk framing.
    pub fn events(&self) -> Result<TcpStream> {
        let mut socket = TcpStream::connect_timeout(&self.addr, Duration::from_secs(3))?;
        // The hub sends a keepalive every 25 seconds, so a longer silence means it is gone.
        socket.set_read_timeout(Some(Duration::from_secs(60)))?;
        let request = format!("GET /api/events HTTP/1.0\r\nHost: {}\r\n\r\n", self.addr);
        socket.write_all(request.as_bytes())?;
        Ok(socket)
    }
}

/// Calls `on_open` once the stream is accepted, then `on_match` for every match until it ends.
pub fn read_events(socket: TcpStream, on_open: impl FnOnce(), mut on_match: impl FnMut(Match)) -> Result<()> {
    let mut lines = BufReader::new(socket).lines();
    let status = lines.next().context("no reply")??;
    if status.split(' ').nth(1) != Some("200") {
        bail!("the hub refused the live stream: {status}");
    }
    for line in lines.by_ref() {
        if line?.is_empty() {
            break; // End of the headers.
        }
    }
    on_open();
    for line in lines {
        if let Some(data) = line?.strip_prefix("data: ")
            && let Ok(found) = serde_json::from_str(data)
        {
            on_match(found);
        }
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::{net::TcpListener, thread};

    #[test]
    fn go_nulls_become_empty() {
        let state: State = serde_json::from_str(r#"{"feeds":null,"proxy_pools":null,"total_matches":3}"#).unwrap();
        assert!(state.feeds.is_empty() && state.proxy_pools.is_empty());
        assert_eq!(state.total_matches, 3);
        let config: Config = serde_json::from_str(r#"{"watches":null,"proxies":{"mode":"direct","count":0}}"#).unwrap();
        assert!(!config.proxies.on() && !config.proxies.usable());
    }

    #[test]
    fn switching_mode_keeps_saved_proxies() {
        let current = Proxies { file: "proxies.txt".into(), count: 2, ..Default::default() };
        let body = serde_json::to_value(ProxyUpdate::keep(&current, true)).unwrap();
        assert_eq!(
            body,
            json!({ "mode": "proxy", "keep_urls": true, "keep_market_urls": true, "file": "proxies.txt" })
        );
    }

    #[test]
    fn events_skip_headers_and_keepalives() {
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let addr = listener.local_addr().unwrap();
        let server = thread::spawn(move || {
            let (mut socket, _) = listener.accept().unwrap();
            // Closing with unread bytes would reset the connection.
            let asked = BufReader::new(&socket).lines().map(Result::unwrap);
            let asked = asked.take_while(|line| !line.is_empty()).collect::<Vec<_>>();
            assert_eq!(asked[0], "GET /api/events HTTP/1.0");
            socket
                .write_all(
                    b"HTTP/1.0 200 OK\r\nContent-Type: text/event-stream\r\n\r\n: connected\n\n\
                      event: match\ndata: {\"item_id\":7,\"title\":\"Tee\",\"est_profit\":4.5}\n\n: keepalive\n\n",
                )
                .unwrap();
        });
        let (mut opened, mut found) = (false, Vec::new());
        read_events(Api::new(addr).events().unwrap(), || opened = true, |m| found.push(m)).unwrap();
        server.join().unwrap();
        assert!(opened);
        assert_eq!(found.len(), 1);
        assert_eq!((found[0].item_id, found[0].est_profit), (7, Some(4.5)));
    }
}
