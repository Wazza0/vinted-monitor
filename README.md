<h1 align="center">vinted-monitor</h1>

<p align="center">Spot underpriced Vinted listings seconds after they go up, then track them from deal to sale.</p>

<p align="center">
  <a href="https://github.com/Wazza0/vinted-monitor/actions/workflows/ci.yml"><img src="https://github.com/Wazza0/vinted-monitor/actions/workflows/ci.yml/badge.svg" alt="CI status"></a>
  <img src="https://img.shields.io/badge/go-1.24%2B-00ADD8" alt="Go 1.24 or newer">
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-blue" alt="MIT license"></a>
</p>

<picture>
  <source media="(prefers-color-scheme: light)" srcset="docs/images/live-light.png">
  <img src="docs/images/live-dark.png" alt="The Live page: feed health at the top, and a stream of new listings with estimated profit on each photo">
</picture>

## Demo

```bash
go run ./cmd/demo
```

Open <http://127.0.0.1:8085>. Every listing is made up.

## Windows

[Download the latest release](https://github.com/Wazza0/vinted-monitor/releases/latest)

- **`vinted-monitor-desktop.exe`**: native GPUI app. Open it and the hub starts too.
- **`vinted-monitor.exe`**: Web Hub in your browser.

Keep both in one folder with your `config.json`. They share it, and the same `hub-data.json`.

```powershell
copy config.example.json config.json
.\vinted-monitor.exe -config config.json
```

Open <http://127.0.0.1:8080>.

## From source

[Go 1.24](https://go.dev/dl/) or newer, on Windows, macOS or Linux.

```bash
cp config.example.json config.json
go run ./cmd/vinted-monitor -config config.json
```

## Direct or proxy

- **Direct**: your own connection. This is the default.
- **Proxy pool**: HTTP, HTTPS and SOCKS5.
- **Faster with every proxy**: polls are staggered across the pool. At 2 s each, 4 proxies poll every 500 ms.
- **Per-market GeoIP**: French proxies for France, US proxies for the US.
- **One click to switch** in the desktop app or Web Hub, or start with `-proxy-mode`.

```bash
go run ./cmd/vinted-monitor -config config.json -proxy-mode proxy -proxy-file proxies.txt
```

## Find

- Live stream across 28 markets
- Estimated profit on every match with a resale price
- Watch previews against the newest listings
- Muted sellers and keywords
- Telegram, Discord, Slack, webhook, desktop and sound alerts

<img src="docs/images/live-real.png" alt="Live UK Vinted feed at 184 ms edge latency with real listings streaming in">

<img src="docs/images/watch-preview.png" alt="Creating a watch, with a preview showing that 14 of the 96 newest listings match">

## Decide

- Asking prices of similar items
- Profit after buyer protection and postage
- Three offers worth trying

<img src="docs/images/inspector.png" alt="A listing open beside the stream, with a profit calculator and a histogram of similar asking prices">

## Sell

- Deals, inventory and orders
- Cost and profit carried from one to the next
- Stock age, sell-through and your best watches
- CSV export and full backup

<picture>
  <source media="(prefers-color-scheme: light)" srcset="docs/images/analytics-light.png">
  <img src="docs/images/analytics-dark.png" alt="The Analytics page: profit, revenue, stock age and sell-through by category">
</picture>

## Chrome extension

- Syncs your wardrobe, sales and inbox
- Runs in your own logged-in tab
- Cookies stay in the browser

Download it from **Tools** in the Web Hub.

## Docs

- [Configuration](docs/configuration.md)
- [Dashboard](docs/dashboard.md)
- [HTTP API](docs/http-api.md)
- [How it works](docs/how-it-works.md)
- [Contributing](CONTRIBUTING.md)
- [Security](SECURITY.md)

## Licence

[MIT](LICENSE)
