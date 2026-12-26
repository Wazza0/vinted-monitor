package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/Wazza0/vinted-monitor/internal/config"
	"github.com/Wazza0/vinted-monitor/internal/monitor"
	"github.com/Wazza0/vinted-monitor/internal/vinted"
)

const (
	maxRetryAfterWait  = 10 * time.Second
	maxTelegramCaption = 1024
	maxTelegramText    = 4096
)

var botPathSegmentRE = regexp.MustCompile(`/bot[^/?#"'\s]+`)

type sink struct {
	cfg      config.NotifierConfig
	url      string
	photoURL string
	botToken string
	client   *http.Client
}

// Dispatcher delivers match events asynchronously without stalling poll loops.
type Dispatcher struct {
	mu        sync.RWMutex
	sinks     []sink
	byName    map[string]int
	cfgs      []config.NotifierConfig
	out       io.Writer
	outMu     sync.Mutex
	logger    *slog.Logger
	queue     chan monitor.Event
	dropped   atomic.Int64
	closeOnce sync.Once
	wg        sync.WaitGroup
}

// NewDispatcher builds and starts a background delivery worker pool.
func NewDispatcher(cfgs []config.NotifierConfig, out io.Writer, logger *slog.Logger) *Dispatcher {
	if out == nil {
		out = os.Stdout
	}
	if logger == nil {
		logger = slog.Default()
	}
	sinks, byName, cfgCopies := buildSinks(cfgs)
	d := &Dispatcher{
		sinks:  sinks,
		byName: byName,
		cfgs:   cfgCopies,
		out:    out,
		logger: logger,
		queue:  make(chan monitor.Event, config.DefaultQueueSize),
	}
	d.wg.Add(1)
	go d.loop()
	return d
}

func buildSinks(cfgs []config.NotifierConfig) ([]sink, map[string]int, []config.NotifierConfig) {
	sinks := make([]sink, 0, len(cfgs))
	byName := make(map[string]int, len(cfgs))
	cfgCopies := make([]config.NotifierConfig, len(cfgs))
	for i, cfg := range cfgs {
		cp := config.CloneNotifier(cfg)
		cfgCopies[i] = cp
		if !cp.IsEnabled() {
			continue
		}
		byName[cp.Name] = len(sinks)
		sinks = append(sinks, newSink(cp))
	}
	return sinks, byName, cfgCopies
}

func newSink(cfg config.NotifierConfig) sink {
	timeout := cfg.Timeout.Duration
	if timeout <= 0 {
		timeout = config.DefaultRequestTimeout
	}
	cfg.Timeout.Duration = timeout

	endpoint := strings.TrimSpace(cfg.ResolvedURL())
	photoEndpoint := ""
	token := cfg.ResolvedBotToken()

	if cfg.Type == "telegram" {
		if endpoint == "" {
			if token != "" {
				base := strings.TrimRight(strings.TrimSpace(cfg.APIBaseURL), "/")
				if base == "" {
					base = "https://api.telegram.org"
				}
				endpoint = base + "/bot" + token + "/sendMessage"
				photoEndpoint = base + "/bot" + token + "/sendPhoto"
			}
		} else if strings.HasSuffix(endpoint, "/sendMessage") {
			photoEndpoint = strings.TrimSuffix(endpoint, "/sendMessage") + "/sendPhoto"
		}
	}

	return sink{
		cfg:      cfg,
		url:      endpoint,
		photoURL: photoEndpoint,
		botToken: token,
		client: &http.Client{
			Timeout: timeout,
		},
	}
}

// UpdateNotifiers atomically replaces the active notifier sinks without stopping the worker.
func (d *Dispatcher) UpdateNotifiers(cfgs []config.NotifierConfig) {
	sinks, byName, cfgCopies := buildSinks(cfgs)
	d.mu.Lock()
	d.sinks = sinks
	d.byName = byName
	d.cfgs = cfgCopies
	d.mu.Unlock()
}

// Notifiers returns a defensive copy of the current notifier configurations.
func (d *Dispatcher) Notifiers() []config.NotifierConfig {
	d.mu.RLock()
	defer d.mu.RUnlock()
	out := make([]config.NotifierConfig, len(d.cfgs))
	for i, cfg := range d.cfgs {
		out[i] = config.CloneNotifier(cfg)
	}
	return out
}

