package config

import (
	"encoding/json"
	"net/url"
	"reflect"
	"testing"
)

func TestFeedKeySharesBroadAndDeduplicatesQuery(t *testing.T) {
	w1 := WatchConfig{Name: "a", Market: "uk", Mode: ModeBroad, PerPage: 96, Brands: []string{"Nike"}}
	w2 := WatchConfig{Name: "b", Market: "uk", Mode: ModeBroad, PerPage: 96, IncludeAny: []string{"jacket"}}
	if w1.FeedKey() != w2.FeedKey() {
		t.Fatalf("expected broad watches to share feed key, got %q vs %q", w1.FeedKey(), w2.FeedKey())
	}

	q1 := WatchConfig{
		Name:    "q1",
		Market:  "uk",
		Mode:    ModeQuery,
		PerPage: 24,
		Query:   QueryConfig{SearchText: "nike", AttributeIDs: map[string][]int{"brand": {53, 12}}},
	}
	q2 := WatchConfig{
		Name:    "q2",
		Market:  "uk",
		Mode:    ModeQuery,
		PerPage: 24,
		Query:   QueryConfig{SearchText: "nike", AttributeIDs: map[string][]int{"brand": {12, 53}}},
	}
	if q1.FeedKey() != q2.FeedKey() {
		t.Fatalf("expected canonical attribute IDs to match, got %q vs %q", q1.FeedKey(), q2.FeedKey())
	}

	parsed, err := url.ParseQuery(q1.EncodeQuery())
	if err != nil {
		t.Fatalf("parse query: %v", err)
	}
	if got := parsed.Get("attribute_ids[brand]"); got != "12,53" {
		t.Fatalf("expected attribute_ids[brand]=12,53, got %q", got)
	}
}

func TestDefaultsAndValidation(t *testing.T) {
	cfg := Config{
		Watches: []WatchConfig{{Name: "w1", Market: " UK ", PerPage: 250}},
	}
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("unexpected validation error: %v", err)
	}
	if cfg.Watches[0].Market != "uk" || cfg.Watches[0].PerPage != MaxPerPage || cfg.Watches[0].Mode != ModeBroad {
		t.Fatalf("unexpected normalized watch: %+v", cfg.Watches[0])
	}
	if len(cfg.Notifiers) != 1 || cfg.Notifiers[0].Type != "stdout" {
		t.Fatalf("expected default stdout notifier, got %+v", cfg.Notifiers)
	}
}

func TestValidationRejectsBadConfig(t *testing.T) {
	t.Setenv("TEST_EMPTY_WEBHOOK", "")
	bad := Config{
		Notifiers: []NotifierConfig{{Name: "d", Type: "discord", URLEnv: "TEST_EMPTY_WEBHOOK"}},
		Watches:   []WatchConfig{{Name: "w", Market: "uk"}},
	}
	bad.ApplyDefaults()
	if err := bad.Validate(); err == nil {
		t.Fatal("expected error for empty webhook url_env")
	}

	unknownNotifier := Config{
		Watches: []WatchConfig{{Name: "w", Market: "uk", Notifiers: []string{"missing"}}},
	}
	unknownNotifier.ApplyDefaults()
	if err := unknownNotifier.Validate(); err == nil {
		t.Fatal("expected error for unknown notifier")
	}
}

func TestTelegramSlackPacingAndWebUIConfig(t *testing.T) {
	t.Setenv("TG_TOKEN_ENV", "123456:ABC-DEF")
	t.Setenv("SLACK_URL_ENV", "https://hooks.slack.com/services/T/B/X")

	raw := `{
		"pacing": {
			"adaptive_per_page": true,
			"min_per_page": 200
		},
		"web_ui": {
			"enabled": true
		},
		"notifiers": [
			{
				"name": "tg",
				"type": "telegram",
				"bot_token_env": "TG_TOKEN_ENV",
				"chat_id": "-100123456",
				"thread_id": "42",
				"api_base_url": "https://tg.example.test"
			},
			{
				"name": "sl",
				"type": "slack",
				"url_env": "SLACK_URL_ENV"
			}
		],
		"watches": [
			{"name": "w1", "market": "uk"}
		]
	}`

	var cfg Config
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}

	if !cfg.Pacing.AdaptivePerPage || cfg.Pacing.MinPerPage != MaxPerPage {
		t.Fatalf("unexpected pacing defaults/clamping: %+v", cfg.Pacing)
	}
	if !cfg.WebUI.Enabled || cfg.WebUI.Listen != DefaultWebUIListen || cfg.WebUI.HistorySize != DefaultWebUIHistorySize {
		t.Fatalf("unexpected web_ui defaults: %+v", cfg.WebUI)
	}
	if got := cfg.Notifiers[0].ResolvedBotToken(); got != "123456:ABC-DEF" {
		t.Fatalf("unexpected resolved bot token: %q", got)
	}
	if got := cfg.Notifiers[1].ResolvedURL(); got != "https://hooks.slack.com/services/T/B/X" {
		t.Fatalf("unexpected resolved slack url: %q", got)
	}

	// Direct token overrides env token.
	direct := NotifierConfig{Name: "tg", Type: "telegram", BotToken: "direct", BotTokenEnv: "TG_TOKEN_ENV", ChatID: "1"}
	if direct.ResolvedBotToken() != "direct" {
		t.Fatalf("expected direct bot token to win, got %q", direct.ResolvedBotToken())
	}
}

