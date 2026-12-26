package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

const defaultListLimit = 50

// tool is one MCP tool. Read-only tools never change the hub.
type tool struct {
	name, title, description string
	input                    schema
	readOnly                 bool
	destructive              bool
	idempotent               bool
	// openWorld marks tools that contact Vinted rather than only the local hub.
	openWorld bool
	run       func(context.Context, *call) (any, error)
}

// call is one validated tool invocation.
type call struct {
	backend Backend
	args    map[string]any
}

func (c *call) text(name string) string {
	s, _ := c.args[name].(string)
	return strings.TrimSpace(s)
}

func (c *call) int(name string, fallback int) int {
	if n, ok := c.args[name].(json.Number); ok {
		if v, err := n.Int64(); err == nil {
			return int(v)
		}
	}
	return fallback
}

// fields returns the given arguments, except for the named ones.
func (c *call) fields(except ...string) map[string]any {
	out := maps.Clone(c.args)
	for _, name := range except {
		delete(out, name)
	}
	return out
}

func (c *call) send(ctx context.Context, method, path string, body any) (map[string]any, error) {
	data, err := c.backend.Call(ctx, method, path, body)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var out map[string]any
	if err := dec.Decode(&out); err != nil {
		return nil, fmt.Errorf("the hub sent a reply that is not JSON; check that this is a vinted-monitor address")
	}
	return out, nil
}

func (c *call) get(ctx context.Context, path string, query url.Values) (map[string]any, error) {
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	return c.send(ctx, http.MethodGet, path, nil)
}

// query builds a query string from the arguments that are set.
func (c *call) query(names ...string) url.Values {
	out := url.Values{}
	for _, name := range names {
		switch v := c.args[name].(type) {
		case string:
			if v = strings.TrimSpace(v); v != "" {
				out.Set(name, v)
			}
		case json.Number:
			out.Set(name, v.String())
		case []any:
			parts := make([]string, len(v))
			for i, item := range v {
				parts[i] = fmt.Sprint(item)
			}
			if len(parts) > 0 {
				out.Set(name, strings.Join(parts, ","))
			}
		}
	}
	return out
}

// trim cuts a list in a reply down to limit entries and drops thumbnails, which only cost
// an agent tokens.
func trim(reply map[string]any, key string, limit int) map[string]any {
	list, _ := reply[key].([]any)
	if limit > 0 && len(list) > limit {
		list = list[:limit]
	}
	for _, entry := range list {
		if item, ok := entry.(map[string]any); ok {
			delete(item, "image_url")
			delete(item, "item_photo")
			delete(item, "photos")
		}
	}
	if list == nil {
		list = []any{}
	}
	reply[key] = list
	reply["returned"] = len(list)
	return reply
}

func pick(reply map[string]any, keys ...string) map[string]any {
	out := make(map[string]any, len(keys))
	for _, key := range keys {
		if v, ok := reply[key]; ok {
			out[key] = v
		}
	}
	return out
}

// --- Shared argument descriptions ---

func marketArg() schema {
	return withDefault(text("Market code, such as uk, fr, de or us"), "uk")
}

func limitArg(fallback int) schema {
	return withDefault(integer("Most entries to return"), fallback)
}

func watchArgs() schema {
	return schema{
		"name":                 text("Unique watch name"),
		"market":               text("Market code, such as uk, fr, de or us. New watches default to uk"),
		"enabled":              boolean("Whether the watch polls. New watches start enabled"),
		"mode":                 oneOf("broad filters every new listing in the market here, query runs its own Vinted search, seller follows one member", "broad", "query", "seller"),
		"query":                object(queryArgs()),
		"seller_id":            integer("Vinted member ID to follow, for mode seller only"),
		"brands":               listOf("string", "Brand names to keep"),
		"include_any":          listOf("string", "Keep listings with at least one of these words"),
		"include_all":          listOf("string", "Keep listings with all of these words"),
		"exclude":              listOf("string", "Drop listings with any of these words"),
		"min_price":            number("Lowest item price"),
		"max_price":            number("Highest item price"),
		"currency":             text("Only this currency, such as GBP"),
		"exclude_promoted":     boolean("Skip promoted listings"),
		"resale_price":         number("Expected selling price, used to estimate profit"),
		"notifiers":            listOf("string", "Alert channel names. Leave out to use every enabled channel"),
		"per_page":             integer("Listings per poll, 1 to 96"),
		"auto_save_deal":       boolean("Save matches to deals when their estimated profit reaches auto_save_min_profit. Needs resale_price"),
		"auto_save_min_profit": number("Smallest estimated profit for auto_save_deal and auto_queue_offer. Defaults to 0"),
		"auto_queue_offer":     boolean("Draft an offer for the user to approve when it would reach the minimum profit. Needs resale_price"),
	}
}

