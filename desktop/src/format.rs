//! Turns values into the short text the app shows.

use jiff::Timestamp;

/// Shown when there is no value.
pub const NONE: &str = "-";

/// Vinted joins size and condition with a middle dot. The app writes a comma, and plain hyphens.
pub fn tidy(text: &str) -> String {
    text.replace(" \u{b7} ", ", ").replace('\u{b7}', ", ").replace('\u{2014}', "-").trim().to_owned()
}

pub fn money(value: f64, currency: &str) -> String {
    let amount = grouped(value.abs(), 2);
    let sign = if value <= -0.005 { "-" } else { "" };
    match currency {
        "GBP" | "" => format!("{sign}\u{a3}{amount}"),
        "EUR" => format!("{sign}\u{20ac}{amount}"),
        "USD" => format!("{sign}${amount}"),
        "PLN" => format!("{sign}{amount} z\u{142}"),
        "CZK" => format!("{sign}{amount} K\u{10d}"),
        "SEK" | "DKK" | "NOK" => format!("{sign}{amount} kr"),
        "HUF" => format!("{sign}{amount} Ft"),
        "RON" => format!("{sign}{amount} lei"),
        other => format!("{sign}{amount} {other}"),
    }
}

/// Always carries a sign, for profit.
pub fn signed(value: f64, currency: &str) -> String {
    let plus = if value >= 0.005 { "+" } else { "" };
    format!("{plus}{}", money(value, currency))
}

pub fn maybe_money(value: Option<f64>, currency: &str) -> String {
    value.map_or_else(|| NONE.into(), |value| money(value, currency))
}

pub fn count(value: i64) -> String {
    let sign = if value < 0 { "-" } else { "" };
    format!("{sign}{}", grouped(value.unsigned_abs() as f64, 0))
}

pub fn percent(value: f64) -> String {
    format!("{value:.0}%")
}

fn grouped(value: f64, decimals: usize) -> String {
    let text = format!("{value:.decimals$}");
    let (whole, rest) = text.split_at(text.find('.').unwrap_or(text.len()));
    let mut out = String::with_capacity(text.len() + 4);
    for (i, digit) in whole.chars().enumerate() {
        if i > 0 && (whole.len() - i).is_multiple_of(3) {
            out.push(',');
        }
        out.push(digit);
    }
    out + rest
}

pub fn duration(ms: i64) -> String {
    match ms {
        ..=0 => NONE.into(),
        1..1_000 => format!("{ms} ms"),
        1_000..10_000 => format!("{:.1} s", ms as f64 / 1_000.0),
        10_000..60_000 => format!("{} s", ms / 1_000),
        _ => format!("{:.1} min", ms as f64 / 60_000.0),
    }
}

pub fn age(at: Option<Timestamp>, now: Timestamp) -> String {
    let Some(at) = at else { return NONE.into() };
    let secs = (now.as_second() - at.as_second()).max(0);
    match secs {
        ..5 => "now".into(),
        5..60 => format!("{secs}s"),
        60..3_600 => format!("{}m", secs / 60),
        3_600..86_400 => format!("{}h", secs / 3_600),
        _ => format!("{}d", secs / 86_400),
    }
}

/// `pending_shipment` reads as `Pending shipment`.
pub fn words(raw: &str) -> String {
    let text = raw.replace('_', " ");
    let mut chars = text.chars();
    chars.next().map_or_else(String::new, |first| first.to_uppercase().chain(chars).collect())
}

pub fn market_currency(market: &str) -> &'static str {
    match market {
        "uk" => "GBP",
        "us" => "USD",
        "pl" => "PLN",
        "cz" => "CZK",
        "se" => "SEK",
        "dk" => "DKK",
        "hu" => "HUF",
        "ro" => "RON",
        _ => "EUR",
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn money_is_grouped_and_signed() {
        assert_eq!(money(1234567.5, "GBP"), "\u{a3}1,234,567.50");
        assert_eq!(money(-3.2, "EUR"), "-\u{20ac}3.20");
        assert_eq!(money(-0.001, "GBP"), "\u{a3}0.00");
        assert_eq!(money(12.0, "PLN"), "12.00 z\u{142}");
        assert_eq!(signed(7.0, "USD"), "+$7.00");
        assert_eq!(signed(0.0, "GBP"), "\u{a3}0.00");
        assert_eq!(count(1204), "1,204");
    }

    #[test]
    fn times_are_short() {
        assert_eq!(duration(0), "-");
        assert_eq!(duration(667), "667 ms");
        assert_eq!(duration(2000), "2.0 s");
        assert_eq!(duration(90_000), "1.5 min");
        let now = Timestamp::from_second(1_000_000).unwrap();
        let ago = |secs: i64| age(Timestamp::from_second(1_000_000 - secs).ok(), now);
        assert_eq!([ago(-5), ago(42), ago(300), ago(90_000)], ["now", "42s", "5m", "1d"]);
    }

    #[test]
    fn text_never_shows_middle_dots_or_em_dashes() {
        assert_eq!(tidy("M \u{b7} Very good"), "M, Very good");
        assert_eq!(tidy("Coat \u{2014} new "), "Coat - new");
        assert_eq!(words("pending_shipment"), "Pending shipment");
    }
}
