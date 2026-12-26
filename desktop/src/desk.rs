//! The app's state and everything the user can do to it.

use std::{
    cmp::Reverse,
    collections::{BTreeMap, HashSet},
    time::Duration,
};

use anyhow::{Result, bail};
use futures::{StreamExt as _, channel::mpsc};
use gpui::{Context, SharedString, UniformListScrollHandle, px};
use serde_json::Value;

use crate::{
    api::{Api, Books, Proxies, ProxyUpdate, State},
    link::{Event, Link},
    photos::Photos,
    stream::{self, Stream},
    ui::Icon,
};

#[derive(Clone, Copy, Debug, PartialEq)]
pub enum Page {
    Live,
    Watches,
    Deals,
    Inventory,
    Orders,
    Proxies,
}

impl Page {
    pub const ALL: [Self; 6] = [Self::Live, Self::Watches, Self::Deals, Self::Inventory, Self::Orders, Self::Proxies];

    pub fn title(self) -> &'static str {
        match self {
            Self::Live => "Live",
            Self::Watches => "Watches",
            Self::Deals => "Deals",
            Self::Inventory => "Inventory",
            Self::Orders => "Orders",
            Self::Proxies => "Proxies",
        }
    }

    pub fn icon(self) -> Icon {
        match self {
            Self::Live => Icon::Live,
            Self::Watches => Icon::Watches,
            Self::Deals => Icon::Bookmark,
            Self::Inventory => Icon::Inventory,
            Self::Orders => Icon::Orders,
            Self::Proxies => Icon::Proxies,
        }
    }
}

pub enum Status {
    Starting,
    Online,
    Offline(SharedString),
}

pub struct Toast {
    pub text: SharedString,
    pub failed: bool,
    id: usize,
}

pub struct Desk {
    pub link: Link,
    pub api: Option<Api>,
    pub status: Status,
    pub page: Page,
    pub state: State,
    pub books: Books,
    pub stream: Stream,
    pub photos: Photos,
    pub paused: bool,
    pub hovering: bool,
    /// Listings opened in this session, shown dimmed.
    pub opened: HashSet<String>,
    /// Deals saved here that the next read of the books will confirm.
    pub saving: HashSet<String>,
    /// The mode being switched to, until the hub confirms it.
    pub switching: Option<bool>,
    pub testing: bool,
    pub toast: Option<Toast>,
    pub scroll: UniformListScrollHandle,
    toasts: usize,
}

impl Desk {
    pub fn new(link: Link, mut events: mpsc::UnboundedReceiver<Event>, cx: &mut Context<Self>) -> Self {
        cx.spawn(async move |this, cx| {
            while let Some(event) = events.next().await {
                if this.update(cx, |this, cx| this.apply(event, cx)).is_err() {
                    return;
                }
            }
        })
        .detach();

        let (done, mut photos) = mpsc::unbounded();
        cx.spawn(async move |this, cx| {
            while let Some(photo) = photos.next().await {
                let shown = this.update(cx, |this, cx| {
                    this.photos.loaded(photo, cx);
                    cx.notify();
                });
                if shown.is_err() {
                    return;
                }
            }
        })
        .detach();

        link.start();
        Self {
            link,
            api: None,
            status: Status::Starting,
            page: Page::Live,
            state: State::default(),
            books: Books::default(),
            stream: Stream::default(),
            photos: Photos::new(cx.svg_renderer(), done),
            paused: false,
            hovering: false,
            opened: HashSet::new(),
            saving: HashSet::new(),
            switching: None,
            testing: false,
            toast: None,
            scroll: UniformListScrollHandle::new(),
            toasts: 0,
        }
    }

    fn apply(&mut self, event: Event, cx: &mut Context<Self>) {
        match event {
            Event::Online(api) => {
                self.api = Some(api);
                self.status = Status::Online;
                self.stream.clear();
            }
            Event::Offline(reason) => {
                self.api = None;
                self.status = Status::Offline(reason.into());
            }
            Event::State(state) => self.state = state,
            Event::Books(books) => {
                self.books = *books;
                self.saving.clear();
            }
            Event::Matches(matches) => {
                let hold = self.holding();
                self.stream.receive(matches, hold);
            }
        }
        cx.notify();
    }

    pub fn retry(&mut self, cx: &mut Context<Self>) {
        self.status = Status::Starting;
        self.link.start();
        cx.notify();
    }

