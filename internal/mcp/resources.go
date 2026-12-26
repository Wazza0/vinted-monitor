package mcp

import (
	"context"
	"encoding/json"
	"slices"
)

// resource is a read-only snapshot that a client can attach to a conversation.
type resource struct {
	uri, name, title, description string
	read                          func(context.Context, *call) (any, error)
}

// fromTool reads a resource through the tool that already produces it.
func fromTool(name string, args map[string]any) func(context.Context, *call) (any, error) {
	return func(ctx context.Context, c *call) (any, error) {
		index := slices.IndexFunc(tools, func(t tool) bool { return t.name == name })
		return tools[index].run(ctx, &call{backend: c.backend, args: args})
	}
}

var resources = []resource{
	{"vinted://status", "status", "Monitor status", "Feed health, proxy pools, queue and hub counts", fromTool("get_status", nil)},
	{"vinted://watches", "watches", "Watches", "Saved watches with their filters and automation rules", fromTool("list_watches", nil)},
	{"vinted://matches", "matches", "Recent matches", "The 50 newest matches", fromTool("list_matches", map[string]any{"limit": json.Number("50")})},
	{"vinted://deals", "deals", "Deals", "Saved deals with estimated profit", fromTool("list_deals", nil)},
	{"vinted://reference", "reference", "Reference IDs", "Condition and colour IDs, and the hub's saved categories",
		func(ctx context.Context, c *call) (any, error) {
			reply, err := c.get(ctx, "/api/reference", nil)
			if err != nil {
				return nil, err
			}
			return pick(reply, "conditions", "colors", "categories"), nil
		}},
}

func describeResources() []map[string]any {
	out := make([]map[string]any, len(resources))
	for i, r := range resources {
		out[i] = map[string]any{
			"uri": r.uri, "name": r.name, "title": r.title, "description": r.description, "mimeType": "application/json",
		}
	}
	return out
}

func (s *Server) readResource(ctx context.Context, raw json.RawMessage) (map[string]any, error) {
	var params struct {
		URI string `json:"uri"`
	}
	if err := decodeParams(raw, &params); err != nil {
		return nil, err
	}
	index := slices.IndexFunc(resources, func(r resource) bool { return r.uri == params.URI })
	if index < 0 {
		return nil, &rpcError{Code: codeInvalidParams, Message: "Resource not found", Data: map[string]any{"uri": params.URI}}
	}
	result, err := resources[index].read(ctx, &call{backend: s.backend})
	if err != nil {
		return nil, err
	}
	data, err := encode(result)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"contents": []map[string]any{{"uri": params.URI, "mimeType": "application/json", "text": string(data)}},
	}, nil
}
