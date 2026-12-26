# MCP server

Let an AI agent search Vinted, manage watches and track your deals, stock and sales. It is built into `vinted-monitor`, so there is nothing else to install.

- [Two ways to run it](#two-ways-to-run-it)
- [Set up your client](#set-up-your-client)
- [What agents can do](#what-agents-can-do)
- [Tools](#tools)
- [Resources](#resources)
- [Headless mode](#headless-mode)
- [Troubleshooting](#troubleshooting)

## Two ways to run it

**Standalone** starts a monitor that runs for as long as the client is connected.

```bash
vinted-monitor -mcp -config /path/to/config.json
```

**Attached** talks to a monitor that is already running. Use this if you keep the dashboard, the desktop app or a server open.

```bash
vinted-monitor -mcp -mcp-url http://127.0.0.1:8080
```

- Never run two monitors on one hub data file. The last one to save wins, and the other's changes are lost.
- Use full paths, because clients start programs from a folder of their own. A relative `web_ui.data_path` is read from the config file's folder.
- Standalone also serves the dashboard if `web_ui.enabled` is `true` in your config.
- Logs and terminal alerts go to stderr. Stdout carries protocol messages only.

## Set up your client

### Claude Code

```bash
claude mcp add vinted -- /path/to/vinted-monitor -mcp -config /path/to/config.json
```

To share it with a project, put this in `.mcp.json`:

```json
{
  "mcpServers": {
    "vinted": {
      "command": "/path/to/vinted-monitor",
      "args": ["-mcp", "-mcp-url", "http://127.0.0.1:8080"]
    }
  }
}
```

### Claude Desktop

Add the server to `claude_desktop_config.json`, then restart the app.

- **Windows:** `%APPDATA%\Claude\claude_desktop_config.json`
- **macOS:** `~/Library/Application Support/Claude/claude_desktop_config.json`

```json
{
  "mcpServers": {
    "vinted": {
      "command": "C:\\Tools\\vinted-monitor.exe",
      "args": ["-mcp", "-config", "C:\\Tools\\config.json"]
    }
  }
}
```

### Antigravity and other clients

Add a stdio server with the same `command` and `args` as above. Most clients take the same `mcpServers` JSON. Check your client's own docs for where that file lives.

### With a token

If the monitor needs a [token](http-api.md#token), pass it as an environment variable:

```json
"env": { "VINTED_MONITOR_API_TOKEN": "your-token" }
```

## What agents can do

- **Change your hub.** Watches, deals, stock, orders, the mute list and the proxy mode all change at once.
- **Draft actions on Vinted.** Price changes, offers, messages and the rest are saved as drafts. You approve them in **Tools**, and they run from your own browser. No tool can approve a draft.
- **Respect blocks.** Searches share the monitor's connection and cooldowns. While a connection rests, a tool says when to try again and sends nothing.

Agents cannot buy, bump listings or follow members.

## Tools

### Search and status

| Tool | What it does |
| --- | --- |
| `search_vinted` | Live listings, with the lowest, P25, median, average, P75 and highest asking price |
| `lookup_vinted_filters` | Brand, category, size, colour, condition and material names to Vinted IDs |
| `get_status` | Feed health, latency, blocks, proxies, queue and hub counts |
| `list_matches` | Recent matches, by watch, market or least profit |

### Watches

| Tool | What it does |
| --- | --- |
| `list_watches` | Every watch with its filters and rules |
| `save_watch` | Create a watch, or change the one with the same name |
| `delete_watch` | Delete a watch by name |
| `preview_watch` | Test settings on the newest listings without saving |
| `import_watch_url` | Turn a Vinted search or profile address into a watch |

### Deals, stock and sales

| Tool | What it does |
| --- | --- |
| `list_deals` | Saved deals with profit and return |
| `save_deal` | Save a listing, or update it if already saved |
| `update_deal` | Change prices, status or notes |
| `promote_deal` | Move a bought deal into inventory |
| `list_inventory` | Stock, by status or search |
| `create_inventory` | Add an item |
| `update_inventory` | Change an item |
| `list_orders` | Sales with cost and profit |
| `create_order` | Record a sale |
| `get_analytics` | Profit, revenue, stock age and best watches |

### Connection and muting

| Tool | What it does |
| --- | --- |
| `get_proxies` | Mode, saved proxies with passwords hidden, and health |
| `set_proxy_mode` | Switch between `direct` and `proxy`, live |
| `test_proxy` | Fetch one listing through a proxy |
| `get_mute` | Muted sellers and keywords |
| `set_mute` | Replace either list |

### Actions

| Tool | What it does |
| --- | --- |
| `list_queue` | Drafted, waiting and finished actions |
| `enqueue_action` | Draft an action for you to approve |

## Resources

| URI | Contents |
| --- | --- |
| `vinted://status` | Feed health, proxy pools, queue and hub counts |
| `vinted://watches` | Saved watches with their filters and automation rules |
| `vinted://matches` | The 50 newest matches |
| `vinted://deals` | Saved deals with estimated profit |
| `vinted://reference` | Condition and colour IDs, and the hub's saved categories |

## Headless mode

Run the monitor and its [HTTP API](http-api.md) without the dashboard, then attach agents to it.

```bash
VINTED_MONITOR_API_TOKEN=change-me vinted-monitor -headless -config config.json
```

- `/` returns a small JSON status, and `/assets` returns `404`.
- `GET /api/health` needs no token, so Docker and systemd can check it.
- In a container, add `-web-addr 0.0.0.0:8080` and always set a token.

A systemd unit:

```ini
[Service]
WorkingDirectory=/opt/vinted-monitor
Environment=VINTED_MONITOR_API_TOKEN=change-me
ExecStart=/opt/vinted-monitor/vinted-monitor -headless -config config.json
Restart=on-failure

[Install]
WantedBy=multi-user.target
```

Without the dashboard, approve a draft with `PATCH /api/hub/queue/{id}` and `{"status": "pending"}`.

## Troubleshooting

| Message | Fix |
| --- | --- |
| `bind web UI on ...` | A monitor is already running there. Attach to it with `-mcp-url`. |
| `no hub is running at ...` | Start the monitor with `-web` or `-headless`, or check the address. |
| `the hub refused the API token` | Give the client the same `VINTED_MONITOR_API_TOKEN` as the monitor. |
| `paused after ...` | Vinted blocked the connection. Wait for the time shown. |

Supported protocol versions: `2026-07-28`, `2025-11-25`, `2025-06-18`, `2025-03-26` and `2024-11-05`.