// TestNotifier synchronously sends a synthetic event to cfg and returns any delivery error.
func (d *Dispatcher) TestNotifier(ctx context.Context, cfg config.NotifierConfig) error {
	if ctx == nil {
		ctx = context.Background()
	}
	s := newSink(cfg)
	ev := monitor.Event{
		Watch:  "test-notifier",
		Market: "uk",
		Domain: "vinted.co.uk",
		Item: vinted.Item{
			ID:             1,
			Title:          "Test Notification — Vinted Monitor",
			URL:            "/items/1-test-notification",
			Price:          vinted.Money{Amount: "10.00", CurrencyCode: "GBP"},
			TotalItemPrice: vinted.Money{Amount: "11.20", CurrencyCode: "GBP"},
			User:           vinted.User{ID: 1, Login: "vinted-monitor"},
			ItemBox:        vinted.ItemBox{FirstLine: "Test Brand", SecondLine: "M · New with tags"},
		},
		ItemURL:    "https://www.vinted.co.uk/items/1-test-notification",
		DetectedAt: time.Now().UTC(),
	}
	return d.sendToSinkContext(ctx, s, ev)
}

// Emit enqueues an event without blocking; drops and counts if the queue is saturated.
func (d *Dispatcher) Emit(ev monitor.Event) {
	select {
	case d.queue <- ev:
	default:
		count := d.dropped.Add(1)
		d.logger.Warn("notifier queue full; dropped event", "watch", ev.Watch, "item_id", ev.Item.ID, "dropped_total", count)
	}
}

// Close flushes queued events and waits for delivery to finish.
func (d *Dispatcher) Close() {
	d.closeOnce.Do(func() {
		close(d.queue)
	})
	d.wg.Wait()
}

// Dropped returns the number of events dropped due to queue saturation.
func (d *Dispatcher) Dropped() int64 {
	return d.dropped.Load()
}

func (d *Dispatcher) loop() {
	defer d.wg.Done()
	for ev := range d.queue {
		d.deliver(ev)
	}
}

func (d *Dispatcher) deliver(ev monitor.Event) {
	targets := d.selectSinks(ev.Notifiers)
	for _, s := range targets {
		d.sendToSink(s, ev)
	}
}

func (d *Dispatcher) selectSinks(names []string) []sink {
	d.mu.RLock()
	defer d.mu.RUnlock()

	if len(names) == 0 {
		return slices.Clone(d.sinks)
	}
	targets := make([]sink, 0, len(names))
	for _, name := range names {
		idx, ok := d.byName[name]
		if !ok {
			continue
		}
		targets = append(targets, d.sinks[idx])
	}
	return targets
}

func (d *Dispatcher) sendToSink(s sink, ev monitor.Event) {
	if err := d.sendToSinkContext(context.Background(), s, ev); err != nil {
		d.logger.Warn("notify failed", "notifier", s.cfg.Name, "type", s.cfg.Type, "item_id", ev.Item.ID, "error", err)
	}
}

func (d *Dispatcher) sendToSinkContext(ctx context.Context, s sink, ev monitor.Event) error {
	switch s.cfg.Type {
	case "stdout":
		return d.writeStdout(s.cfg.Format, ev)
	case "discord":
		return d.postJSON(ctx, s, buildDiscordPayload(ev), retryDiscord)
	case "webhook":
		return d.postJSON(ctx, s, buildWebhookPayload(ev), retryNone)
	case "slack":
		return d.postJSON(ctx, s, buildSlackPayload(ev), retryHeader)
	case "telegram":
		return d.sendTelegram(ctx, s, ev)
	default:
		return fmt.Errorf("unsupported notifier type %q", s.cfg.Type)
	}
}

func (d *Dispatcher) writeStdout(format string, ev monitor.Event) error {
	d.outMu.Lock()
	defer d.outMu.Unlock()

	if format == "json" {
		return json.NewEncoder(d.out).Encode(buildWebhookPayload(ev))
	}

	price := formatMoney(ev.Item.Price.Amount, ev.Item.Price.CurrencyCode)
	meta := joinNonEmpty(" | ", ev.Item.ItemBox.FirstLine, ev.Item.ItemBox.SecondLine)
	line := fmt.Sprintf("[%s] %s | %s | %s", ev.Watch, ev.Item.Title, price, ev.ItemURL)
	if meta != "" {
		line = fmt.Sprintf("[%s] %s | %s | %s | %s", ev.Watch, ev.Item.Title, meta, price, ev.ItemURL)
	}
	_, err := fmt.Fprintln(d.out, line)
	return err
}

