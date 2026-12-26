//! The six pages.

use std::sync::Arc;

use gpui::{
    AnyElement, Context, Div, FontWeight, Pixels, RenderImage, SharedString, Stateful, Window, div, prelude::*, px,
    uniform_list,
};
use jiff::Timestamp;
use serde_json::Value;

use crate::{
    api::{Feed, Slot},
    desk::{Desk, Page, Status, is_saved},
    format::{self, count, maybe_money, money, percent, signed, tidy, words},
    photos::TALL,
    shell::{EDGE, GAP, SIDEBAR},
    stream::{Listing, Sort},
    ui::{self, Column, Icon, Tone, fixed, number, share},
};

const CARD_WIDTH: f32 = 208.;
const CARD_GAP: f32 = 12.;
const CARD_BODY: f32 = 126.;
const ROW: f32 = 56.;

impl Desk {
    pub fn page_view(&mut self, window: &mut Window, cx: &mut Context<Self>) -> AnyElement {
        match self.page {
            Page::Live => self.live(window, cx).into_any_element(),
            Page::Watches => self.watches(cx).into_any_element(),
            Page::Deals => self.deals(cx).into_any_element(),
            Page::Inventory => self.inventory(cx).into_any_element(),
            Page::Orders => self.orders(cx).into_any_element(),
            Page::Proxies => self.proxies(cx).into_any_element(),
        }
    }

    /// Buttons in the top bar that belong to the open page.
    pub fn page_actions(&self, cx: &mut Context<Self>) -> Vec<AnyElement> {
        if !matches!(self.status, Status::Online) {
            return Vec::new();
        }
        match self.page {
            Page::Live => {
                let (label, icon) = if self.paused { ("Resume", Icon::Play) } else { ("Pause", Icon::Pause) };
                let pause = ui::button("pause", label, Some(icon)).on_click(cx.listener(|this, _, _, cx| {
                    this.paused = !this.paused;
                    this.release_if_idle();
                    cx.notify();
                }));
                vec![pause.into_any_element()]
            }
            Page::Watches => {
                let paste = ui::primary("paste-watch", "Paste Vinted search", Some(Icon::Paste))
                    .on_click(cx.listener(|this, _, _, cx| this.paste_watch(cx)));
                vec![paste.into_any_element()]
            }
            Page::Proxies => {
                let saved = self.books.config.proxies.usable();
                let label = if saved { "Replace from clipboard" } else { "Paste proxies" };
                let paste = ui::primary("paste-proxies", label, Some(Icon::Paste))
                    .on_click(cx.listener(|this, _, _, cx| this.paste_proxies(cx)));
                let test = ui::button("test-proxy", if self.testing { "Testing" } else { "Test" }, None)
                    .mr(px(8.))
                    .on_click(cx.listener(|this, _, _, cx| this.test_proxy(cx)));
                let mut actions = Vec::new();
                if saved {
                    actions.push(test.into_any_element());
                }
                actions.push(paste.into_any_element());
                actions
            }
            _ => Vec::new(),
        }
    }

    // --- Live ---

    fn live(&mut self, window: &mut Window, cx: &mut Context<Self>) -> Div {
        let feeds = &self.state.feeds;
        let healthy = feeds.iter().filter(|feed| feed_status(feed).1 == Tone::Good).count();
        let report = &self.books.report;
        let stats = ui::stats(vec![
            ("Matches", count(self.state.total_matches), ui::text()),
            ("Healthy feeds", format!("{healthy}/{}", feeds.len()), ui::text()),
            ("Open deals", self.state.hub_counts.open_deals.to_string(), ui::text()),
            ("Profit, 30 days", money(report.total_profit, &report.currency), ui::text()),
        ]);
        page().child(stats).child(self.feed_bar()).child(self.stream_bar(cx)).child(self.stream_grid(window, cx))
    }

