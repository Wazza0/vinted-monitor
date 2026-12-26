# HTTP API

The dashboard is built on this API, and you can use it from your own scripts. It may change between versions.

Requests and responses are JSON unless noted. Errors look like `{"error": "what went wrong"}`.

- **Without the dashboard:** start with `-headless`. `/` returns a small JSON status and `/assets` returns `404`.
- **With AI agents:** use the [MCP server](mcp.md).

```bash
curl -s "http://127.0.0.1:8080/api/search?market=uk&q=arcteryx+beta&per_page=48"
```

## Token

Off by default. Set `VINTED_MONITOR_API_TOKEN` or `-api-token` to require one:

```bash
curl -s -H "Authorization: Bearer $VINTED_MONITOR_API_TOKEN" http://127.0.0.1:8080/api/state
```

- Every route needs it except `GET /api/health`. A missing or wrong token returns `401`.
- With the dashboard on, the browser asks you to sign in. Enter any user name and use the token as the password.
- The Chrome extension cannot send it. Set `VINTED_HUB_EXT_SECRET` as well, and the extension gets in with that.

## Monitor

| Request | Purpose |
| --- | --- |
| `GET /api/health` | Is it running? |
| `GET /api/state` | Feeds, proxy pools, totals and settings in one response. See [Blocks](#blocks) |
| `GET /api/matches?limit=&watch=&market=&min_profit=` | Recent matches, newest first |
| `GET /api/events` | New matches as server-sent events, named `match` |
| `GET /api/config` | Current settings, with secrets masked |
| `PUT /api/watches` | Replace all watches |
| `POST /api/watches` | Create one watch, or change the one with the same name. Takes `{"watch": {...}}`. Fields you leave out keep their value, and `null` clears one |
| `DELETE /api/watches/{name}` | Delete one watch |
| `POST /api/watches/preview` | Try a watch against the newest listings without saving it |
| `POST /api/watches/import-url` | Turn a Vinted search or seller profile address into a watch |
| `PUT /api/mute` | Replace the muted sellers and keywords |
| `PUT /api/notifiers` | Replace all alert channels |
| `POST /api/notifiers/test` | Send a test alert |
| `PUT /api/pacing` | Change polling speed |
| `PUT /api/proxies` | Replace the proxy settings. Send `keep_urls` and `keep_market_urls` as `true` to keep the saved lists. Pool health is in `GET /api/state` |
| `POST /api/proxies/test` | Fetch one listing through a proxy. Takes `proxy_url` and `market`, or uses the first saved proxy |
| `GET /api/search` | Search a market. Takes `market`, `q`, `price_from`, `price_to`, `currency`, `order`, `page`, `per_page`, and comma-separated `brand_ids`, `catalog_ids`, `size_ids`, `status_ids`, `color_ids` and `material_ids` |
| `GET /api/filters/search?type=&q=&market=&catalog_id=` | Turn a name into Vinted IDs. See [Filter IDs](#filter-ids) |
| `GET /api/catalogs?q=&market=&limit=` | A market's category tree, with full paths |
| `GET /api/reference` | Known filter IDs and endpoints |

Matches and search results include `size`, `condition` (in English), `photo_count`, `seller_id`, `service_fee` and `business` when Vinted sends them.

### Filter IDs

`type` is `brand`, `category`, `size`, `color`, `condition` or `material`.

```bash
curl -s "http://127.0.0.1:8080/api/filters/search?type=brand&q=nike"
```

```json
{ "market": "uk", "type": "brand", "attribute": "brand", "source": "live", "options": [{ "id": 53, "title": "Nike" }] }
```

- `attribute` is the key to use in a watch's `query.attribute_ids`.
- `brand` needs `q`. `size` needs `catalog_id`, because each category has its own sizes.
- Brands and sizes are cached for 6 hours, categories for 24.
- `source` is `built_in` for conditions and colours, and for categories while Vinted is unreachable.

### Blocks

When Vinted blocks a connection, the monitor stops using it until the cooldown ends. Requests that need it return at once with `Retry-After`:

- `429` after a rate limit
- `503` after a challenge or a refused session

`GET /api/state` shows what happened.

| Field | Where | Meaning |
| --- | --- | --- |
| `last_block_kind`, `last_block_at`, `blocks_total` | feeds | The latest block, and how many so far |
| `cooldown_until` | feeds, proxy slots | When polling resumes |
| `token_refreshes_total` | feeds | Anonymous sessions renewed |
| `state` | proxy slots | `healthy`, `cooldown` or `half_open` (one test request is allowed) |
| `block_kind`, `consec_blocks`, `last_error` | proxy slots | The current run of blocks, with passwords removed |

Kinds: `cloudflare`, `datadome`, `waf_html`, `challenge`, `rate_limit`, `soft_block`, `auth`.

## Selling

| Request | Purpose |
| --- | --- |
| `GET`, `POST /api/hub/deals` | List or save deals |
| `PATCH`, `DELETE /api/hub/deals/{id}` | Change or delete a deal |
| `POST /api/hub/deals/{id}/promote` | Move a bought deal into inventory |
| `GET`, `POST /api/hub/inventory` | List or add items |
| `PATCH`, `DELETE /api/hub/inventory/{id}` | Change or delete an item |
| `GET`, `POST /api/hub/orders` | List or record orders |
| `PATCH`, `DELETE /api/hub/orders/{id}` | Change or delete an order |
| `GET /api/hub/analytics?days=30` | Report for 1 to 365 days |
| `GET /api/hub/export/{kind}.csv` | CSV of `deals`, `inventory` or `orders` |
| `GET /api/hub/backup` | Everything, as one JSON file |
| `GET`, `PUT /api/hub/offers/settings` | Offer rules |
| `POST /api/hub/offers/calculate` | Suggest offers for an asking price |
| `POST /api/hub/offers/evaluate` | Check an incoming offer against your rules |
| `POST /api/hub/shipping/validate-label` | Check that a label link belongs to Vinted |
| `GET`, `POST`, `DELETE /api/hub/categories` | Category mappings |
| `GET /api/hub/activity` | Recent activity |

## Extension

| Request | Purpose |
| --- | --- |
| `GET /api/ext/ping`, `GET /api/ext/status` | Connection status |
| `POST /api/ext/connect`, `POST /api/ext/disconnect` | Connect or disconnect an account |
| `GET /api/hub/ext/status`, `POST /api/hub/ext/disconnect` | The same for the dashboard, which needs no extension secret |
| `POST /api/ext/watch-url` | Add the search open in the browser as a watch |
| `GET /api/extension/download`, `GET /api/extension/version` | The packaged extension |
| `POST /api/hub/sync/wardrobe`, `POST /api/hub/sync/orders` | Store synced listings and sales |
| `GET`, `POST /api/hub/queue`, `PATCH`, `DELETE /api/hub/queue/{id}` | Actions waiting for a Vinted tab. See [Drafts](#drafts) |

### Drafts

Post an action with `"draft": true` to hold it for approval. Watches with `auto_queue_offer` and AI agents always create drafts.

- A draft never runs. Approve it in **Tools**, or `PATCH` its `status` to `pending`.
- `missing` lists what it still needs. An offer needs a `transaction_id`, which a new listing does not have, so open the listing and send that offer yourself.
