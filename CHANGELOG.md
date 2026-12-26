# Changelog

## Unreleased

### Added

- Native Windows desktop app, `vinted-monitor-desktop.exe`. It starts or joins the local hub and shares its data.
- Direct and Proxy modes, with HTTP, HTTPS and SOCKS5 pools, a pool per market, and polling that speeds up with the number of healthy proxies.
- New dashboard with a frosted glass look in dark and light themes. It works from phone to desktop width, and turns solid if your system asks for reduced transparency.
- Live stream that holds new listings while you pause, scroll or hover, with sound and desktop alerts and a minimum profit.
- `resale_price` on watches, which adds estimated profit to matches and alerts.
- Listing view with a profit calculator, similar asking prices and offers to try.
- Watch previews, and a mute list for sellers and keywords.
- Stock age and watch performance in Analytics.
- CSV exports and a full backup.
- `cmd/demo`, which runs the dashboard on made-up data.

### Changed

- Estimated profit on deals now counts buyer protection when the total price is known. Existing deals show the new figure the next time they are edited.
- Analytics reports one currency instead of adding different ones together.
- The dashboard sends a strict content security policy.