type retryMode int

const (
	retryNone retryMode = iota
	retryDiscord
	retryHeader
)

func (d *Dispatcher) postJSON(parentCtx context.Context, s sink, payload any, mode retryMode) error {
	if s.url == "" {
		return fmt.Errorf("notifier %q: empty URL", s.cfg.Name)
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	for attempt := range 2 {
		ctx, cancel := context.WithTimeout(parentCtx, s.cfg.Timeout.Duration)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.url, bytes.NewReader(body))
		if err != nil {
			cancel()
			return err
		}
		req.Header.Set("Content-Type", "application/json")

		resp, err := s.client.Do(req)
		if err != nil {
			cancel()
			return err
		}
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		cancel()

		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return nil
		}
		if resp.StatusCode == http.StatusTooManyRequests && attempt == 0 {
			var wait time.Duration
			switch mode {
			case retryDiscord:
				wait = parseDiscordRetryAfter(respBody)
			case retryHeader:
				wait = parseRetryAfterHeader(resp.Header.Get("Retry-After"))
			}
			if wait > 0 && wait <= maxRetryAfterWait {
				if err := sleepWithContext(parentCtx, wait); err != nil {
					return err
				}
				continue
			}
		}
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	return nil
}

func (d *Dispatcher) sendTelegram(parentCtx context.Context, s sink, ev monitor.Event) error {
	threadID, err := parseTelegramThreadID(s.cfg.ThreadID)
	if err != nil {
		return redactTelegramError(err, s.botToken)
	}
	chatID := strings.TrimSpace(s.cfg.ChatID)
	replyMarkup := buildTelegramReplyMarkup(ev.ItemURL)

	if img := strings.TrimSpace(ev.Item.ImageURL()); img != "" && s.photoURL != "" {
		photoPayload := telegramPhotoPayload{
			ChatID:          chatID,
			MessageThreadID: threadID,
			Photo:           img,
			Caption:         buildTelegramHTML(ev, maxTelegramCaption),
			ParseMode:       "HTML",
			ReplyMarkup:     replyMarkup,
		}
		err := d.postTelegramJSON(parentCtx, s.photoURL, s.botToken, s.cfg.Timeout.Duration, s.client, photoPayload)
		if err == nil {
			return nil
		}
		if parentCtx.Err() != nil {
			return err
		}
	}

	msgPayload := telegramMessagePayload{
		ChatID:             chatID,
		MessageThreadID:    threadID,
		Text:               buildTelegramHTML(ev, maxTelegramText),
		ParseMode:          "HTML",
		ReplyMarkup:        replyMarkup,
		LinkPreviewOptions: telegramLinkPreviewOptions{IsDisabled: false},
	}
	return d.postTelegramJSON(parentCtx, s.url, s.botToken, s.cfg.Timeout.Duration, s.client, msgPayload)
}

func (d *Dispatcher) postTelegramJSON(
	parentCtx context.Context,
	endpoint string,
	botToken string,
	timeout time.Duration,
	client *http.Client,
	payload any,
) error {
	if endpoint == "" {
		return redactTelegramError(errors.New("telegram endpoint or bot_token is empty"), botToken)
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return redactTelegramError(err, botToken)
	}

	for attempt := range 2 {
		ctx, cancel := context.WithTimeout(parentCtx, timeout)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			cancel()
			return redactTelegramError(err, botToken)
		}
		req.Header.Set("Content-Type", "application/json")

		resp, err := client.Do(req)
		if err != nil {
			cancel()
			return redactTelegramError(err, botToken)
		}
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		resp.Body.Close()
		cancel()

		var tgResp struct {
			OK          bool   `json:"ok"`
			ErrorCode   int    `json:"error_code"`
			Description string `json:"description"`
			Parameters  struct {
				RetryAfter int `json:"retry_after"`
			} `json:"parameters"`
		}
		unmarshalErr := json.Unmarshal(respBody, &tgResp)

		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			if unmarshalErr != nil {
				return redactTelegramError(fmt.Errorf("telegram invalid JSON response (HTTP %d): %w", resp.StatusCode, unmarshalErr), botToken)
			}
			if !tgResp.OK {
				desc := strings.TrimSpace(tgResp.Description)
				if desc == "" {
					desc = strings.TrimSpace(string(respBody))
				}
				return redactTelegramError(fmt.Errorf("telegram API error %d: %s", tgResp.ErrorCode, desc), botToken)
			}
			return nil
		}

		if resp.StatusCode == http.StatusTooManyRequests && attempt == 0 {
			var wait time.Duration
			if unmarshalErr == nil && tgResp.Parameters.RetryAfter > 0 {
				wait = time.Duration(tgResp.Parameters.RetryAfter) * time.Second
			}
			if wait <= 0 {
				wait = parseRetryAfterHeader(resp.Header.Get("Retry-After"))
			}
			if wait > 0 && wait <= maxRetryAfterWait {
				if err := sleepWithContext(parentCtx, wait); err != nil {
					return redactTelegramError(err, botToken)
				}
				continue
			}
		}

		detail := strings.TrimSpace(string(respBody))
		if unmarshalErr == nil && strings.TrimSpace(tgResp.Description) != "" {
			detail = tgResp.Description
		}
		return redactTelegramError(fmt.Errorf("HTTP %d: %s", resp.StatusCode, detail), botToken)
	}
	return nil
}