    /// One line per feed: health, speed and latency.
    fn feed_bar(&self) -> Div {
        let bar = ui::glass().flex().flex_wrap().flex_none();
        if self.state.feeds.is_empty() {
            return bar.px(px(16.)).py(px(9.)).text_color(ui::text_2()).child("No feeds running");
        }
        bar.children(self.state.feeds.iter().map(|feed| {
            let (label, tone) = feed_status(feed);
            div()
                .flex()
                .flex_1()
                .min_w(px(290.))
                .items_center()
                .gap(px(14.))
                .px(px(16.))
                .py(px(9.))
                .child(
                    div().flex_1().min_w_0().font_weight(FontWeight::SEMIBOLD).child(ui::status(feed_name(feed), tone)),
                )
                .when(tone != Tone::Good, |this| this.child(div().text_color(tone.color()).child(label)))
                .child(div().text_color(ui::text_2()).child(format::duration(feed.current_interval_ms)))
                .child(div().text_color(ui::text_2()).child(format::duration(feed.avg_latency_ms)))
        }))
    }

    fn stream_bar(&self, cx: &mut Context<Self>) -> Div {
        let mut names = Vec::<String>::new();
        for name in self.state.feeds.iter().flat_map(|feed| &feed.watches) {
            if !names.contains(name) {
                names.push(name.clone());
            }
        }
        let filter = |id: SharedString, label: String, watch: Option<String>| {
            let active = self.stream.watch == watch;
            ui::segment(id, tidy(&label), active).on_click(cx.listener(move |this, _, _, cx| {
                this.stream.watch = watch.clone();
                this.scroll_to_top();
                cx.notify();
            }))
        };
        let waiting = self.stream.waiting();
        div()
            .flex()
            .flex_none()
            .items_center()
            .gap(px(10.))
            .child(div().id("filters").min_w_0().overflow_x_scroll().child(
                ui::segments().child(filter("watch-all".into(), "All".into(), None)).children(
                    names.into_iter().map(|name| filter(format!("watch-{name}").into(), name.clone(), Some(name))),
                ),
            ))
            .child(div().flex_1())
            .when(waiting > 0, |this| {
                this.child(
                    ui::primary("show-new", format!("Show {waiting} new"), None)
                        .on_click(cx.listener(|this, _, _, cx| this.show_waiting(cx))),
                )
            })
            .child(ui::segments().children(Sort::ALL.map(|sort| {
                ui::segment(sort.label(), sort.label(), self.stream.sort == sort).on_click(cx.listener(
                    move |this, _, _, cx| {
                        this.stream.sort = sort;
                        this.scroll_to_top();
                        cx.notify();
                    },
                ))
            })))
    }

    fn stream_grid(&mut self, window: &mut Window, cx: &mut Context<Self>) -> Stateful<Div> {
        let total = self.stream.visible().len();
        let space = window.viewport_size().width / px(1.) - SIDEBAR - GAP - 2. * EDGE;
        let columns = ((space + CARD_GAP) / (CARD_WIDTH + CARD_GAP)).floor().max(1.);
        let width = ((space - CARD_GAP * (columns - 1.)) / columns).floor();
        let columns = columns as usize;

        let area = div().id("stream").relative().flex().flex_col().flex_1().min_h_0();
        if total == 0 {
            return area.child(ui::centred().child("Waiting for matches"));
        }
        area.on_hover(cx.listener(|this, hovering, _, cx| {
            this.hovering = *hovering;
            this.release_if_idle();
            cx.notify();
        }))
        .child(
            uniform_list(
                "cards",
                total.div_ceil(columns),
                cx.processor(move |this, rows: std::ops::Range<usize>, _, cx| {
                    let now = Timestamp::now();
                    let list = this.stream.visible();
                    rows.map(|row| {
                        let cards = list.iter().skip(row * columns).take(columns).map(|listing| {
                            let photo = this.photos.get(&absolute(&this.api, &listing.found.image_url));
                            let look = Look {
                                photo,
                                width: px(width),
                                saved: is_saved(&this.books, &this.saving, &listing.key),
                                opened: this.opened.contains(&listing.key),
                                now,
                            };
                            card(listing, look, cx)
                        });
                        div().flex().gap(px(CARD_GAP)).pb(px(CARD_GAP)).children(cards.collect::<Vec<_>>())
                    })
                    .collect()
                }),
            )
            .track_scroll(&self.scroll)
            .flex_1(),
        )
        .children(ui::scroll_marker(&self.scroll))
    }

    // --- Watches ---

