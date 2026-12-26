# Configuration

Copy [`config.example.json`](../config.example.json) to `config.json` and start with `-config config.json`. `config.json` is ignored by git, because it can hold secrets.

Anything marked *live* can also be changed in the dashboard without a restart, and is saved back to the file. Without `-config`, dashboard changes last until you stop the program.

- [Watches](#watches)
- [Muting](#muting)
- [Alert channels](#alert-channels)
- [Polling](#polling)
- [Direct or proxy](#direct-or-proxy)
- [Dashboard](#dashboard)
- [Other settings](#other-settings)
- [Command-line flags](#command-line-flags)

## Watches

*Live.* A watch describes listings you want to hear about.

```json
{
  "name": "Nike under £40",
  "market": "uk",
  "brands": ["Nike"],
  "max_price": 40,
  "exclude": ["kids", "baby"],
  "resale_price": 55
}
```

| Key | Default | Meaning |
| --- | --- | --- |
| `name` | required | Shown on matches and in alerts. Must be unique. |
| `market` | `uk` | Country code. Run with `-list-markets` to see all 28. |
| `enabled` | `true` | |
| `mode` | `broad` | `broad`, `query` or `seller`, see below. |
| `brands` | | Any of these brands. The full brand name must match, ignoring case. |
| `include_all` | | Every word must appear. |
| `include_any` | | At least one word must appear. |
| `exclude` | | No word may appear. |
| `min_price`, `max_price` | | Listed price, before buyer protection. |
| `currency` | | Only listings in this currency. |
| `exclude_promoted` | `false` | Skip paid placements. |
| `resale_price` | | What a typical match resells for. It filters nothing; it adds estimated profit to the dashboard and alerts. |
| `notifiers` | all | Names of the [channels](#alert-channels) to alert. |
| `per_page` | `96` | Listings per request, up to 96. |
| `query` | | Server-side filters for `query` mode. |
| `seller_id` | | The member to follow in `seller` mode. |
| `auto_save_deal` | `false` | Save profitable matches to Deals. Needs `resale_price`. |
| `auto_queue_offer` | `false` | Draft an offer for you to approve. Needs `resale_price`. |
| `auto_save_min_profit` | `0` | Least estimated profit for the two settings above. |

Estimated profit is `resale_price` minus the total price including buyer protection. Postage is not known at that point, so it is not included.

### Broad, query or seller?

**`broad`** watches in the same market share one feed of all new listings and filter it on your machine. Ten broad watches cost the same as one, so prefer this.

**`query`** asks Vinted to filter, using `search_text`, `price_from`, `price_to`, `currency` and `attribute_ids`. Use it for rare items that could scroll off the newest page between polls. Identical queries share one feed.

```json
{
  "name": "Arc'teryx under £250",
  "market": "uk",
  "mode": "query",
  "per_page": 24,
  "query": {
    "search_text": "arcteryx",
    "price_to": 250,
    "currency": "GBP",
    "attribute_ids": { "catalog": [1206] }
  }
}
```

The quickest way to write one is to search on Vinted, copy the address, and paste it into **Watches** in the dashboard. To find an ID by name, use **Find a filter by name** in the watch editor, or [`/api/filters/search`](http-api.md#filter-ids).

**`seller`** follows one member's profile. Paste their profile address into **Watches**, or set `seller_id` to the number in it. Profiles are checked at most once a minute, and all your other filters still apply.

```json
{ "name": "Alex's wardrobe", "market": "uk", "mode": "seller", "seller_id": 12345678 }
```

### Automatic deals and offers

```json
{
  "name": "Carhartt jackets",
  "market": "uk",
  "brands": ["Carhartt"],
  "include_any": ["jacket"],
  "resale_price": 90,
  "auto_save_deal": true,
  "auto_queue_offer": true,
  "auto_save_min_profit": 20
}
```

- **`auto_save_deal`** saves the listing with its total cost and your resale price filled in. A deal you already have is left alone.
- **`auto_queue_offer`** works out an offer from your offer rules, and drafts it if buying at that price makes the minimum profit.
- **Drafts are never sent.** They wait in **Tools** until you act on them. The newest 50 are kept.
- Both need the hub, so run with `-web`, `-headless` or `-mcp`.

## Muting

*Live.* Hides sellers and keywords across every watch, before they reach the stream or any alert.

```json
"mute": {
  "sellers": ["some_reseller"],
  "keywords": ["replica", "bundle"]
}
```

Seller names must match exactly, ignoring case. Keywords match anywhere in the title, brand or details, and need at least 2 characters. Each list holds up to 500 entries.

## Alert channels

*Live.* Without any, matches print to the terminal.

Keep secrets out of the file by naming an environment variable: use `url_env` instead of `url`, and `bot_token_env` instead of `bot_token`. The dashboard never shows stored secrets, and they are removed from logs.

### Telegram

```json
{
  "name": "phone",
  "type": "telegram",
  "bot_token_env": "TELEGRAM_BOT_TOKEN",
  "chat_id": "-1001234567890",
  "thread_id": "42"
}
```

Sends the photo with a button to the listing, or plain text if the photo fails. `thread_id` is optional and picks a topic in a group.

### Discord and Slack

```json
{ "name": "discord", "type": "discord", "url_env": "DISCORD_WEBHOOK_URL" }
```

```json
{ "name": "slack", "type": "slack", "url_env": "SLACK_WEBHOOK_URL" }
```

### Webhook

```json
{ "name": "my-script", "type": "webhook", "url_env": "CUSTOM_WEBHOOK_URL" }
```

Sends each match as JSON in a `POST`. Matches from a watch with a `resale_price` also carry `resale_price` and `est_profit`.

### Terminal

```json
{ "name": "console", "type": "stdout", "format": "text" }
```

`format` can be `text` or `json` (one object per line).

Every channel also accepts `enabled` and `timeout` (default `8s`). Telegram accepts `api_base_url` if you run your own Bot API server.

## Polling

*Live.* The defaults suit one home connection. Going faster mostly earns you rate limits.

| `pacing` key | Default | Meaning |
| --- | --- | --- |
| `interval` | `2s` | Target time between polls for each feed. |
| `max_interval` | `60s` | Slowest it will go when throttled. |
| `jitter_ratio` | `0` | Random variation, from 0 to 0.5. The example file uses `0.15`. |
| `step_down_after` | `5` | Good polls in a row before speeding up again. |
| `max_catchup_pages` | `2` | Extra pages to fetch when a whole page is new, from 0 to 5. |
| `cache_bust` | `true` | Avoid Vinted's cached results, which can be about 2 minutes old. [Details](how-it-works.md#api-quirks). |
| `adaptive_per_page` | `false` | Request fewer listings in quiet periods. |
| `min_per_page` | `24` | Lower limit for the setting above. |

### When Vinted blocks a connection

`challenge_cooldown` (default `5m`, a top-level key) is the first pause after a verification challenge.

- Each block in a row doubles the pause, up to 30 minutes.
- `Retry-After` is always honoured.
- After the pause, one test request goes out. If it works, polling resumes. If not, the pause gets longer.
- All feeds in a market share a connection, so they pause together. With a proxy pool, only the blocked proxy rests.

## Direct or proxy

*Live.* Direct mode polls from your own connection. Proxy mode spreads the same polls across a pool.

```json
"proxies": {
  "mode": "proxy",
  "urls": [
    "http://user:pass@host:8000",
    "socks5://host:1080"
  ],
  "market_urls": {
    "fr": ["http://user:pass@fr-host:8000"]
  },
  "scale_interval": true,
  "min_interval": "200ms"
}
```

| `proxies` key | Default | Meaning |
| --- | --- | --- |
| `mode` | `direct` | `direct` or `proxy`. If you leave it out, adding any proxy turns proxy mode on. Switching to `direct` keeps your list. |
| `urls` | | The main pool, used by every market without its own. If it is empty, those markets poll directly. |
| `market_urls` | | Pools for single markets, such as French proxies for `fr`. A market listed here uses only its own pool. |
| `file` | | Text file with one proxy per line, added to `urls`. Lines starting with `#` are skipped. |
| `scale_interval` | `true` | Poll faster as the pool grows. |
| `min_interval` | `200ms` | Fastest a feed can go when scaling. At least `50ms`. |

Proxies can be HTTP, HTTPS or SOCKS5, up to 500 in total:

- `http://user:pass@host:port`
- `https://user:pass@host:port`
- `socks5://user:pass@host:port`
- `host:port`
- `host:port:user:pass`

### Speed

Polls take turns through the healthy proxies, so each proxy keeps to `pacing.interval` while the feed speeds up. With the default `2s`:

| Healthy proxies | Feed polls every |
| --- | --- |
| 1 | 2 s |
| 4 | 500 ms |
| 10 or more | 200 ms |

A proxy that keeps failing rests while the others carry on, and the feed slows to match.

### Switching

- Desktop app or dashboard: **Direct** or **Proxy**, no restart.
- Command line: `-proxy-mode direct` or `-proxy-mode proxy`.

## Dashboard

| `web_ui` key | Default | Meaning |
| --- | --- | --- |
| `enabled` | `false` | |
| `listen` | `127.0.0.1:8080` | Read [Security](dashboard.md#security) before changing this. |
| `history_size` | `200` | Matches kept in memory for the stream. |
| `data_path` | | File for deals, inventory and orders. **Without it they are lost when the program stops.** |

| Environment variable | Meaning |
| --- | --- |
| `VINTED_MONITOR_API_TOKEN` | Require this [token](http-api.md#token) on the dashboard and API. |
| `VINTED_HUB_EXT_SECRET` | Require this value from the extension. |

## Other settings

| Key | Default | Meaning |
| --- | --- | --- |
| `api_host_mode` | `edge` | `edge` uses Vinted's global gateway and falls back to the market's own. `market` always uses the market's own. |
| `emit_initial` | `false` | Alert for listings already up when the monitor starts. |
| `dedup_capacity` | `10000` | Listings each feed remembers, so none is reported twice. |
| `request_timeout` | `8s` | |
| `refresh_margin` | `5m` | How early to renew the anonymous session. |
| `user_agent` | `vinted-monitor/1.0` | |

## Command-line flags

| Flag | Meaning |
| --- | --- |
| `-config FILE` | Use a config file. |
| `-market`, `-brands`, `-keywords`, `-max-price`, `-per-page`, `-interval`, `-format` | Describe one watch without a config file. |
| `-web`, `-web-addr ADDR` | Turn on the dashboard, optionally on another address. |
| `-headless` | Serve the [HTTP API](http-api.md) without the dashboard. |
| `-api-token TOKEN` | Require a token. `VINTED_MONITOR_API_TOKEN` does the same and stays out of process lists. |
| `-mcp` | Serve [MCP](mcp.md) on stdin and stdout for AI agents. |
| `-mcp-url URL` | Connect `-mcp` to a monitor that is already running. |
| `-hub-data FILE` | Where to save deals, inventory and orders. |
| `-proxy-mode MODE` | `direct` or `proxy`. |
| `-proxy LIST` | Add proxies, separated by commas. Turns proxy mode on unless `-proxy-mode` says otherwise. |
| `-proxy-file FILE` | Read proxies from a file. Turns proxy mode on in the same way. |
| `-api-host`, `-max-catchup-pages`, `-cache-bust` | Override the matching setting. |
| `-emit-initial` | Alert for listings already up at start. |
| `-once` | Poll once and exit. The dashboard stays off. |
| `-list-markets` | Print all markets and exit. |
| `-debug` | More detailed logs. |

Print the five newest UK listings as JSON:

```bash
go run ./cmd/vinted-monitor -once -emit-initial -market uk -per-page 5 -format json
```