type webhookPayload struct {
	Watch      string `json:"watch"`
	Market     string `json:"market"`
	ItemID     int64  `json:"item_id"`
	Title      string `json:"title"`
	Price      string `json:"price"`
	TotalPrice string `json:"total_price,omitempty"`
	Currency   string `json:"currency"`
	Brand      string `json:"brand,omitempty"`
	Details    string `json:"details,omitempty"`
	Seller     string `json:"seller,omitempty"`
	SellerID   int64  `json:"seller_id,omitempty"`
	Promoted   bool   `json:"promoted"`
	Favourites int    `json:"favourites"`
	Views      int    `json:"views"`
	URL        string `json:"url"`
	ImageURL   string `json:"image_url,omitempty"`
	DetectedAt string `json:"detected_at"`

	ResalePrice *float64 `json:"resale_price,omitempty"`
	EstProfit   *float64 `json:"est_profit,omitempty"`
}

// formatFlip summarizes expected profit for watches with a resale_price, else "".
func formatFlip(ev monitor.Event) string {
	profit, ok := ev.EstimatedProfit()
	if !ok {
		return ""
	}
	cur := ev.Item.Price.CurrencyCode
	return fmt.Sprintf("%s (resale %s, before postage)",
		formatMoney(strconv.FormatFloat(profit, 'f', 2, 64), cur),
		formatMoney(strconv.FormatFloat(*ev.ResalePrice, 'f', 2, 64), cur))
}

func buildWebhookPayload(ev monitor.Event) webhookPayload {
	var estProfit *float64
	if p, ok := ev.EstimatedProfit(); ok {
		estProfit = &p
	}
	return webhookPayload{
		Watch:      ev.Watch,
		Market:     ev.Market,
		ItemID:     ev.Item.ID,
		Title:      ev.Item.Title,
		Price:      ev.Item.Price.Amount,
		TotalPrice: ev.Item.TotalItemPrice.Amount,
		Currency:   ev.Item.Price.CurrencyCode,
		Brand:      ev.Item.ItemBox.FirstLine,
		Details:    ev.Item.ItemBox.SecondLine,
		Seller:     ev.Item.User.Login,
		SellerID:   ev.Item.User.ID,
		Promoted:   ev.Item.Promoted,
		Favourites: ev.Item.FavouriteCount,
		Views:      ev.Item.ViewCount,
		URL:        ev.ItemURL,
		ImageURL:   ev.Item.ImageURL(),
		DetectedAt: ev.DetectedAt.Format(time.RFC3339Nano),

		ResalePrice: ev.ResalePrice,
		EstProfit:   estProfit,
	}
}

type discordField struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Inline bool   `json:"inline"`
}

type discordEmbed struct {
	Title     string         `json:"title"`
	URL       string         `json:"url"`
	Color     int            `json:"color"`
	Fields    []discordField `json:"fields"`
	Thumbnail *struct {
		URL string `json:"url"`
	} `json:"thumbnail,omitempty"`
	Footer struct {
		Text string `json:"text"`
	} `json:"footer"`
	Timestamp string `json:"timestamp"`
}