func queryArgs() schema {
	return schema{
		"search_text": text("Search words"),
		"price_from":  number("Lowest price"),
		"price_to":    number("Highest price"),
		"currency":    text("Currency of the price range"),
		"attribute_ids": schema{
			"type":        "object",
			"description": "Vinted filter IDs by attribute, from lookup_vinted_filters. Example: {\"brand\":[53],\"catalog\":[1206]}",
		},
	}
}

func dealArgs() schema {
	return schema{
		"target_buy_price": number("What the user would pay in total"),
		"est_resale_price": number("Expected selling price"),
		"status":           oneOf("Deal status", "watching", "offered", "bought", "passed"),
		"notes":            text("Notes"),
	}
}

func inventoryArgs() schema {
	return schema{
		"title":              text("Item title"),
		"description":        text("Listing description"),
		"price":              number("List price"),
		"buy_price":          number("What the item cost"),
		"currency":           text("Currency code, such as GBP"),
		"brand":              text("Brand"),
		"category":           text("Category"),
		"condition":          text("Condition, such as very_good"),
		"size":               text("Size"),
		"color":              text("Colour"),
		"sku":                text("SKU or storage location"),
		"weight_g":           integer("Weight in grams"),
		"quantity":           integer("Quantity bought"),
		"quantity_available": integer("Quantity left"),
		"status":             oneOf("Stock status", "draft", "active", "sold", "archived"),
		"notes":              text("Notes"),
		"vinted_item_id":     text("Vinted item ID, when listed"),
		"vinted_url":         text("Vinted listing URL"),
	}
}

func idArg(what string) schema { return schema{"id": integer(what + " ID in the hub")} }

func pathID(prefix string, c *call, suffix string) string {
	return prefix + strconv.Itoa(c.int("id", 0)) + suffix
}

func clearArg(fields ...string) schema {
	item := schema{"type": "string", "enum": fields}
	return schema{"clear": schema{"type": "array", "description": "Fields to empty", "items": item}}
}

