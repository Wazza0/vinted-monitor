//! The live list of matches: merging, holding back, filtering and sorting.

use jiff::Timestamp;
use serde_json::{Value, json};

use crate::{
    api::{HISTORY, Match},
    format::tidy,
};

/// One listing, which may have matched several watches.
#[derive(Clone, Debug)]
pub struct Listing {
    pub key: String,
    pub found: Match,
    pub watches: Vec<String>,
    pub price: f64,
    pub total: f64,
    pub title: String,
    pub meta: String,
}

impl Listing {
    fn new(found: Match) -> Self {
        let price = found.price.parse().unwrap_or_default();
        let total = found.total_price.parse().ok().filter(|total| *total > 0.0).unwrap_or(price);
        let title = if found.title.trim().is_empty() { format!("Item {}", found.item_id) } else { tidy(&found.title) };
        let meta = [&found.brand, &found.details]
            .into_iter()
            .filter(|part| !part.is_empty())
            .map(|part| tidy(part))
            .collect::<Vec<_>>()
            .join(", ");
        Self {
            key: key(&found.market, found.item_id),
            watches: vec![found.watch.clone()],
            price,
            total,
            title,
            meta,
            found,
        }
    }

    pub fn at(&self) -> Timestamp {
        self.found.detected_at.unwrap_or(Timestamp::UNIX_EPOCH)
    }

    /// The body for `POST /api/hub/deals`.
    pub fn deal(&self) -> Value {
        json!({
            "item_id": self.found.item_id,
            "market": self.found.market,
            "title": self.found.title,
            "brand": self.found.brand,
            "details": self.found.details,
            "seller": self.found.seller,
            "url": self.found.url,
            "image_url": self.found.image_url,
            "listed_price": self.price,
            "total_price": self.total,
            "currency": self.found.currency,
            "est_resale_price": self.found.resale_price,
            "watch": self.watches.first(),
            "status": "watching",
        })
    }
}

pub fn key(market: &str, item_id: i64) -> String {
    format!("{market}:{item_id}")
}

#[derive(Clone, Copy, Debug, Default, PartialEq)]
pub enum Sort {
    #[default]
    Newest,
    Profit,
    Price,
}

impl Sort {
    pub const ALL: [Self; 3] = [Self::Newest, Self::Profit, Self::Price];

    pub fn label(self) -> &'static str {
        match self {
            Self::Newest => "Newest",
            Self::Profit => "Profit",
            Self::Price => "Price",
        }
    }
}

#[derive(Default)]
pub struct Stream {
    /// Newest first.
    items: Vec<Listing>,
    waiting: Vec<Match>,
    pub watch: Option<String>,
    pub sort: Sort,
}

impl Stream {
    /// Adds matches, or keeps them waiting so nothing moves under the pointer.
    pub fn receive(&mut self, mut matches: Vec<Match>, hold: bool) {
        // The backlog arrives newest first. Oldest first keeps the merge order right.
        matches.sort_by_key(|found| found.detected_at);
        if hold {
            let fresh = matches.into_iter().filter(|found| !self.knows(found));
            let fresh = fresh.collect::<Vec<_>>();
            self.waiting.extend(fresh);
            let extra = self.waiting.len().saturating_sub(HISTORY);
            self.waiting.drain(..extra);
        } else {
            matches.into_iter().for_each(|found| self.add(found));
            self.trim();
        }
    }

    pub fn release(&mut self) {
        std::mem::take(&mut self.waiting).into_iter().for_each(|found| self.add(found));
        self.trim();
    }

    pub fn clear(&mut self) {
        self.items.clear();
        self.waiting.clear();
    }

    /// How many listings are held back, counting one that matched twice once.
    pub fn waiting(&self) -> usize {
        let mut keys = self.waiting.iter().map(|m| (m.market.as_str(), m.item_id)).collect::<Vec<_>>();
        keys.sort_unstable();
        keys.dedup();
        keys.len()
    }