    // --- Live figures ---

    /// Healthy and total proxies of the largest pool. Markets normally share one list.
    pub fn pool(&self) -> Option<(usize, usize)> {
        let pools = self.state.proxy_pools.values().filter(|pool| pool.proxied);
        // The hub never rests a lone proxy, so also ask whether its last request worked.
        let working = |pool: &crate::api::Pool| {
            pool.slots.iter().filter(|slot| slot.healthy && matches!(&*slot.last_status, "ok" | "ready")).count()
        };
        pools.map(|pool| (working(pool), pool.total)).max_by_key(|(healthy, total)| (*total, Reverse(*healthy)))
    }

    /// The fastest feed's current interval, already scaled across the proxy pool.
    pub fn cadence_ms(&self) -> i64 {
        self.state.feeds.iter().map(|feed| feed.current_interval_ms).filter(|ms| *ms > 0).min().unwrap_or_default()
    }

    pub fn latency_ms(&self) -> i64 {
        let timed = self.state.feeds.iter().map(|feed| feed.avg_latency_ms).filter(|ms| *ms > 0);
        let (sum, count) = timed.fold((0, 0), |(sum, count), ms| (sum + ms, count + 1));
        if count == 0 { 0 } else { sum / count }
    }

    pub fn proxied(&self) -> bool {
        self.switching.unwrap_or_else(|| self.books.config.proxies.on())
    }

    // --- Stream ---

    /// New cards wait while the user is aiming at one.
    fn holding(&self) -> bool {
        let scrolled = self.scroll.0.borrow().base_handle.offset().y < px(-8.);
        self.page == Page::Live && (self.hovering || scrolled) || self.paused
    }

    pub fn release_if_idle(&mut self) {
        if !self.holding() {
            self.stream.release();
        }
    }

    pub fn show_waiting(&mut self, cx: &mut Context<Self>) {
        self.stream.release();
        self.scroll_to_top();
        cx.notify();
    }

    pub fn scroll_to_top(&mut self) {
        // A fresh handle starts at the top.
        self.scroll = UniformListScrollHandle::new();
    }

    // --- Actions ---

    pub fn go(&mut self, page: Page, cx: &mut Context<Self>) {
        if self.page != page {
            self.page = page;
            self.hovering = false;
            self.scroll_to_top();
            self.release_if_idle();
            self.link.refresh();
        }
        cx.notify();
    }

    pub fn say(&mut self, text: impl Into<SharedString>, failed: bool, cx: &mut Context<Self>) {
        self.toasts += 1;
        let id = self.toasts;
        self.toast = Some(Toast { text: text.into(), failed, id });
        let timer = cx.background_executor().timer(Duration::from_secs(if failed { 7 } else { 3 }));
        cx.spawn(async move |this, cx| {
            timer.await;
            this.update(cx, |this, cx| {
                if this.toast.as_ref().is_some_and(|toast| toast.id == id) {
                    this.toast = None;
                    cx.notify();
                }
            })
            .ok();
        })
        .detach();
        cx.notify();
    }

