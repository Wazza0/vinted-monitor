# HTTP API

The dashboard is built on this API, and you can use it from your own scripts. It has no authentication and may change between versions.

Requests and responses are JSON unless noted. Errors look like `{"error": "what went wrong"}`.

```bash
curl -s "http://127.0.0.1:8080/api/search?market=uk&q=arcteryx+beta&per_page=48"
```

## Monitor

| Request | Purpose |
| --- | --- |
| `GET /api/health` | Is it running? |
| `GET /api/state` | Feeds, totals and settings in one response |
| `GET /api/matches?limit=&watch=&market=` | Recent matches, newest first |
| `GET /api/events` | New matches as server-sent events, named `match` |
| `GET /api/config` | Current settings, with secrets masked |
| `PUT /api/watches` | Replace all watches |
| `POST /api/watches/preview` | Try a watch against the newest listings without saving it |
| `POST /api/watches/import-url` | Turn a Vinted search address into a watch |
| `PUT /api/mute` | Replace the muted sellers and keywords |
| `PUT /api/notifiers` | Replace all alert channels |
| `POST /api/notifiers/test` | Send a test alert |
| `PUT /api/pacing` | Change polling speed |
| `PUT /api/proxies` | Replace the proxy settings. Send `keep_urls` and `keep_market_urls` as `true` to keep the saved lists. Pool health is in `GET /api/state` |
| `POST /api/proxies/test` | Fetch one listing through a proxy. Takes `proxy_url` and `market`, or uses the first saved proxy |
| `GET /api/search` | Search a market. Takes `market`, `q`, `price_from`, `price_to`, `currency`, `order`, `page` and `per_page` |
| `GET /api/reference` | Known filter IDs and endpoints |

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
| `GET`, `POST /api/hub/queue`, `PATCH`, `DELETE /api/hub/queue/{id}` | Actions waiting for a Vinted tab |