    pub fn visible(&self) -> Vec<&Listing> {
        let shown = |item: &&Listing| self.watch.as_ref().is_none_or(|watch| item.watches.contains(watch));
        let mut list = self.items.iter().filter(shown).collect::<Vec<_>>();
        // Both sorts are stable, so ties stay newest first.
        match self.sort {
            Sort::Newest => {}
            Sort::Profit => {
                let profit = |item: &Listing| item.found.est_profit.unwrap_or(f64::NEG_INFINITY);
                list.sort_by(|a, b| profit(b).total_cmp(&profit(a)));
            }
            Sort::Price => list.sort_by(|a, b| a.total.total_cmp(&b.total)),
        }
        list
    }

    fn knows(&self, found: &Match) -> bool {
        self.items.iter().any(|item| {
            item.found.item_id == found.item_id
                && item.found.market == found.market
                && item.watches.contains(&found.watch)
        })
    }

    fn add(&mut self, found: Match) {
        let key = key(&found.market, found.item_id);
        if let Some(known) = self.items.iter_mut().find(|item| item.key == key) {
            if !known.watches.contains(&found.watch) {
                known.watches.push(found.watch);
                if found.est_profit > known.found.est_profit {
                    known.found.est_profit = found.est_profit;
                    known.found.resale_price = found.resale_price;
                }
            }
            return;
        }
        let item = Listing::new(found);
        let place = self.items.partition_point(|other| other.at() > item.at());
        self.items.insert(place, item);
    }

    fn trim(&mut self) {
        self.items.truncate(HISTORY);
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn found(id: i64, watch: &str, second: i64, profit: Option<f64>) -> Match {
        Match {
            item_id: id,
            market: "uk".into(),
            watch: watch.into(),
            price: "10.00".into(),
            total_price: format!("{}.70", 10 + id),
            est_profit: profit,
            detected_at: Some(Timestamp::from_second(1_800_000_000 + second).unwrap()),
            details: "M \u{b7} Very good".into(),
            brand: "Nike".into(),
            ..Match::default()
        }
    }

    fn ids(stream: &Stream) -> Vec<i64> {
        stream.visible().iter().map(|item| item.found.item_id).collect()
    }

    #[test]
    fn newest_comes_first_whatever_the_arrival_order() {
        let mut stream = Stream::default();
        stream.receive(vec![found(3, "a", 30, None), found(1, "a", 10, None)], false);
        stream.receive(vec![found(2, "a", 20, None)], false);
        assert_eq!(ids(&stream), [3, 2, 1]);
    }

    #[test]
    fn one_listing_can_match_two_watches() {
        let mut stream = Stream::default();
        stream.receive(vec![found(1, "a", 1, Some(2.0)), found(1, "b", 1, Some(9.0)), found(1, "b", 1, None)], false);
        let list = stream.visible();
        assert_eq!(list.len(), 1);
        assert_eq!(list[0].watches, ["a", "b"]);
        assert_eq!(list[0].found.est_profit, Some(9.0));
        assert_eq!(list[0].meta, "Nike, M, Very good");
    }

    #[test]
    fn held_matches_wait_until_released() {
        let mut stream = Stream::default();
        stream.receive(vec![found(1, "a", 1, None)], false);
        // A reconnect repeats the backlog, which must not count as new.
        stream.receive(vec![found(1, "a", 1, None), found(2, "a", 2, None), found(2, "b", 2, None)], true);
        assert_eq!((stream.waiting(), ids(&stream)), (1, vec![1]));
        stream.release();
        assert_eq!((stream.waiting(), ids(&stream)), (0, vec![2, 1]));
    }

    #[test]
    fn sorts_and_filters() {
        let mut stream = Stream::default();
        stream.receive(vec![found(1, "a", 1, Some(5.0)), found(2, "b", 2, None), found(3, "a", 3, Some(1.0))], false);
        stream.sort = Sort::Profit;
        assert_eq!(ids(&stream), [1, 3, 2]);
        stream.sort = Sort::Price;
        assert_eq!(ids(&stream), [1, 2, 3]);
        stream.watch = Some("b".into());
        assert_eq!(ids(&stream), [2]);
    }
}