    /// Runs a call off the UI thread, then `done` with its result. Reports a failure as a toast.
    fn ask<T: Send + 'static>(
        &mut self,
        cx: &mut Context<Self>,
        call: impl FnOnce(&Api) -> Result<T> + Send + 'static,
        done: impl FnOnce(&mut Self, Option<T>, &mut Context<Self>) + 'static,
    ) {
        let Some(api) = self.api.clone() else { return };
        let (reply, answer) = futures::channel::oneshot::channel();
        // A thread of its own, because testing a proxy can block for ten seconds.
        std::thread::spawn(move || _ = reply.send(call(&api)));
        cx.spawn(async move |this, cx| {
            let Ok(result) = answer.await else { return };
            this.update(cx, |this, cx| {
                let value = match result {
                    Ok(value) => Some(value),
                    Err(err) => {
                        this.say(format!("{err:#}"), true, cx);
                        None
                    }
                };
                done(this, value, cx);
                this.link.refresh();
                cx.notify();
            })
            .ok();
        })
        .detach();
        cx.notify();
    }

    /// Opens a listing in the browser. Only web addresses, since Windows would run anything else.
    pub fn open(&mut self, url: &str, key: Option<String>, cx: &mut Context<Self>) {
        if !(url.starts_with("https://") || url.starts_with("http://")) {
            return self.say("This one has no listing link", true, cx);
        }
        cx.open_url(url);
        self.opened.extend(key);
        cx.notify();
    }

    pub fn open_web_hub(&mut self, cx: &mut Context<Self>) {
        if let Some(api) = &self.api {
            cx.open_url(&api.url("/"));
        }
    }

    pub fn save_deal(&mut self, key: String, deal: Value, cx: &mut Context<Self>) {
        if is_saved(&self.books, &self.saving, &key) {
            return;
        }
        self.saving.insert(key.clone());
        self.ask(
            cx,
            move |api| api.save_deal(&deal),
            move |this, saved, cx| match saved {
                Some(()) => this.say("Saved to Deals", false, cx),
                None => _ = this.saving.remove(&key),
            },
        );
    }

    pub fn buy_deal(&mut self, id: i64, cx: &mut Context<Self>) {
        self.ask(
            cx,
            move |api| api.buy_deal(id),
            |this, bought, cx| {
                if bought.is_some() {
                    this.say("Moved to Inventory", false, cx);
                }
            },
        );
    }

    pub fn pass_deal(&mut self, id: i64, cx: &mut Context<Self>) {
        self.ask(cx, move |api| api.pass_deal(id), |_, _, _| {});
    }

    // --- Watches ---

    pub fn toggle_watch(&mut self, index: usize, cx: &mut Context<Self>) {
        let Some(watch) = self.books.config.watches.get_mut(index) else { return };
        watch["enabled"] = Value::Bool(!watch["enabled"].as_bool().unwrap_or(true));
        let watches = self.books.config.watches.clone();
        self.ask(
            cx,
            move |api| api.put_watches(&watches),
            |this, config, _| {
                if let Some(config) = config {
                    this.books.config = config;
                }
            },
        );
    }

    /// Adds the Vinted search on the clipboard as a watch.
    pub fn paste_watch(&mut self, cx: &mut Context<Self>) {
        let address = clipboard(cx);
        if !address.starts_with("http") {
            return self.say("Copy a Vinted search address first", true, cx);
        }
        self.ask(
            cx,
            move |api| {
                let mut watch = api.import_watch(&address)?;
                // Read the list again, so a change made in the browser is not lost.
                let mut watches = api.books()?.config.watches;
                let name = unique_name(watch["name"].as_str().unwrap_or("watch"), &watches);
                watch["name"] = Value::String(name.clone());
                watches.push(watch);
                Ok((name, api.put_watches(&watches)?))
            },
            |this, added, cx| {
                if let Some((name, config)) = added {
                    this.books.config = config;
                    this.say(format!("Added {name}"), false, cx);
                }
            },
        );
    }

    // --- Proxies ---

    fn put_proxies(&mut self, update: ProxyUpdate, message: String, cx: &mut Context<Self>) {
        self.switching = Some(update.mode == "proxy");
        self.ask(
            cx,
            move |api| api.put_proxies(&update),
            move |this, config, cx| {
                this.switching = None;
                if let Some(config) = config {
                    this.books.config = config;
                    this.say(message, false, cx);
                }
            },
        );
    }

    pub fn set_proxied(&mut self, on: bool, cx: &mut Context<Self>) {
        let current = &self.books.config.proxies;
        if self.switching.is_some() || on == current.on() {
            return;
        }
        if on && !current.usable() {
            self.go(Page::Proxies, cx);
            return self.say("Add proxies first", true, cx);
        }
        let message = if on { "Proxy mode on" } else { "Direct mode on" };
        self.put_proxies(ProxyUpdate::keep(current, on), message.into(), cx);
    }

    pub fn toggle_scaling(&mut self, cx: &mut Context<Self>) {
        let current = &self.books.config.proxies;
        let scale = !current.scale_interval;
        let update = ProxyUpdate { scale_interval: Some(scale), ..ProxyUpdate::keep(current, current.on()) };
        let message = if scale { "Speed scales with the pool" } else { "Speed no longer scales" };
        self.put_proxies(update, message.into(), cx);
    }

    /// Replaces the saved list with the proxies on the clipboard and turns proxy mode on.
    pub fn paste_proxies(&mut self, cx: &mut Context<Self>) {
        match pasted_proxies(&clipboard(cx), &self.books.config.proxies) {
            Ok((update, count)) => {
                let message = if count == 1 { "1 proxy on".into() } else { format!("{count} proxies on") };
                self.put_proxies(update, message, cx);
            }
            Err(err) => self.say(err.to_string(), true, cx),
        }
    }

    pub fn test_proxy(&mut self, cx: &mut Context<Self>) {
        if self.testing {
            return;
        }
        self.testing = true;
        let first = self.books.config.watches.first().and_then(|watch| watch["market"].as_str());
        let market = first.unwrap_or("uk").to_owned();
        self.ask(
            cx,
            move |api| api.test_proxy(&market),
            |this, latency, cx| {
                this.testing = false;
                if let Some(ms) = latency {
                    this.say(format!("First proxy works, {ms} ms"), false, cx);
                }
            },
        );
    }
}

