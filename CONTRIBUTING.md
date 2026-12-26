# Contributing

Bug reports and focused pull requests are welcome. For anything large, open an issue first so we can agree on the approach.

## Setup

You need Go 1.24 or newer. There is nothing else to install: no Node, no build step, no Go dependencies.

```bash
go run ./cmd/demo    # full dashboard on made-up data, http://127.0.0.1:8085
```

Use the demo for UI work. It never contacts Vinted, and it comes with orders, stock and a steady stream of listings.

## Checks

CI runs these on Linux and Windows:

```bash
gofmt -l .
go vet ./...
go test ./...
go build ./...
```

Tests must not touch the network. Use `httptest` servers, as the existing tests do.

## Layout

| Path | Contents |
| --- | --- |
| `cmd/vinted-monitor` | The program |
| `cmd/demo` | The dashboard on a made-up marketplace |
| `internal/vinted` | Vinted client, markets and response types |
| `internal/monitor` | Feeds, polling and pacing |
| `internal/matcher` | Watch rules, muting and duplicate detection |
| `internal/notify` | Alert channels |
| `internal/hub` | Deals, inventory, orders, analytics and exports |
| `internal/config` | Config file format |
| `internal/webui` | HTTP API, with the dashboard in `assets/` |
| `extension` | Chrome extension |

## Dashboard code

Plain ES modules in `internal/webui/assets`, embedded in the binary. After editing one, restart the program.

- Listing titles, usernames and messages come from strangers. Build elements with `h()` from `ui.js`, and never assign `innerHTML`.
- The content security policy blocks inline scripts and styles as well as anything from another site. `assets_test.go` checks for these, and for IDs and icons that don't exist.
- Use the colour variables at the top of `styles.css`, so both themes work.

## What won't be accepted

- Ways around bot protection, CAPTCHAs or rate limits
- Automated likes, follows, bumps or bulk messages
- Third-party dependencies, unless the benefit is very clear
