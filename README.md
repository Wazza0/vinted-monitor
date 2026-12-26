<h1 align="center">vinted-monitor</h1>

<p align="center">
  Spot underpriced Vinted listings seconds after they go up, then track them from deal to sale.<br>
  One Go binary, no dependencies, and everything stays on your machine.
</p>

<p align="center">
  <a href="https://github.com/Wazza0/vinted-monitor/actions/workflows/ci.yml"><img src="https://github.com/Wazza0/vinted-monitor/actions/workflows/ci.yml/badge.svg" alt="CI status"></a>
  <img src="https://img.shields.io/badge/go-1.24%2B-00ADD8" alt="Go 1.24 or newer">
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-blue" alt="MIT license"></a>
</p>

<picture>
  <source media="(prefers-color-scheme: light)" srcset="docs/images/live-light.png">
  <img src="docs/images/live-dark.png" alt="The Live page: feed health at the top, and a stream of new listings with estimated profit on each photo">
</picture>

## Try it in one minute

The demo runs the full dashboard on made-up listings. It never contacts Vinted and saves nothing.

```bash
go run ./cmd/demo
```

Open <http://127.0.0.1:8085>.

## Run it for real

You need [Go 1.24 or newer](https://go.dev/dl/).

```bash
cp config.example.json config.json
go run ./cmd/vinted-monitor -config config.json
```

Open <http://127.0.0.1:8080>. Watches, alerts and polling speed can all be changed there while it runs, and changes are saved back to `config.json`.

Or skip the config file:

```bash
go run ./cmd/vinted-monitor -market uk -brands Nike -max-price 40 -web
```

> [!IMPORTANT]
> Automated polling can lead to rate limits (`429`) or verification challenges (`403`). vinted-monitor does not bypass bot protection, CAPTCHAs or rate limits: when Vinted pushes back, it pauses and slows down. Read Vinted's Terms of Service and `robots.txt` before running it continuously. This project is not affiliated with Vinted.

## What it does

### Find

- **Live stream** of new matches across 28 markets. It holds new listings back while you pause, scroll or hover, so cards never move under your cursor.
- **Estimated profit on every match.** Give a watch a typical resale price and each listing shows its margin after buyer protection. Sort by it, or only get alerted above a minimum.
- **Preview a watch** against the newest listings before you save it.
- **Mute** sellers and keywords everywhere at once.
- **Alerts** by Telegram, Discord, Slack, webhook, desktop notification or sound.

<img src="docs/images/watch-preview.png" alt="Creating a watch, with a preview showing that 14 of the 96 newest listings match">

### Decide

Open any listing to see what similar items are priced at, what you would make after postage, and three offers worth trying. Press <kbd>j</kbd> and <kbd>k</kbd> to move through the stream.

<img src="docs/images/inspector.png" alt="A listing open beside the stream, with a profit calculator and a histogram of similar asking prices">

### Sell

- **Deals, inventory and orders**, with cost and profit carried from one to the next.
- **Analytics**: profit over time, stock that has sat too long, and which watches actually make money.
- **CSV export and full backup** in one click.
- **Optional Chrome extension** that syncs your wardrobe, sales and inbox through your own logged-in tab. Cookies never leave the browser.

<picture>
  <source media="(prefers-color-scheme: light)" srcset="docs/images/analytics-light.png">
  <img src="docs/images/analytics-dark.png" alt="The Analytics page: profit, revenue, stock age and sell-through by category">
</picture>

## Documentation

| Page | What is in it |
| --- | --- |
| [Configuration](docs/configuration.md) | Watches, alert channels, muting, polling and command-line flags |
| [Dashboard guide](docs/dashboard.md) | Every page, keyboard shortcuts, the extension, backups and security |
| [HTTP API](docs/http-api.md) | Endpoints for your own scripts |
| [How it works](docs/how-it-works.md) | Measured endpoints, caching, pacing and API quirks |
| [Contributing](CONTRIBUTING.md) | Project layout and how to run the checks |

## Security

The dashboard has no login, so it listens on `127.0.0.1` only. Don't expose it to a network without an authenticated reverse proxy in front. Report vulnerabilities [privately](SECURITY.md).

## License

[MIT](LICENSE)