    fn watches(&mut self, cx: &mut Context<Self>) -> Div {
        const COLUMNS: &[Column] = &[
            share("Watch", 2.),
            fixed("Market", 70.),
            share("Looks for", 3.),
            number("Price", 150.),
            number("Resells for", 110.),
            number("On", 60.),
        ];
        let rows = self.books.config.watches.len();
        page().child(self.table("watches", COLUMNS, rows, "No watches", cx, |this, i, cx| {
            let watch = &this.books.config.watches[i];
            let market = watch["market"].as_str().unwrap_or("uk");
            let currency = [&watch["currency"], &watch["query"]["currency"]]
                .into_iter()
                .find_map(|value| value.as_str().filter(|code| !code.is_empty()))
                .unwrap_or_else(|| format::market_currency(market));
            let name = tidy(watch["name"].as_str().unwrap_or_default());
            let on = watch["enabled"].as_bool().unwrap_or(true);
            vec![
                strong(name.clone()),
                market.to_uppercase().into_any_element(),
                plain(looks_for(watch)),
                price_range(watch, currency).into_any_element(),
                maybe_money(watch["resale_price"].as_f64(), currency).into_any_element(),
                ui::switch(SharedString::from(format!("watch-on-{i}")), name, on)
                    .on_click(cx.listener(move |this, _, _, cx| this.toggle_watch(i, cx)))
                    .into_any_element(),
            ]
        }))
    }

    // --- Selling ---

    fn deals(&mut self, cx: &mut Context<Self>) -> Div {
        const COLUMNS: &[Column] = &[
            share("Item", 1.),
            fixed("Market", 60.),
            number("Price", 90.),
            number("Total", 90.),
            number("Profit", 90.),
            number("Return", 70.),
            fixed("Status", 100.),
            number("", 236.),
        ];
        let rows = self.books.deals.len();
        page().child(self.table("deals", COLUMNS, rows, "No deals", cx, |this, i, cx| {
            let deal = &this.books.deals[i];
            let (id, url) = (deal.id, deal.url.clone());
            let photo = this.photos.get(&absolute(&this.api, &deal.image_url));
            let open = matches!(&*deal.status, "watching" | "offered");
            let tone = match &*deal.status {
                "bought" => Tone::Good,
                "offered" => Tone::Warn,
                _ => Tone::Idle,
            };
            let action = |name: &str, label: &'static str| ui::button(row_id(name, id), label, None).px(px(10.));
            let actions = div()
                .flex()
                .gap(px(6.))
                .when(open, |row| {
                    row.child(
                        action("pass", "Pass").on_click(cx.listener(move |this, _, _, cx| this.pass_deal(id, cx))),
                    )
                    .child(action("buy", "Bought").on_click(cx.listener(move |this, _, _, cx| this.buy_deal(id, cx))))
                })
                .child(action("open", "Open").on_click(cx.listener(move |this, _, _, cx| this.open(&url, None, cx))));
            vec![
                item_cell(photo, &deal.title, &joined([&deal.brand, &deal.details])),
                deal.market.to_uppercase().into_any_element(),
                money(deal.listed_price, &deal.currency).into_any_element(),
                maybe_money(Some(deal.total_price).filter(|total| *total > 0.), &deal.currency).into_any_element(),
                profit_cell(deal.est_profit, &deal.currency),
                deal.est_roi_percent.map_or_else(|| format::NONE.into(), percent).into_any_element(),
                ui::status(words(&deal.status), tone).into_any_element(),
                actions.into_any_element(),
            ]
        }))
    }