func buildDiscordPayload(ev monitor.Event) map[string]any {
	price := formatMoney(ev.Item.Price.Amount, ev.Item.Price.CurrencyCode)
	if ev.Item.TotalItemPrice.Amount != "" {
		price = fmt.Sprintf("%s (%s total)", price, formatMoney(ev.Item.TotalItemPrice.Amount, ev.Item.TotalItemPrice.CurrencyCode))
	}

	fields := []discordField{
		{Name: "Price", Value: price, Inline: true},
	}
	if flip := formatFlip(ev); flip != "" {
		fields = append(fields, discordField{Name: "Est. profit", Value: flip, Inline: true})
	}
	if ev.Item.ItemBox.FirstLine != "" {
		fields = append(fields, discordField{Name: "Brand", Value: ev.Item.ItemBox.FirstLine, Inline: true})
	}
	if ev.Item.ItemBox.SecondLine != "" {
		fields = append(fields, discordField{Name: "Details", Value: ev.Item.ItemBox.SecondLine, Inline: true})
	}
	if ev.Item.User.Login != "" {
		fields = append(fields, discordField{Name: "Seller", Value: "@" + ev.Item.User.Login, Inline: true})
	}

	title := ev.Item.Title
	if len(title) > 250 {
		title = title[:247] + "..."
	}
	embed := discordEmbed{
		Title:     title,
		URL:       ev.ItemURL,
		Color:     0x007782,
		Fields:    fields,
		Timestamp: ev.DetectedAt.Format(time.RFC3339),
	}
	if img := ev.Item.ImageURL(); img != "" {
		embed.Thumbnail = &struct {
			URL string `json:"url"`
		}{URL: img}
	}
	embed.Footer.Text = fmt.Sprintf("%s · %s", ev.Watch, ev.Domain)

	return map[string]any{"embeds": []discordEmbed{embed}}
}

