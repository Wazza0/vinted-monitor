# How it works

vinted-monitor reads the same public catalogue feed that Vinted’s own site and app use. It is built to run from one home IP address: instead of polling harder, it sends fewer and smaller requests. This page records what was measured and why the defaults are what they are.

## Endpoints compared

| Method | Status | Wire size (gzip/br) | Latency | Freshness | Notes |
| --- | --- | --- | --- | --- | --- |
| `GET https://api.edge.vinted.com/svc-catalogue/items` | `200 OK` | `~2.4 KB` (`per_page=5`), `~10.1 KB` (`24`), `~38 KB` (`96`) | `58–71 ms` cached / `110–186 ms` live | **Real-time** (`cache_bust: true`) | **Default (`api_host_mode: "edge"`).** Same `/svc-catalogue/items` route used by the official app; accepts `Authorization: Bearer <access_token_web>` from `HEAD /`, ~17–32% faster than regional `api.<domain>`, rotates a non-exclusive sub-unit price bound (`price_from=0.001..0.999`) to bypass Vinted's ~120s query cache (~33 new UK items/sec captured live at 1.5s polls), multiplexes all markets over one shared HTTP/2 pool, and automatically falls back to `api.<domain>`. |
| `GET https://api.<domain>/svc-catalogue/items` | `200 OK` | `~2.8 KB` (`5`), `~10.3 KB` (`24`), `36.5 KB br / 38.9 KB gz` (`96`) | `59–83 ms` warm (`78 ms` median) | Live (~120s server query cache) | Fallback / selectable via `api_host_mode: "market"` (`-api-host market`). Clean JSON with `user.login`, `item_box`, `price`, `total_item_price`, `photo.url`, `view_count`. `per_page` is capped at `96`. |
| `GET .../svc-catalogue/items?page=2&time=<pagination.time>` | `200 OK` | `~2.7 KB` (`5`) | `~54 ms` warm | Snapshot-aligned | Used automatically for zero-miss catch-up (`pacing.max_catchup_pages`, default `2`) whenever page 1 returns 100% unseen items. |
| `GET https://api.<domain>/svc-catalogue/blocks` | `200 OK` | `~2.4–5.0 KB` | Similar | Shares `/items` cache | Larger block wrapper (ads/banners) over the same underlying cache. |
| `HEAD https://www.<domain>/` | `200 OK` | `0 B` body | Single round-trip | n/a | Issues `access_token_web` (24h) and `refresh_token_web` (90d) cookies with no HTML download. |
| `POST https://www.<domain>/web/api/auth/refresh` | `200 OK` | `83 B` | `~340 ms` cold | n/a | Refreshes `access_token_web` cleanly before expiry. |
| `GET https://www.<domain>/catalog?order=newest_first` | `200 OK` | `515 KB` (`3.69 MB` raw) | `469–821 ms` | Staler than API | ~13–50× heavier and ~7× slower than `/svc-catalogue/items`. |
| `GET https://www.<domain>/catalog?order=newest_first&_rsc` (`RSC: 1`) | `200 OK` | `457 KB` (`2.68 MB` raw) | `524 ms` | Live | Ships feature flags and category tree on every request. |
| `GET https://www.<domain>/sitemaps/uk/fresh-items.xml` | `200 OK` | `~140 KB` (`358 KB` raw) | `235 ms` | ~15 min stale | Useful only for backfill, not live monitoring. |
| `www.<domain>/api/v2/catalog/items` | `404` | n/a | n/a | Dead | Legacy Rails route removed on tested markets (UK, FR). |
| `core.<domain>/api/v2/catalog/items` | `404` | n/a | n/a | Dead | Legacy core route removed on tested markets (UK, FR). |
| `core.<domain>/svc-catalogue/items` | `403` | n/a | n/a | Blocked | Internal RBAC denied externally. |
| Official Vinted Pro API | Allowlist | n/a | n/a | Own shop only | No public catalogue search endpoint. |

## Techniques

Combining these techniques maximizes throughput per IP while staying strictly within legitimate read-only access:

1. **Global Edge API (`api.edge.vinted.com`) with Bearer auth & fallback:** Routes `GET /svc-catalogue/items` over Vinted's global edge gateway using `Authorization: Bearer <access_token_web>` (~65 ms warm median vs ~78 ms on `api.<domain>`), sharing one persistent HTTP/2 connection pool and TLS 1.3 session cache across markets, with automatic fallback to `api.<domain>`.
2. **Zero-body `HEAD /` bootstrap + `POST /web/api/auth/refresh`:** Obtains and renews anonymous `access_token_web` / `refresh_token_web` tokens without downloading megabytes of page HTML.
3. **Pooled streaming gzip-to-JSON decode + true wire-byte metrics:** Streams compressed responses directly through a `sync.Pool` of `gzip.Reader` into `json.NewDecoder` (eliminating ~410 KB raw-body buffer allocations per `per_page=96` poll) and reports exact wire bytes.
4. **Broad-feed fan-out & snapshot-aligned catch-up (`pagination.time`):** All `mode: "broad"` watches on the same market share **one** poller and filter in memory. When a poll saturates page 1 with 100% unseen items, `vinted-monitor` immediately fetches `page=2..N` with `&time=<pagination.time>` (~54 ms/page) so bursts or post-cache refreshes don't drop listings.
5. **Drift-free cadence + adaptive AIMD pacing:** Subtracts successful poll RTT from the next sleep to prevent cadence drift, backs off exponentially on `429`/`403`/`5xx` (honoring `Retry-After`), cools down on `Cf-Mitigated: challenge`, and cautiously steps back down toward `pacing.interval` after sustained `200 OK` streaks.
6. **Optional adaptive `per_page` payload minimization:** When `pacing.adaptive_per_page` is enabled, polls shrink `per_page` toward `pacing.min_per_page` during quiet periods (`<= 25%` new-item churn) to cut wire bytes and automatically double back toward the watch's configured `per_page` when saturation reaches `>= 75%`.

## When Vinted says no

| Kind | Recognised by |
| --- | --- |
| `cloudflare` | `Cf-Mitigated: challenge`, or a Cloudflare challenge page |
| `datadome` | `X-DataDome` or `X-DD-B` on a refusal, a `datadome` cookie on a refusal, or `captcha-delivery.com` in the body |
| `waf_html` | An HTML page where JSON was expected, whatever the status |
| `challenge` | Any other verification challenge |
| `rate_limit` | `429` |
| `soft_block` | `200` with an error code, or a broken body |
| `auth` | A session that is refused again after renewal |

1. **Sessions:** a refused session is renewed once and the request retried once. Feeds that notice at the same time share one renewal. After two failed renewals, the client waits before trying again.
2. **Cooldown:** a blocked connection rests for `challenge_cooldown`, then twice as long for each block in a row, up to 30 minutes. `Retry-After` is honoured if it is longer.
3. **Half open:** one request tests the connection when the cooldown ends. `200 OK` clears the record.
4. **Reloads:** changing proxies or watches does not clear a cooldown.
5. **Logs:** each block is one warning with its kind, provider, proxy (password removed), count and next attempt.

## API quirks

- **Filters changed:** Legacy `brand_ids=53` is silently ignored on `/svc-catalogue/items`. Use `attribute_ids[brand]=53`, `attribute_ids[catalog]=5`, etc. (handled automatically by `query.attribute_ids` and the catalog URL importer).
- **Server-side ~120s query cache (bypassed via `pacing.cache_bust`):** Vinted's `svc-catalogue` caches identical anonymous filter queries server-side for ~120 seconds (ignoring `per_page`, `time`, `search_session_id`, and `Cache-Control`). With `pacing.cache_bust: true` (default), each poll rotates a non-exclusive sub-unit price bound (`price_from=0.001..0.999` when unset, `price_to=9990001..9990999` when only `price_from` is set, or `price_to + 0.0001..0.0099` when both are set), keeping every listing included while delivering real-time listings every poll (~1.5–2s end-to-end). Set `pacing.cache_bust: false` (or `-cache-bust=false`) to disable.
- **`new_since` is non-filtering for anonymous reads:** Accepted with `200 OK` (even paired with `search_type=saved`), but still returns full pages rather than a strict delta feed.
- **IDs are not strictly monotonic:** Listings ordered by `newest_first` can appear out of ID order, so deduplication uses a bounded FIFO `SeenSet` rather than `id > lastMaxID`.
- **US API host:** In `api_host_mode: "market"`, `vinted.com` uses `api.www.vinted.com`; all other markets use `api.<domain>` (e.g. `api.vinted.co.uk`, `api.vinted.fr`, `api.vinted.com.au`).
- **Anonymous `item_box` locale:** `/svc-catalogue/items` returns French size and condition text regardless of `Accept-Language`. Known conditions are translated to English, so filters can match either.
- **Brand search is live, suggestions are not:** `/svc-filters/filters/search`, `/svc-filters/filters/facets` and `/svc-navigation/navigation_catalogs` answer anonymous sessions. `/search-bar/v2/suggestions` returns `404` on the edge host and `400` on market hosts.
- **Seller filter on the catalogue is ignored:** `user_ids[]` on `/svc-catalogue/items` returns everyone's listings. Seller watches read `www.<domain>/api/v2/wardrobe/<id>/items` instead, which works without an account.
- **Legitimate read-only access only:** No TLS fingerprint spoofing, Android device/attestation spoofing, or anti-bot/Cloudflare/DataDome/CAPTCHA/rate-limit bypasses are implemented.