    fn inventory(&mut self, cx: &mut Context<Self>) -> Div {
        const COLUMNS: &[Column] = &[
            share("Item", 1.),
            fixed("Status", 100.),
            number("Price", 90.),
            number("Cost", 90.),
            number("Views", 70.),
            number("Likes", 70.),
            number("Age", 60.),
            number("", 70.),
        ];
        let report = &self.books.report;
        let stats = ui::stats(vec![
            ("Active", count(report.active_inventory), ui::text()),
            ("List value", money(report.inventory_list_value, &report.currency), ui::text()),
            ("Cost", money(report.inventory_cost_basis, &report.currency), ui::text()),
            ("Sell-through", percent(report.sell_through_rate), ui::text()),
        ]);
        let rows = self.books.items.len();
        page().child(stats).child(self.table("inventory", COLUMNS, rows, "No stock", cx, |this, i, cx| {
            let item = &this.books.items[i];
            let photo = item.photos.first().and_then(|url| this.photos.get(&absolute(&this.api, url)));
            let tone = match &*item.status {
                "active" => Tone::Good,
                "draft" => Tone::Warn,
                _ => Tone::Idle,
            };
            let url = item.vinted_url.clone();
            let open = (!url.is_empty()).then(|| {
                ui::button(row_id("open", item.id), "Open", None)
                    .px(px(10.))
                    .on_click(cx.listener(move |this, _, _, cx| this.open(&url, None, cx)))
            });
            vec![
                item_cell(photo, &item.title, &joined([&item.brand, &item.size])),
                ui::status(words(&item.status), tone).into_any_element(),
                money(item.price, &item.currency).into_any_element(),
                match item.buy_price {
                    Some(cost) => money(cost, &item.currency).into_any_element(),
                    None => div().text_color(ui::warn()).child("Missing").into_any_element(),
                },
                count(item.views).into_any_element(),
                count(item.favourites).into_any_element(),
                format::age(item.listed_at.or(item.created_at), Timestamp::now()).into_any_element(),
                div().children(open).into_any_element(),
            ]
        }))
    }

    fn orders(&mut self, cx: &mut Context<Self>) -> Div {
        const COLUMNS: &[Column] = &[
            share("Item", 2.),
            share("Buyer", 1.),
            fixed("Status", 160.),
            number("Sold for", 100.),
            number("Profit", 100.),
            number("Age", 60.),
        ];
        let report = &self.books.report;
        let stats = ui::stats(vec![
            ("Sales, 30 days", count(report.sales_count), ui::text()),
            ("Revenue", money(report.revenue, &report.currency), ui::text()),
            (
                "Profit",
                signed(report.total_profit, &report.currency),
                Tone::of(Some(report.total_profit)).value_color(),
            ),
            ("Return", percent(report.roi_percent), ui::text()),
        ]);
        let rows = self.books.orders.len();
        page().child(stats).child(self.table("orders", COLUMNS, rows, "No orders", cx, |this, i, _| {
            let order = &this.books.orders[i];
            let photo = this.photos.get(&absolute(&this.api, &order.item_photo));
            let (label, tone) = match &*order.status {
                "pending_shipment" => ("To ship".into(), Tone::Warn),
                "completed" | "delivered" => (words(&order.status), Tone::Good),
                "cancelled" => (words(&order.status), Tone::Bad),
                other => (words(other), Tone::Idle),
            };
            let buyer = if order.buyer_username.is_empty() { &order.buyer_name } else { &order.buyer_username };
            vec![
                item_cell(photo, &order.item_title, ""),
                plain(tidy(buyer)),
                ui::status(label, tone).into_any_element(),
                money(order.sale_price, &order.currency).into_any_element(),
                profit_cell(order.profit, &order.currency),
                format::age(order.created_at, Timestamp::now()).into_any_element(),
            ]
        }))
    }

    // --- Proxies ---

    fn proxies(&mut self, cx: &mut Context<Self>) -> Div {
        const COLUMNS: &[Column] = &[
            share("Proxy", 1.),
            fixed("Market", 80.),
            fixed("Status", 150.),
            number("Latency", 90.),
            number("Requests", 90.),
            number("Errors", 80.),
        ];
        let saved = &self.books.config.proxies;
        let scaling = div()
            .flex()
            .flex_none()
            .items_center()
            .gap(px(12.))
            .child(
                ui::switch("scale", "Scale speed with the pool", saved.scale_interval)
                    .on_click(cx.listener(|this, _, _, cx| this.toggle_scaling(cx))),
            )
            .child("Scale speed with the pool");
        let rows = self.proxy_rows().len();
        page().when(saved.usable(), |page| page.child(scaling)).child(self.table(
            "proxies",
            COLUMNS,
            rows,
            "No proxies",
            cx,
            |this, i, _| {
                let Some((label, market, slot)) = this.proxy_rows().into_iter().nth(i) else { return Vec::new() };
                let live = |value: Option<String>| value.unwrap_or_else(|| format::NONE.into()).into_any_element();
                let (status, tone) = slot.map_or(("Saved".into(), Tone::Idle), slot_status);
                vec![
                    strong(label),
                    market.into_any_element(),
                    ui::status(status, tone).into_any_element(),
                    live(slot.map(|slot| format::duration(slot.last_latency_ms))),
                    live(slot.map(|slot| count(slot.requests))),
                    live(slot.map(|slot| count(slot.errors))),
                ]
            },
        ))
    }