func parseDiscordRetryAfter(body []byte) time.Duration {
	var parsed struct {
		RetryAfter float64 `json:"retry_after"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil || parsed.RetryAfter <= 0 {
		return 0
	}
	return time.Duration(parsed.RetryAfter * float64(time.Second))
}

func formatMoney(amount, currency string) string {
	if amount == "" {
		return "n/a"
	}
	if currency == "" {
		return amount
	}
	return amount + " " + currency
}

func joinNonEmpty(sep string, parts ...string) string {
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return strings.Join(out, sep)
}

type telegramInlineButton struct {
	Text string `json:"text"`
	URL  string `json:"url"`
}

type telegramReplyMarkup struct {
	InlineKeyboard [][]telegramInlineButton `json:"inline_keyboard"`
}

type telegramLinkPreviewOptions struct {
	IsDisabled bool `json:"is_disabled"`
}

type telegramMessagePayload struct {
	ChatID             string                     `json:"chat_id"`
	MessageThreadID    int64                      `json:"message_thread_id,omitempty"`
	Text               string                     `json:"text"`
	ParseMode          string                     `json:"parse_mode"`
	ReplyMarkup        *telegramReplyMarkup       `json:"reply_markup,omitempty"`
	LinkPreviewOptions telegramLinkPreviewOptions `json:"link_preview_options"`
}

type telegramPhotoPayload struct {
	ChatID          string               `json:"chat_id"`
	MessageThreadID int64                `json:"message_thread_id,omitempty"`
	Photo           string               `json:"photo"`
	Caption         string               `json:"caption"`
	ParseMode       string               `json:"parse_mode"`
	ReplyMarkup     *telegramReplyMarkup `json:"reply_markup,omitempty"`
}

func parseTelegramThreadID(raw string) (int64, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, nil
	}
	id, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("invalid telegram thread_id %q", raw)
	}
	return id, nil
}

func buildTelegramReplyMarkup(itemURL string) *telegramReplyMarkup {
	trimmed := strings.TrimSpace(itemURL)
	if trimmed == "" {
		return nil
	}
	return &telegramReplyMarkup{
		InlineKeyboard: [][]telegramInlineButton{
			{{Text: "View listing", URL: trimmed}},
		},
	}
}

func buildTelegramHTML(ev monitor.Event, maxRunes int) string {
	priceRaw := formatMoney(ev.Item.Price.Amount, ev.Item.Price.CurrencyCode)
	if ev.Item.TotalItemPrice.Amount != "" {
		priceRaw = fmt.Sprintf("%s (%s total)", priceRaw, formatMoney(ev.Item.TotalItemPrice.Amount, ev.Item.TotalItemPrice.CurrencyCode))
	}

	watchMax := 100
	titleMax := 500
	priceMax := 100
	brandMax := 100
	detailsMax := 300
	sellerMax := 80
	includeLink := strings.TrimSpace(ev.ItemURL) != ""

	render := func() string {
		lines := make([]string, 0, 7)
		if w := html.EscapeString(truncateRunes(strings.TrimSpace(ev.Watch), watchMax)); w != "" {
			lines = append(lines, "<b>"+w+"</b>")
		}
		if t := html.EscapeString(truncateRunes(strings.TrimSpace(ev.Item.Title), titleMax)); t != "" {
			lines = append(lines, "<b>"+t+"</b>")
		}
		if p := html.EscapeString(truncateRunes(priceRaw, priceMax)); p != "" {
			lines = append(lines, "Price: "+p)
		}
		if f := html.EscapeString(formatFlip(ev)); f != "" {
			lines = append(lines, "Est. profit: "+f)
		}
		if brandMax > 0 {
			if b := html.EscapeString(truncateRunes(strings.TrimSpace(ev.Item.ItemBox.FirstLine), brandMax)); b != "" {
				lines = append(lines, "Brand: "+b)
			}
		}
		if detailsMax > 0 {
			if det := html.EscapeString(truncateRunes(strings.TrimSpace(ev.Item.ItemBox.SecondLine), detailsMax)); det != "" {
				lines = append(lines, "Details: "+det)
			}
		}
		if sellerMax > 0 {
			if sel := html.EscapeString(truncateRunes(strings.TrimSpace(ev.Item.User.Login), sellerMax)); sel != "" {
				lines = append(lines, "Seller: @"+sel)
			}
		}
		if includeLink {
			lines = append(lines, `<a href="`+html.EscapeString(strings.TrimSpace(ev.ItemURL))+`">View listing</a>`)
		}
		return strings.Join(lines, "\n")
	}

	msg := render()
	if utf8.RuneCountInString(msg) <= maxRunes {
		return msg
	}

	// Shrink raw field limits before HTML escaping so tags and entities are never split.
	for detailsMax > 0 {
		detailsMax /= 2
		if detailsMax < 12 {
			detailsMax = 0
		}
		msg = render()
		if utf8.RuneCountInString(msg) <= maxRunes {
			return msg
		}
	}
	for titleMax > 24 {
		titleMax = titleMax * 2 / 3
		if titleMax < 24 {
			titleMax = 24
		}
		msg = render()
		if utf8.RuneCountInString(msg) <= maxRunes {
			return msg
		}
	}
	brandMax = 0
	sellerMax = 0
	watchMax = 40
	msg = render()
	if utf8.RuneCountInString(msg) <= maxRunes {
		return msg
	}

	// If an extraordinarily long URL pushes a caption over limit, omit the inline <a> text
	// (the inline reply_markup button still carries the full URL).
	includeLink = false
	msg = render()
	if utf8.RuneCountInString(msg) <= maxRunes {
		return msg
	}

	// Final guaranteed-safe minimal HTML form within maxRunes.
	for titleMax = 80; titleMax >= 8; titleMax /= 2 {
		t := html.EscapeString(truncateRunes(strings.TrimSpace(ev.Item.Title), titleMax))
		p := html.EscapeString(truncateRunes(priceRaw, 40))
		compact := "<b>" + t + "</b>\nPrice: " + p
		if utf8.RuneCountInString(compact) <= maxRunes {
			return compact
		}
	}
	return html.EscapeString(truncateRunes(strings.TrimSpace(ev.Item.Title), maxRunes/6))
}

func buildSlackPayload(ev monitor.Event) map[string]any {
	price := formatMoney(ev.Item.Price.Amount, ev.Item.Price.CurrencyCode)
	if ev.Item.TotalItemPrice.Amount != "" {
		price = fmt.Sprintf("%s (%s total)", price, formatMoney(ev.Item.TotalItemPrice.Amount, ev.Item.TotalItemPrice.CurrencyCode))
	}

	title := truncateRunes(strings.TrimSpace(ev.Item.Title), 250)
	if title == "" {
		title = "Vinted listing"
	}
	itemURL := strings.TrimSpace(ev.ItemURL)

	fallback := fmt.Sprintf("[%s] %s — %s", ev.Watch, title, price)
	if itemURL != "" {
		fallback += " — " + itemURL
	}

	headerText := "*" + escapeSlackMrkdwn(title) + "*"
	if itemURL != "" {
		headerText = fmt.Sprintf("*<%s|%s>*", escapeSlackMrkdwn(itemURL), escapeSlackMrkdwn(title))
	}
	headerBlock := map[string]any{
		"type": "section",
		"text": map[string]any{
			"type": "mrkdwn",
			"text": headerText,
		},
	}
	if img := strings.TrimSpace(ev.Item.ImageURL()); img != "" {
		headerBlock["accessory"] = map[string]any{
			"type":      "image",
			"image_url": img,
			"alt_text":  title,
		}
	}

	fields := []map[string]any{
		{"type": "mrkdwn", "text": "*Price*\n" + escapeSlackMrkdwn(price)},
	}
	if flip := formatFlip(ev); flip != "" {
		fields = append(fields, map[string]any{
			"type": "mrkdwn",
			"text": "*Est. profit*\n" + escapeSlackMrkdwn(flip),
		})
	}
	if brand := strings.TrimSpace(ev.Item.ItemBox.FirstLine); brand != "" {
		fields = append(fields, map[string]any{
			"type": "mrkdwn",
			"text": "*Brand*\n" + escapeSlackMrkdwn(brand),
		})
	}
	if details := strings.TrimSpace(ev.Item.ItemBox.SecondLine); details != "" {
		fields = append(fields, map[string]any{
			"type": "mrkdwn",
			"text": "*Details*\n" + escapeSlackMrkdwn(details),
		})
	}
	if seller := strings.TrimSpace(ev.Item.User.Login); seller != "" {
		fields = append(fields, map[string]any{
			"type": "mrkdwn",
			"text": "*Seller*\n@" + escapeSlackMrkdwn(seller),
		})
	}

	blocks := []any{
		headerBlock,
		map[string]any{
			"type":   "section",
			"fields": fields,
		},
	}
	if itemURL != "" {
		blocks = append(blocks, map[string]any{
			"type": "actions",
			"elements": []map[string]any{
				{
					"type": "button",
					"text": map[string]any{
						"type": "plain_text",
						"text": "View listing",
					},
					"url": itemURL,
				},
			},
		})
	}
	blocks = append(blocks, map[string]any{
		"type": "context",
		"elements": []map[string]any{
			{
				"type": "mrkdwn",
				"text": fmt.Sprintf("%s · %s", escapeSlackMrkdwn(ev.Watch), escapeSlackMrkdwn(ev.Domain)),
			},
		},
	})

	return map[string]any{
		"text":   fallback,
		"blocks": blocks,
	}
}

var slackMrkdwnReplacer = strings.NewReplacer(
	"&", "&amp;",
	"<", "&lt;",
	">", "&gt;",
)

func escapeSlackMrkdwn(s string) string {
	return slackMrkdwnReplacer.Replace(s)
}

func truncateRunes(s string, max int) string {
	if max <= 0 || s == "" {
		return ""
	}
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	runes := []rune(s)
	if max <= 3 {
		return string(runes[:max])
	}
	return string(runes[:max-3]) + "..."
}

func parseRetryAfterHeader(val string) time.Duration {
	trimmed := strings.TrimSpace(val)
	if trimmed == "" {
		return 0
	}
	if secs, err := strconv.ParseFloat(trimmed, 64); err == nil && secs > 0 {
		return time.Duration(secs * float64(time.Second))
	}
	if ts, err := http.ParseTime(trimmed); err == nil {
		if d := time.Until(ts); d > 0 {
			return d
		}
	}
	return 0
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func redactTelegramError(err error, token string) error {
	if err == nil {
		return nil
	}
	msg := botPathSegmentRE.ReplaceAllString(err.Error(), "/bot[REDACTED]")
	if token != "" {
		escaped := url.QueryEscape(token)
		msg = strings.ReplaceAll(msg, "bot"+token, "bot[REDACTED]")
		if escaped != "" && escaped != token {
			msg = strings.ReplaceAll(msg, "bot"+escaped, "bot[REDACTED]")
			msg = strings.ReplaceAll(msg, escaped, "[REDACTED]")
		}
		msg = strings.ReplaceAll(msg, token, "[REDACTED]")
	}
	return errors.New(msg)
}