func (c *call) cleared() []string {
	list, _ := c.args["clear"].([]any)
	out := make([]string, 0, len(list))
	for _, v := range list {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// patch sends the arguments as a partial update, turning "clear" into the API's own flags.
func (c *call) patch(ctx context.Context, path string) (any, error) {
	body := c.fields("id", "clear")
	for _, name := range c.cleared() {
		body["clear_"+name] = true
	}
	if len(body) == 0 {
		return nil, errors.New("give at least one field to change")
	}
	return c.send(ctx, http.MethodPatch, path, body)
}

// --- Tools ---

var tools = []tool{
	{
		name: "search_vinted", title: "Search Vinted",
		description: "Search live Vinted listings and get price comparables (min, p25, median, average, p75, max) for the results. " +
			"Prices are asking prices, not sales. Sends one request to Vinted.",
		input: object(schema{
			"query":        text("Search words"),
			"market":       marketArg(),
			"brand_ids":    listOf("integer", "Brand IDs from lookup_vinted_filters"),
			"catalog_ids":  listOf("integer", "Category IDs from lookup_vinted_filters"),
			"size_ids":     listOf("integer", "Size IDs"),
			"status_ids":   listOf("integer", "Condition IDs"),
			"color_ids":    listOf("integer", "Colour IDs"),
			"material_ids": listOf("integer", "Material IDs"),
			"price_from":   number("Lowest price"),
			"price_to":     number("Highest price"),
			"order":        withDefault(oneOf("Sort order", "relevance", "newest_first", "price_low_to_high", "price_high_to_low"), "relevance"),
			"page":         integer("Results page, from 1"),
			"limit":        limitArg(20),
		}),
		readOnly: true, openWorld: true,
		run: func(ctx context.Context, c *call) (any, error) {
			q := c.query("market", "brand_ids", "catalog_ids", "size_ids", "status_ids", "color_ids", "material_ids", "price_from", "price_to", "order", "page")
			q.Set("q", c.text("query"))
			if q.Get("order") == "" {
				q.Set("order", "relevance")
			}
			// A full page costs the same single request and gives sounder price statistics.
			q.Set("per_page", "96")
			reply, err := c.get(ctx, "/api/search", q)
			if err != nil {
				return nil, err
			}
			return trim(reply, "items", c.int("limit", 20)), nil
		},
	},
	{
		name: "lookup_vinted_filters", title: "Look up Vinted filter IDs",
		description: "Turn a brand, category, size, colour, condition or material name into the IDs that search_vinted and watches use. " +
			"The reply's attribute is the key for a watch's query.attribute_ids. Results are cached for hours.",
		input: object(schema{
			"type":       oneOf("What to look up", "brand", "category", "size", "color", "condition", "material"),
			"query":      text("Name to search for. Required for brand; leave out to list the others"),
			"market":     marketArg(),
			"catalog_id": integer("Category ID. Required for size, because each category has its own sizes"),
		}, "type"),
		readOnly: true, openWorld: true,
		run: func(ctx context.Context, c *call) (any, error) {
			q := c.query("type", "market", "catalog_id")
			if name := c.text("query"); name != "" {
				q.Set("q", name)
			}
			return c.get(ctx, "/api/filters/search", q)
		},
	},
	{
		name: "get_status", title: "Get monitor status",
		description: "Health of every feed (latency, blocks, cooldowns), proxy pools, the action queue, hub counts and the browser extension.",
		input:       object(schema{}), readOnly: true,
		run: func(ctx context.Context, c *call) (any, error) {
			reply, err := c.get(ctx, "/api/state", nil)
			if err != nil {
				return nil, err
			}
			out := pick(reply, "started_at", "headless", "config_persisted", "hub_persisted", "api_host_mode", "pacing", "challenge_cooldown",
				"feeds", "proxy_pools", "notifier_dropped", "total_matches", "extension", "queue_stats", "hub_counts", "default_currency")
			var codes []any
			markets, _ := reply["markets"].([]any)
			for _, m := range markets {
				if market, ok := m.(map[string]any); ok {
					codes = append(codes, market["code"])
				}
			}
			out["supported_markets"] = codes
			return out, nil
		},
	},
	{
		name: "list_matches", title: "List recent matches",
		description: "Listings that watches matched since the monitor started, newest first.",
		input: object(schema{
			"watch":      text("Only this watch"),
			"market":     text("Only this market code"),
			"min_profit": number("Only matches with at least this estimated profit. Needs a resale_price on the watch"),
			"limit":      limitArg(20),
		}),
		readOnly: true,
		run: func(ctx context.Context, c *call) (any, error) {
			q := c.query("watch", "market", "min_profit")
			q.Set("limit", strconv.Itoa(max(c.int("limit", 20), 1)))
			reply, err := c.get(ctx, "/api/matches", q)
			if err != nil {
				return nil, err
			}
			return trim(reply, "matches", 0), nil
		},
	},

	// Watches
	{
		name: "list_watches", title: "List watches",
		description: "Every saved watch with its filters and automation rules.",
		input:       object(schema{}), readOnly: true,
		run: func(ctx context.Context, c *call) (any, error) {
			reply, err := c.get(ctx, "/api/config", nil)
			if err != nil {
				return nil, err
			}
			return pick(reply, "watches"), nil
		},
	},
	{
		name: "save_watch", title: "Save a watch",
		description: "Create a watch, or change the one with the same name. Fields you leave out keep their value; query is replaced as a whole. " +
			"The change applies at once.",
		input: object(merge(watchArgs(), clearArg("query", "seller_id", "brands", "include_any", "include_all", "exclude", "min_price", "max_price",
			"currency", "resale_price", "notifiers", "auto_save_min_profit")), "name"),
		idempotent: true,
		run: func(ctx context.Context, c *call) (any, error) {
			watch := c.fields("clear")
			maps.DeleteFunc(watch, func(_ string, v any) bool { return v == nil })
			for _, name := range c.cleared() {
				watch[name] = nil
			}
			return c.send(ctx, http.MethodPost, "/api/watches", map[string]any{"watch": watch})
		},
	},
	{
		name: "delete_watch", title: "Delete a watch",
		description: "Delete a watch by name. To pause one instead, use save_watch with enabled false.",
		input:       object(schema{"name": text("Watch name")}, "name"),
		destructive: true, idempotent: true,
		run: func(ctx context.Context, c *call) (any, error) {
			return c.send(ctx, http.MethodDelete, "/api/watches/"+url.PathEscape(c.text("name")), nil)
		},
	},
	{
		name: "preview_watch", title: "Preview a watch",
		description: "Run unsaved watch settings once against the newest listings, to see what would match. Saves nothing and sends one request to Vinted.",
		input:       object(watchArgs()), readOnly: true, openWorld: true,
		run: func(ctx context.Context, c *call) (any, error) {
			reply, err := c.send(ctx, http.MethodPost, "/api/watches/preview", map[string]any{"watch": c.args})
			if err != nil {
				return nil, err
			}
			return trim(reply, "items", 0), nil
		},
	},
	{
		name: "import_watch_url", title: "Import a watch from a URL",
		description: "Turn a Vinted search or member profile URL into watch settings. Returns the settings, and saves them as a new watch when save is true.",
		input: object(schema{
			"url":  text("Vinted search URL (/catalog?...) or profile URL (/member/...)"),
			"name": text("Name for the watch"),
			"save": withDefault(boolean("Save it as a new watch"), false),
		}, "url"),
		run: importWatch,
	},

	// Deals
	{
		name: "list_deals", title: "List deals",
		description: "Saved deals with their estimated profit and return.",
		input: object(schema{
			"status": oneOf("Only this status", "watching", "offered", "bought", "passed"),
			"market": text("Only this market code"),
			"limit":  limitArg(defaultListLimit),
		}),
		readOnly: true,
		run: func(ctx context.Context, c *call) (any, error) {
			return c.list(ctx, "/api/hub/deals", "deals", c.query("status", "market"))
		},
	},
	{
		name: "save_deal", title: "Save a deal",
		description: "Save a listing to deals. Saving the same item_id and market again updates the existing deal.",
		input: object(merge(dealArgs(), schema{
			"title":        text("Listing title"),
			"item_id":      integer("Vinted item ID"),
			"market":       marketArg(),
			"url":          text("Listing URL"),
			"brand":        text("Brand"),
			"details":      text("Size and condition"),
			"seller":       text("Seller name"),
			"image_url":    text("Photo URL"),
			"listed_price": number("Item price"),
			"total_price":  number("Price with buyer protection"),
			"currency":     text("Currency code, such as GBP"),
			"watch":        text("Watch that found it"),
		}), "title", "listed_price"),
		idempotent: true,
		run: func(ctx context.Context, c *call) (any, error) {
			return c.send(ctx, http.MethodPost, "/api/hub/deals", c.args)
		},
	},
	{
		name: "update_deal", title: "Update a deal",
		description: "Change a deal's prices, status or notes.",
		input:       object(merge(idArg("Deal"), dealArgs(), clearArg("target_buy_price", "est_resale_price")), "id"),
		idempotent:  true,
		run: func(ctx context.Context, c *call) (any, error) {
			return c.patch(ctx, pathID("/api/hub/deals/", c, ""))
		},
	},
	{
		name: "promote_deal", title: "Move a deal to inventory",
		description: "Record that the user bought a deal: marks it bought and adds it to inventory. This buys nothing on Vinted.",
		input:       object(merge(idArg("Deal"), schema{"buy_price": number("What was paid. Defaults to the deal's own cost")}), "id"),
		run: func(ctx context.Context, c *call) (any, error) {
			return c.send(ctx, http.MethodPost, pathID("/api/hub/deals/", c, "/promote"), c.fields("id"))
		},
	},

	// Inventory and orders
	{
		name: "list_inventory", title: "List inventory",
		description: "Items the user owns, has listed or has sold.",
		input: object(schema{
			"status": oneOf("Only this status", "draft", "active", "sold", "archived", "needs_review"),
			"query":  text("Search titles, brands and SKUs"),
			"limit":  limitArg(defaultListLimit),
		}),
		readOnly: true,
		run: func(ctx context.Context, c *call) (any, error) {
			q := c.query("status")
			if words := c.text("query"); words != "" {
				q.Set("q", words)
			}
			return c.list(ctx, "/api/hub/inventory", "items", q)
		},
	},
	{
		name: "create_inventory", title: "Add an inventory item",
		description: "Add an item to the hub's inventory. This lists nothing on Vinted.",
		input:       object(inventoryArgs(), "title", "price"),
		run: func(ctx context.Context, c *call) (any, error) {
			return c.send(ctx, http.MethodPost, "/api/hub/inventory", c.args)
		},
	},
	{
		name: "update_inventory", title: "Update an inventory item",
		description: "Change an inventory item in the hub. Setting buy_price also recalculates profit on its sales. This changes nothing on Vinted.",
		input:       object(merge(idArg("Inventory item"), inventoryArgs(), clearArg("buy_price")), "id"),
		idempotent:  true,
		run: func(ctx context.Context, c *call) (any, error) {
			return c.patch(ctx, pathID("/api/hub/inventory/", c, ""))
		},
	},
	{
		name: "list_orders", title: "List orders",
		description: "Recorded sales with postage, cost and profit.",
		input: object(schema{
			"status": oneOf("Only this status", "pending_shipment", "shipped", "delivered", "completed", "cancelled"),
			"limit":  limitArg(defaultListLimit),
		}),
		readOnly: true,
		run: func(ctx context.Context, c *call) (any, error) {
			return c.list(ctx, "/api/hub/orders", "orders", c.query("status"))
		},
	},
	{
		name: "create_order", title: "Record a sale",
		description: "Record a sale in the hub. Give inventory_item_id to mark that item sold and use its cost.",
		input: object(schema{
			"item_title":        text("What was sold"),
			"sale_price":        number("Sale price"),
			"inventory_item_id": integer("Inventory item that was sold"),
			"shipping_cost":     number("Postage the user paid"),
			"buy_price_at_sale": number("What the item cost"),
			"currency":          text("Currency code, such as GBP"),
			"market":            text("Market code"),
			"buyer_username":    text("Buyer's Vinted name"),
			"platform_order_id": text("Vinted transaction ID"),
			"status":            oneOf("Order status", "pending_shipment", "shipped", "delivered", "completed", "cancelled"),
			"tracking_number":   text("Tracking number"),
		}, "item_title", "sale_price"),
		run: func(ctx context.Context, c *call) (any, error) {
			return c.send(ctx, http.MethodPost, "/api/hub/orders", c.args)
		},
	},
	{
		name: "get_analytics", title: "Get analytics",
		description: "Revenue, profit, return, stock ageing and results by watch over a period, plus monitor totals.",
		input:       object(schema{"days": withDefault(integer("Days to cover"), 30)}), readOnly: true,
		run: func(ctx context.Context, c *call) (any, error) {
			return c.get(ctx, "/api/hub/analytics", c.query("days"))
		},
	},

	// Connection and mute list
	{
		name: "get_proxies", title: "Get proxy settings",
		description: "Connection mode, saved proxies with passwords hidden, and live health for each market.",
		input:       object(schema{}), readOnly: true,
		run: func(ctx context.Context, c *call) (any, error) {
			cfg, err := c.get(ctx, "/api/config", nil)
			if err != nil {
				return nil, err
			}
			state, err := c.get(ctx, "/api/state", nil)
			if err != nil {
				return nil, err
			}
			return map[string]any{"proxies": cfg["proxies"], "pools": state["proxy_pools"]}, nil
		},
	},
	{
		name: "set_proxy_mode", title: "Switch proxy mode",
		description: "Switch between a direct connection and the saved proxies, live. Saved proxies are kept either way.",
		input:       object(schema{"mode": oneOf("Connection mode", "direct", "proxy")}, "mode"),
		idempotent:  true,
		run: func(ctx context.Context, c *call) (any, error) {
			cfg, err := c.get(ctx, "/api/config", nil)
			if err != nil {
				return nil, err
			}
			current, _ := cfg["proxies"].(map[string]any)
			reply, err := c.send(ctx, http.MethodPut, "/api/proxies", map[string]any{
				"mode": c.text("mode"), "file": current["file"], "keep_urls": true, "keep_market_urls": true,
			})
			if err != nil {
				return nil, err
			}
			return pick(reply, "proxies"), nil
		},
	},
	{
		name: "test_proxy", title: "Test a proxy",
		description: "Fetch one listing through a proxy and report its latency. Without proxy_url it tests the first saved proxy.",
		input: object(schema{
			"proxy_url": text("Proxy to test, as http://user:pass@host:port, socks5://... or host:port:user:pass"),
			"market":    marketArg(),
		}),
		readOnly: true, openWorld: true,
		run: func(ctx context.Context, c *call) (any, error) {
			return c.send(ctx, http.MethodPost, "/api/proxies/test", c.args)
		},
	},
	{
		name: "get_mute", title: "Get the mute list",
		description: "Sellers and keywords hidden from every watch.",
		input:       object(schema{}), readOnly: true,
		run: func(ctx context.Context, c *call) (any, error) {
			reply, err := c.get(ctx, "/api/config", nil)
			if err != nil {
				return nil, err
			}
			return pick(reply, "mute"), nil
		},
	},
	{
		name: "set_mute", title: "Change the mute list",
		description: "Replace the muted sellers, keywords or both. A list you leave out stays as it is, so to add one entry send the current list with it included.",
		input: object(schema{
			"sellers":  listOf("string", "Seller names, replacing the current list"),
			"keywords": listOf("string", "Words, replacing the current list"),
		}),
		destructive: true, idempotent: true,
		run: func(ctx context.Context, c *call) (any, error) {
			if c.args["sellers"] == nil && c.args["keywords"] == nil {
				return nil, errors.New("give sellers, keywords or both")
			}
			cfg, err := c.get(ctx, "/api/config", nil)
			if err != nil {
				return nil, err
			}
			mute, _ := cfg["mute"].(map[string]any)
			if mute == nil {
				mute = map[string]any{}
			}
			for name, list := range c.args {
				if list != nil {
					mute[name] = list
				}
			}
			reply, err := c.send(ctx, http.MethodPut, "/api/mute", mute)
			if err != nil {
				return nil, err
			}
			return pick(reply, "mute"), nil
		},
	},

	// Action queue
	{
		name: "list_queue", title: "List queued actions",
		description: "Vinted actions in the queue. Drafts wait for the user's approval; pending ones run from the user's browser.",
		input: object(schema{
			"status": oneOf("Only this status", "draft", "pending", "completed", "failed"),
			"limit":  limitArg(defaultListLimit),
		}),
		readOnly: true,
		run: func(ctx context.Context, c *call) (any, error) {
			return c.list(ctx, "/api/hub/queue", "items", c.query("status"))
		},
	},
	{
		name: "enqueue_action", title: "Draft a Vinted action",
		description: "Draft an action for the user to approve in the dashboard. Nothing is sent to Vinted, and no tool can approve a draft. " +
			"Payloads: update_price {item_id, price}; send_offer {transaction_id, offer_price}; send_message {conversation_id, message}; " +
			"reply_review {review_id, reply}; accept_offer, reject_offer or generate_label {transaction_id}; delete_listing {item_id}. " +
			"An offer on a new listing has no transaction_id yet: give item_id, title, url and offer_price so the user can send it on Vinted.",
		input: object(schema{
			"action": oneOf("Action to draft", "update_price", "send_offer", "send_message", "reply_review", "accept_offer", "reject_offer",
				"generate_label", "delete_listing"),
			"payload": schema{"type": "object", "description": "Fields for the action"},
		}, "action", "payload"),
		run: func(ctx context.Context, c *call) (any, error) {
			return c.send(ctx, http.MethodPost, "/api/hub/queue", map[string]any{"action": c.text("action"), "payload": c.args["payload"], "draft": true})
		},
	},
}

func (c *call) list(ctx context.Context, path, key string, query url.Values) (any, error) {
	reply, err := c.get(ctx, path, query)
	if err != nil {
		return nil, err
	}
	return trim(reply, key, c.int("limit", defaultListLimit)), nil
}

func importWatch(ctx context.Context, c *call) (any, error) {
	reply, err := c.send(ctx, http.MethodPost, "/api/watches/import-url", map[string]any{"url": c.text("url")})
	if err != nil {
		return nil, err
	}
	watch, _ := reply["watch"].(map[string]any)
	if watch == nil {
		return nil, errors.New("the hub returned no watch for that URL")
	}
	if name := c.text("name"); name != "" {
		watch["name"] = name
	}
	if save, _ := c.args["save"].(bool); !save {
		return map[string]any{"saved": false, "watch": watch}, nil
	}

	// Saving under a name that is taken would change that watch instead of adding one.
	cfg, err := c.get(ctx, "/api/config", nil)
	if err != nil {
		return nil, err
	}
	taken := map[string]bool{}
	existing, _ := cfg["watches"].([]any)
	for _, entry := range existing {
		if w, ok := entry.(map[string]any); ok {
			taken[fmt.Sprint(w["name"])] = true
		}
	}
	base := fmt.Sprint(watch["name"])
	for n := 2; taken[fmt.Sprint(watch["name"])]; n++ {
		watch["name"] = fmt.Sprintf("%s-%d", base, n)
	}
	saved, err := c.send(ctx, http.MethodPost, "/api/watches", map[string]any{"watch": watch})
	if err != nil {
		return nil, err
	}
	return map[string]any{"saved": true, "watch": saved["watch"]}, nil
}

func describeTools() []map[string]any {
	out := make([]map[string]any, len(tools))
	for i, t := range tools {
		out[i] = map[string]any{
			"name":        t.name,
			"title":       t.title,
			"description": t.description,
			"inputSchema": t.input,
			"annotations": map[string]any{
				"title":           t.title,
				"readOnlyHint":    t.readOnly,
				"destructiveHint": t.destructive,
				"idempotentHint":  t.readOnly || t.idempotent,
				"openWorldHint":   t.openWorld,
			},
		}
	}
	return out
}

// callTool runs a tool. Problems that the agent can fix or report come back as a result with
// isError set, as the protocol asks; only unknown tools and malformed requests are errors.
func (s *Server) callTool(ctx context.Context, raw json.RawMessage) (map[string]any, error) {
	var params struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if err := decodeParams(raw, &params); err != nil {
		return nil, err
	}
	index := slices.IndexFunc(tools, func(t tool) bool { return t.name == params.Name })
	if index < 0 {
		return nil, &rpcError{Code: codeInvalidParams, Message: fmt.Sprintf("Unknown tool: %q", params.Name)}
	}
	t := tools[index]
	if params.Arguments == nil {
		params.Arguments = map[string]any{}
	}
	if err := validate(t.input, params.Arguments); err != nil {
		return toolResult(err.Error(), true), nil
	}
	result, err := t.run(ctx, &call{backend: s.backend, args: params.Arguments})
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			err = errors.New("the hub took too long to answer")
		}
		s.logger.Debug("MCP tool failed", "tool", t.name, "error", err)
		return toolResult(err.Error(), true), nil
	}
	data, err := encode(result)
	if err != nil {
		return nil, err
	}
	return toolResult(string(data), false), nil
}

func toolResult(message string, isError bool) map[string]any {
	return map[string]any{
		"content": []map[string]any{{"type": "text", "text": message}},
		"isError": isError,
	}
}

// encode keeps characters such as & readable, since agents read the text as it is.
func encode(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSpace(buf.Bytes()), nil
}