    /// Live slots per market while proxy mode is on, and the saved list otherwise.
    fn proxy_rows(&self) -> Vec<(String, String, Option<&Slot>)> {
        let live = self.state.proxy_pools.iter().filter(|(_, pool)| pool.proxied).flat_map(|(market, pool)| {
            pool.slots.iter().map(move |slot| (slot.label.clone(), market.to_uppercase(), Some(slot)))
        });
        let live = live.collect::<Vec<_>>();
        if !live.is_empty() {
            return live;
        }
        let saved = &self.books.config.proxies;
        let shared = saved.urls_masked.iter().map(|url| (url.clone(), "All".to_owned(), None));
        let by_market = saved
            .market_urls_masked
            .iter()
            .flat_map(|(market, urls)| urls.iter().map(move |url| (url.clone(), market.to_uppercase(), None)));
        shared.chain(by_market).collect()
    }

    // --- Shared ---

    fn table(
        &self,
        id: &'static str,
        columns: &'static [Column],
        rows: usize,
        empty: &'static str,
        cx: &mut Context<Self>,
        cells: impl Fn(&mut Self, usize, &mut Context<Self>) -> Vec<AnyElement> + 'static,
    ) -> Div {
        let panel = ui::glass().relative().flex().flex_col().flex_1().min_h_0().overflow_hidden();
        if rows == 0 {
            return panel.child(ui::centred().child(empty));
        }
        let list = uniform_list(
            id,
            rows,
            cx.processor(move |this, range: std::ops::Range<usize>, _, cx| {
                range
                    .map(|i| {
                        ui::table_row(columns, cells(this, i, cx))
                            .h(px(ROW))
                            .border_t_1()
                            .border_color(ui::line())
                            .hover(|style| style.bg(ui::white(0.035)))
                    })
                    .collect()
            }),
        );
        panel.child(ui::table_head(columns)).child(
            div()
                .relative()
                .flex()
                .flex_col()
                .flex_1()
                .min_h_0()
                .child(list.track_scroll(&self.scroll).flex_1())
                .children(ui::scroll_marker(&self.scroll)),
        )
    }
}

// --- Pieces ---

fn page() -> Div {
    div().flex().flex_col().flex_1().min_h_0().gap(px(GAP))
}

struct Look {
    photo: Option<Arc<RenderImage>>,
    width: Pixels,
    saved: bool,
    opened: bool,
    now: Timestamp,
}