func TestTelegramSlackPacingWebUIValidationErrors(t *testing.T) {
	cases := []struct {
		name string
		cfg  Config
	}{
		{
			name: "telegram missing chat_id",
			cfg: Config{
				Notifiers: []NotifierConfig{{Name: "tg", Type: "telegram", BotToken: "tok"}},
				Watches:   []WatchConfig{{Name: "w", Market: "uk"}},
			},
		},
		{
			name: "telegram missing token and url",
			cfg: Config{
				Notifiers: []NotifierConfig{{Name: "tg", Type: "telegram", ChatID: "123"}},
				Watches:   []WatchConfig{{Name: "w", Market: "uk"}},
			},
		},
		{
			name: "telegram non-integer thread_id",
			cfg: Config{
				Notifiers: []NotifierConfig{{Name: "tg", Type: "telegram", BotToken: "tok", ChatID: "123", ThreadID: "abc"}},
				Watches:   []WatchConfig{{Name: "w", Market: "uk"}},
			},
		},
		{
			name: "telegram non-positive thread_id",
			cfg: Config{
				Notifiers: []NotifierConfig{{Name: "tg", Type: "telegram", BotToken: "tok", ChatID: "123", ThreadID: "0"}},
				Watches:   []WatchConfig{{Name: "w", Market: "uk"}},
			},
		},
		{
			name: "slack missing url",
			cfg: Config{
				Notifiers: []NotifierConfig{{Name: "sl", Type: "slack"}},
				Watches:   []WatchConfig{{Name: "w", Market: "uk"}},
			},
		},
		{
			name: "web_ui invalid listen",
			cfg: Config{
				WebUI:   WebUIConfig{Enabled: true, Listen: "not-a-host-port", HistorySize: 10},
				Watches: []WatchConfig{{Name: "w", Market: "uk"}},
			},
		},
		{
			name: "pacing min_per_page too large",
			cfg: Config{
				Pacing:  PacingConfig{MinPerPage: MaxPerPage + 1},
				Watches: []WatchConfig{{Name: "w", Market: "uk"}},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name != "pacing min_per_page too large" {
				tc.cfg.ApplyDefaults()
			}
			if err := tc.cfg.Validate(); err == nil {
				t.Fatalf("expected validation error for %s", tc.name)
			}
		})
	}
}

func TestEnabledFlagsAndClone(t *testing.T) {
	disabled := false
	enabled := true
	minP := 10.0
	maxP := 50.0
	cfg := Config{
		Notifiers: []NotifierConfig{
			{Name: "n1", Type: "stdout", Format: "text", Enabled: &disabled},
			{Name: "n2", Type: "stdout", Format: "json"},
		},
		Watches: []WatchConfig{
			{
				Name:       "w1",
				Market:     "uk",
				Enabled:    &disabled,
				IncludeAll: []string{"nike"},
				MinPrice:   &minP,
				MaxPrice:   &maxP,
				Query: QueryConfig{
					PriceFrom:    &minP,
					AttributeIDs: map[string][]int{"brand": {53}},
				},
			},
		},
	}
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("disabled entries should still pass Validate: %v", err)
	}
	if cfg.Notifiers[0].IsEnabled() || !cfg.Notifiers[1].IsEnabled() {
		t.Fatalf("unexpected notifier IsEnabled states")
	}
	if cfg.Watches[0].IsEnabled() {
		t.Fatalf("expected watch IsEnabled=false")
	}

	cloned := cfg.Clone()
	*cloned.Notifiers[0].Enabled = enabled
	*cloned.Watches[0].Enabled = enabled
	cloned.Watches[0].IncludeAll[0] = "adidas"
	*cloned.Watches[0].MinPrice = 99
	cloned.Watches[0].Query.AttributeIDs["brand"][0] = 1

	if cfg.Notifiers[0].IsEnabled() || cfg.Watches[0].IsEnabled() {
		t.Fatalf("Clone aliased Enabled pointers")
	}
	if cfg.Watches[0].IncludeAll[0] != "nike" || *cfg.Watches[0].MinPrice != 10.0 || cfg.Watches[0].Query.AttributeIDs["brand"][0] != 53 {
		t.Fatalf("Clone aliased slices/maps/pointers")
	}
}

