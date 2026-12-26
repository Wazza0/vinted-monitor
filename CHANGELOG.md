# Changelog

## Unreleased

### Added

- Native Windows desktop app, `vinted-monitor-desktop.exe`. It starts or joins the local hub and shares its data.
- One-click per-user Windows installer, `vinted-monitor-setup.exe` (no admin prompt, preserves existing config and hub data on upgrades).
- Direct and Proxy modes, with HTTP, HTTPS and SOCKS5 pools, a pool per market, and polling that speeds up with the number of healthy proxies.
- New dashboard with a frosted glass look in dark and light themes. It works from phone to desktop width, and turns solid if your system asks for reduced transparency.
- Live stream that holds new listings while you pause, scroll or hover, with sound and desktop alerts and a minimum profit.
- `resale_price` on watches, which adds estimated profit to matches and alerts.
- Listing view with a profit calculator, similar asking prices and offers to try.
- Watch previews, and a mute list for sellers and keywords.
- Stock age and watch performance in Analytics.
- CSV exports and a full backup.
- `cmd/demo`, which runs the dashboard on made-up data.
- MCP server for AI agents, either on its own with `-mcp` or attached to a running monitor with `-mcp-url`.
- `-headless`, which serves the API without the dashboard, and an optional API token.
- `auto_save_deal` and `auto_queue_offer` on watches. Drafted offers wait for your approval.
- Watches that follow one seller's profile.
- Brand, category, size, colour, condition and material lookup by name, in the watch editor and at `/api/filters/search` and `/api/catalogs`.
- Size, condition, photo count, seller ID and business sellers on matches and search results.
- Block details for every feed and proxy: kind, count, cooldown and session renewals.

### Changed

- Estimated profit on deals now counts buyer protection when the total price is known. Existing deals show the new figure the next time they are edited.
- Analytics reports one currency instead of adding different ones together.
- The dashboard sends a strict content security policy.
- After a block, a connection sends nothing until its cooldown ends, then tests itself with one request. Repeat blocks wait longer, up to 30 minutes.
- Cloudflare, DataDome and other block pages are recognised on every request, including session renewal and pages sent with a `200` status.
- Conditions are shown in English in every market.

### Fixed

- Nine built-in colour IDs pointed at the wrong colour.
- A refused session is no longer renewed on every poll.
- Random variation could make a poll earlier than `Retry-After` allowed.