fn card(listing: &Listing, look: Look, cx: &mut Context<Desk>) -> Stateful<Div> {
    let id = |part: &str| SharedString::from(format!("{part}-{}", listing.key));
    let currency = &listing.found.currency;
    let inner = look.width - px(2.);
    let photo_height = inner * TALL;
    let fresh = look.now.as_second() - listing.at().as_second() < 6;

    let open = || {
        let (url, key) = (listing.found.url.clone(), listing.key.clone());
        cx.listener(move |this: &mut Desk, _: &gpui::ClickEvent, _, cx| this.open(&url, Some(key.clone()), cx))
    };
    let (key, deal) = (listing.key.clone(), listing.deal());
    let save = cx.listener(move |this, _: &gpui::ClickEvent, _, cx| this.save_deal(key.clone(), deal.clone(), cx));

    let profit = listing.found.est_profit.map(|profit| {
        let (color, tint) = if profit > 0. {
            (ui::photo_good(), ui::photo_good_tint())
        } else {
            (ui::photo_bad(), ui::photo_bad_tint())
        };
        ui::photo_pill(signed(profit, currency), color, tint).left(px(8.)).bottom(px(8.)).text_size(px(14.))
    });
    let age = ui::photo_pill(format::age(listing.found.detected_at, look.now), ui::text(), ui::photo_tint());
    let label = if look.saved { ("Saved", Icon::Check) } else { ("Save", Icon::Bookmark) };

    ui::glass()
        .id(id("card"))
        .flex()
        .flex_col()
        .flex_none()
        .overflow_hidden()
        .w(look.width)
        .h(photo_height + px(CARD_BODY))
        .when(fresh, |card| card.border_color(ui::accent().opacity(0.7)))
        .hover(|style| style.border_color(ui::rim_strong()))
        .child(
            div()
                .id(id("photo"))
                .relative()
                .flex_none()
                .w(inner)
                .h(photo_height)
                .cursor_pointer()
                .when(look.opened, |photo| photo.opacity(0.55))
                .on_click(open())
                .child(ui::picture(look.photo, inner, 13., 0.))
                .child(age.left(px(8.)).top(px(8.)).text_size(px(12.)))
                .children(profit),
        )
        .child(
            div()
                .flex()
                .flex_col()
                .flex_1()
                .min_w_0()
                .px(px(11.))
                .pt(px(9.))
                .pb(px(10.))
                .child(
                    div()
                        .flex()
                        .items_baseline()
                        .gap(px(7.))
                        .child(
                            div()
                                .text_size(px(16.))
                                .font_weight(FontWeight::BOLD)
                                .child(money(listing.price, currency)),
                        )
                        .when(listing.total > listing.price, |row| {
                            row.child(
                                div()
                                    .text_size(px(12.5))
                                    .text_color(ui::text_3())
                                    .child(money(listing.total, currency)),
                            )
                        }),
                )
                .child(div().truncate().child(listing.title.clone()))
                .child(div().truncate().text_size(px(12.5)).text_color(ui::text_2()).child(listing.meta.clone()))
                .child(div().flex_1())
                .child(
                    div()
                        .flex()
                        .gap(px(6.))
                        .child(
                            ui::button(id("save"), label.0, Some(label.1))
                                .flex_1()
                                .h(px(29.))
                                .when(look.saved, |button| button.text_color(ui::accent()))
                                .on_click(save),
                        )
                        .child(
                            ui::button(id("open"), "Open", Some(Icon::External)).flex_1().h(px(29.)).on_click(open()),
                        ),
                ),
        )
}

fn strong(text: String) -> AnyElement {
    div().min_w_0().truncate().font_weight(FontWeight::SEMIBOLD).child(text).into_any_element()
}

fn plain(text: String) -> AnyElement {
    div().min_w_0().truncate().text_color(ui::text_2()).child(text).into_any_element()
}

fn item_cell(photo: Option<Arc<RenderImage>>, title: &str, meta: &str) -> AnyElement {
    div()
        .flex()
        .min_w_0()
        .items_center()
        .gap(px(12.))
        .child(ui::picture(photo, px(38.), 5., 5.))
        .child(div().min_w_0().child(div().truncate().font_weight(FontWeight::SEMIBOLD).child(tidy(title))).when(
            !meta.is_empty(),
            |cell| {
                cell.child(
                    div()
                        .truncate()
                        .text_size(px(12.5))
                        .line_height(px(17.))
                        .text_color(ui::text_2())
                        .child(meta.to_owned()),
                )
            },
        ))
        .into_any_element()
}

fn profit_cell(profit: Option<f64>, currency: &str) -> AnyElement {
    let text = profit.map_or_else(|| format::NONE.into(), |profit| signed(profit, currency));
    div().font_weight(FontWeight::SEMIBOLD).text_color(Tone::of(profit).value_color()).child(text).into_any_element()
}

impl Tone {
    /// Neutral figures use the normal text colour.
    fn value_color(self) -> gpui::Hsla {
        if self == Self::Idle { ui::text() } else { self.color() }
    }
}

fn row_id(name: &str, id: i64) -> SharedString {
    format!("{name}-{id}").into()
}

fn joined<const N: usize>(parts: [&str; N]) -> String {
    let parts = parts.into_iter().filter(|part| !part.is_empty()).map(tidy);
    parts.collect::<Vec<_>>().join(", ")
}

/// The demo hub serves photos from its own address.
fn absolute(api: &Option<crate::api::Api>, url: &str) -> String {
    match api {
        Some(api) if url.starts_with('/') => api.url(url),
        _ => url.to_owned(),
    }
}

fn feed_name(feed: &Feed) -> String {
    let search = feed.query.split('&').find_map(|pair| pair.strip_prefix("search_text="));
    let market = feed.market.to_uppercase();
    match search.filter(|text| !text.is_empty()) {
        Some(text) => format!("{market} {}", decoded(text)),
        None => format!("{market} newest"),
    }
}