func TestParseCatalogURL(t *testing.T) {
	w, err := ParseCatalogURL("https://www.vinted.co.uk/catalog/1904-men/76-jackets?search_text=Nike%20ACG&price_from=15&price_to=120.5&currency=gbp&brand_ids[]=53&brand_ids[]=12&size_ids=206,207&status_ids[]=6&color_ids[]=1&material_ids[]=44&attribute_ids[patterns]=8&time=1700000&order=newest_first&price_from=&brand_ids[]=")
	if err != nil {
		t.Fatalf("ParseCatalogURL error: %v", err)
	}
	if w.Market != "uk" || w.Mode != ModeQuery || w.PerPage != DefaultPerPage || !w.IsEnabled() {
		t.Fatalf("unexpected watch header: %+v", w)
	}
	if w.Query.SearchText != "Nike ACG" || w.Query.Currency != "GBP" {
		t.Fatalf("unexpected query text/currency: %+v", w.Query)
	}
	if w.Query.PriceFrom == nil || *w.Query.PriceFrom != 15 || w.Query.PriceTo == nil || *w.Query.PriceTo != 120.5 {
		t.Fatalf("unexpected query prices: %+v", w.Query)
	}
	wantAttrs := map[string][]int{
		"brand":    {12, 53},
		"catalog":  {76},
		"size":     {206, 207},
		"status":   {6},
		"color":    {1},
		"material": {44},
		"patterns": {8},
	}
	if !reflect.DeepEqual(w.Query.AttributeIDs, wantAttrs) {
		t.Fatalf("attribute_ids mismatch:\ngot:  %+v\nwant: %+v", w.Query.AttributeIDs, wantAttrs)
	}

	// US and AU domains and root query URL.
	usWatch, err := ParseCatalogURL("https://vinted.com/?search_text=carhartt")
	if err != nil || usWatch.Market != "us" || usWatch.Mode != ModeQuery {
		t.Fatalf("unexpected US parse: %+v, err=%v", usWatch, err)
	}
	auWatch, err := ParseCatalogURL("https://www.vinted.com.au/catalog?order=newest_first")
	if err != nil || auWatch.Market != "au" || auWatch.Mode != ModeBroad {
		t.Fatalf("unexpected AU broad fallback: %+v, err=%v", auWatch, err)
	}

	badURLs := []string{
		"",
		"ftp://www.vinted.co.uk/catalog",
		"https://uk/catalog?search_text=nike",
		"https://www.example.com/catalog?search_text=nike",
		"https://www.vinted.co.uk/items/123-shirt",
		"https://www.vinted.co.uk/catalog?price_from=nope",
		"https://www.vinted.co.uk/catalog?price_from=50&price_to=10",
		"https://www.vinted.co.uk/catalog?brand_ids[]=abc",
	}
	for _, raw := range badURLs {
		if _, err := ParseCatalogURL(raw); err == nil {
			t.Fatalf("expected ParseCatalogURL(%q) to fail", raw)
		}
	}
}

func TestAPIHostModeAndMaxCatchupPagesConfig(t *testing.T) {
	cfg := Config{
		Watches: []WatchConfig{{Name: "w1", Market: "uk"}},
	}
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("default validate: %v", err)
	}
	if cfg.APIHostMode != APIHostModeEdge {
		t.Fatalf("expected default api_host_mode=%q, got %q", APIHostModeEdge, cfg.APIHostMode)
	}
	if cfg.Pacing.EffectiveMaxCatchupPages() != DefaultMaxCatchupPages {
		t.Fatalf("expected default max_catchup_pages=%d, got %d", DefaultMaxCatchupPages, cfg.Pacing.EffectiveMaxCatchupPages())
	}
	if !cfg.Pacing.EffectiveCacheBust() {
		t.Fatalf("expected default cache_bust=true")
	}

	// Explicit 0 disables catch-up and false disables cache_bust, surviving ApplyDefaults + Clone.
	zero := 0
	noBust := false
	cfg.APIHostMode = "MARKET"
	cfg.Pacing.MaxCatchupPages = &zero
	cfg.Pacing.CacheBust = &noBust
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("market/zero validate: %v", err)
	}
	if cfg.APIHostMode != APIHostModeMarket || cfg.Pacing.EffectiveMaxCatchupPages() != 0 || cfg.Pacing.EffectiveCacheBust() {
		t.Fatalf("unexpected normalized host/catchup/cache_bust: host=%q catchup=%d bust=%v", cfg.APIHostMode, cfg.Pacing.EffectiveMaxCatchupPages(), cfg.Pacing.EffectiveCacheBust())
	}
	cloned := cfg.Clone()
	*cloned.Pacing.MaxCatchupPages = 3
	*cloned.Pacing.CacheBust = true
	if cfg.Pacing.EffectiveMaxCatchupPages() != 0 || cfg.Pacing.EffectiveCacheBust() {
		t.Fatalf("Clone aliased MaxCatchupPages or CacheBust")
	}

	// Invalid api_host_mode and out-of-range max_catchup_pages fail validation.
	badHost := cfg.Clone()
	badHost.APIHostMode = "invalid"
	if err := badHost.Validate(); err == nil {
		t.Fatal("expected error for invalid api_host_mode")
	}
	tooMany := MaxCatchupPagesLimit + 1
	badCatchup := cfg.Clone()
	badCatchup.Pacing.MaxCatchupPages = &tooMany
	if err := badCatchup.Validate(); err == nil {
		t.Fatal("expected error for out-of-range max_catchup_pages")
	}
}