pub fn is_saved(books: &Books, saving: &HashSet<String>, key: &str) -> bool {
    let in_books = |deal: &crate::api::Deal| deal.item_id != 0 && stream::key(&deal.market, deal.item_id) == key;
    saving.contains(key) || books.deals.iter().any(in_books)
}

fn clipboard(cx: &Context<Desk>) -> String {
    let text = cx.read_from_clipboard().and_then(|item| item.text());
    text.unwrap_or_default().trim().to_owned()
}

fn unique_name(name: &str, watches: &[Value]) -> String {
    let taken = |name: &str| watches.iter().any(|watch| watch["name"] == name);
    if !taken(name) {
        return name.to_owned();
    }
    (2..).map(|n| format!("{name}-{n}")).find(|name| !taken(name)).unwrap_or_default()
}

/// Reads one proxy per line. `fr=host:port` sets a proxy for one market.
fn pasted_proxies(text: &str, current: &Proxies) -> Result<(ProxyUpdate, usize)> {
    let mut urls = Vec::new();
    let mut markets = BTreeMap::<String, Vec<String>>::new();
    for line in text.lines().map(str::trim).filter(|line| !line.is_empty() && !line.starts_with('#')) {
        let (market, proxy) = match line.split_once('=') {
            Some((market, proxy)) if (2..=3).contains(&market.trim().len()) => (Some(market.trim()), proxy.trim()),
            _ => (None, line),
        };
        // The hub checks each address properly. This only stops an unrelated clipboard.
        if proxy.contains(char::is_whitespace) || !proxy.contains(':') {
            bail!("Copy your proxies first, one per line");
        }
        match market {
            Some(market) => markets.entry(market.to_lowercase()).or_default().push(proxy.to_owned()),
            None => urls.push(proxy.to_owned()),
        }
    }
    let count = urls.len() + markets.values().map(Vec::len).sum::<usize>();
    if count == 0 {
        bail!("Copy your proxies first, one per line");
    }
    let update = ProxyUpdate {
        keep_urls: urls.is_empty(),
        keep_market_urls: markets.is_empty(),
        urls,
        market_urls: markets,
        ..ProxyUpdate::keep(current, true)
    };
    Ok((update, count))
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    #[test]
    fn pasted_proxies_split_by_market() {
        let text = "# mine\nhttp://user:pass=word@host:8000\r\nhost:8001:user:pass\n\nfr=socks5://fr-host:1080\n";
        let (update, count) = pasted_proxies(text, &Proxies::default()).unwrap();
        assert_eq!(count, 3);
        assert_eq!(update.urls, ["http://user:pass=word@host:8000", "host:8001:user:pass"]);
        assert_eq!(update.market_urls["fr"], ["socks5://fr-host:1080"]);
        assert!(!update.keep_urls && !update.keep_market_urls);
        assert_eq!(update.mode, "proxy");
    }

    #[test]
    fn market_only_paste_keeps_the_main_list() {
        let (update, _) = pasted_proxies("us=host:1", &Proxies::default()).unwrap();
        assert!(update.keep_urls && !update.keep_market_urls);
    }

    #[test]
    fn unrelated_clipboard_is_refused() {
        for text in ["", "hello there", "# only a comment", "Meeting at: 10"] {
            assert!(pasted_proxies(text, &Proxies::default()).is_err(), "{text}");
        }
    }

    #[test]
    fn new_watches_get_their_own_name() {
        let watches = [json!({ "name": "uk-nike" }), json!({ "name": "uk-nike-2" })];
        assert_eq!(unique_name("uk-nike", &watches), "uk-nike-3");
        assert_eq!(unique_name("uk-levis", &watches), "uk-levis");
    }
}
