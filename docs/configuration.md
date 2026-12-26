# Configuration

Copy [`config.example.json`](../config.example.json) to `config.json` and start with `-config config.json`. `config.json` is ignored by git, because it can hold secrets.

Anything marked *live* can also be changed in the dashboard without a restart, and is saved back to the file. Without `-config`, dashboard changes last until you stop the program.

- [Watches](#watches)
- [Muting](#muting)
- [Alert channels](#alert-channels)
- [Polling](#polling)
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
| `mode` | `broad` | `broad` or `query`, see below. |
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

Estimated profit is `resale_price` minus the total price including buyer protection. Postage is not known at that point, so it is not included.

### Broad or query?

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
    "attribute_ids": { "brand": [53] }
  }
}
```

The quickest way to write one is to search on Vinted, copy the address, and paste it into **Watches** in the dashboard.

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

`challenge_cooldown` (default `5m`, a top-level key) is how long a feed pauses after a verification challenge.

## Dashboard

| `web_ui` key | Default | Meaning |
| --- | --- | --- |
| `enabled` | `false` | |
| `listen` | `127.0.0.1:8080` | Read [Security](dashboard.md#security) before changing this. |
| `history_size` | `200` | Matches kept in memory for the stream. |
| `data_path` | | File for deals, inventory and orders. **Without it they are lost when the program stops.** |

If `VINTED_HUB_EXT_SECRET` is set in the environment, the extension must send the same value.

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
| `-hub-data FILE` | Where to save deals, inventory and orders. |
| `-api-host`, `-max-catchup-pages`, `-cache-bust` | Override the matching setting. |
| `-emit-initial` | Alert for listings already up at start. |
| `-once` | Poll once and exit. The dashboard stays off. |
| `-list-markets` | Print all markets and exit. |
| `-debug` | More detailed logs. |

Print the five newest UK listings as JSON:

```bash
go run ./cmd/vinted-monitor -once -emit-initial -market uk -per-page 5 -format json
```