/// Undoes URL query escaping.
fn decoded(text: &str) -> String {
    let mut bytes = Vec::with_capacity(text.len());
    let mut rest = text.as_bytes();
    while let [first, tail @ ..] = rest {
        rest = tail;
        let escaped = tail.get(..2).and_then(|hex| u8::from_str_radix(std::str::from_utf8(hex).ok()?, 16).ok());
        match (first, escaped) {
            (b'%', Some(byte)) => {
                bytes.push(byte);
                rest = &tail[2..];
            }
            (b'+', _) => bytes.push(b' '),
            (byte, _) => bytes.push(*byte),
        }
    }
    String::from_utf8_lossy(&bytes).into_owned()
}

fn feed_status(feed: &Feed) -> (String, Tone) {
    if feed.cooldown_until.is_some_and(|until| until > Timestamp::now()) {
        return ("Paused".into(), Tone::Warn);
    }
    match &*feed.last_status {
        "ok" => ("Healthy".into(), Tone::Good),
        "" | "pending" => ("Starting".into(), Tone::Idle),
        "throttled" => ("Throttled".into(), Tone::Warn),
        "challenge" => ("Challenged".into(), Tone::Warn),
        other => (words(other), Tone::Bad),
    }
}

fn slot_status(slot: &Slot) -> (String, Tone) {
    match &*slot.last_status {
        "ok" => ("Healthy".into(), Tone::Good),
        "" | "ready" => ("Ready".into(), Tone::Idle),
        "throttled" => ("Throttled".into(), Tone::Warn),
        "challenge" => ("Challenged".into(), Tone::Warn),
        "error" => ("Unreachable".into(), Tone::Bad),
        other => (words(other), Tone::Bad),
    }
}

/// What a watch matches, in the order people think of it.
fn looks_for(watch: &Value) -> String {
    let list = |key: &str, joiner: &str| {
        let words = watch[key].as_array().into_iter().flatten().filter_map(Value::as_str);
        words.collect::<Vec<_>>().join(joiner)
    };
    let exclude = list("exclude", ", ");
    let parts = [
        watch["query"]["search_text"].as_str().unwrap_or_default().to_owned(),
        list("brands", ", "),
        list("include_all", " + "),
        list("include_any", " or "),
        if exclude.is_empty() { exclude } else { format!("not {exclude}") },
    ];
    let text = parts.into_iter().filter(|part| !part.is_empty()).collect::<Vec<_>>().join(", ");
    if text.is_empty() { "Everything".into() } else { tidy(&text) }
}

fn price_range(watch: &Value, currency: &str) -> String {
    let limit = |own: &str, query: &str| watch[own].as_f64().or_else(|| watch["query"][query].as_f64());
    match (limit("min_price", "price_from"), limit("max_price", "price_to")) {
        (None, None) => "Any".into(),
        (Some(min), None) => format!("From {}", money(min, currency)),
        (None, Some(max)) => format!("Up to {}", money(max, currency)),
        (Some(min), Some(max)) => format!("{} to {}", money(min, currency), money(max, currency)),
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    #[test]
    fn feeds_are_named_by_search() {
        let feed = |query: &str| Feed { market: "uk".into(), query: query.into(), ..Feed::default() };
        assert_eq!(feed_name(&feed("page=1&search_text=arc%27teryx+beta%2B&order=newest_first")), "UK arc'teryx beta+");
        assert_eq!(feed_name(&feed("page=1")), "UK newest");
        assert_eq!(decoded("100%"), "100%");
    }

    #[test]
    fn watches_read_as_plain_text() {
        let watch = json!({ "brands": ["Nike"], "exclude": ["kids", "baby"], "max_price": 40, "query": {} });
        assert_eq!(looks_for(&watch), "Nike, not kids, baby");
        assert_eq!(price_range(&watch, "GBP"), "Up to \u{a3}40.00");
        assert_eq!(looks_for(&json!({})), "Everything");
        let query = json!({ "query": { "search_text": "arcteryx", "price_from": 5, "price_to": 250 } });
        assert_eq!(looks_for(&query), "arcteryx");
        assert_eq!(price_range(&query, "GBP"), "\u{a3}5.00 to \u{a3}250.00");
    }
}
