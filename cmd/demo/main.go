// Command demo runs the real Vinted Monitor Hub against a synthetic, in-process
// marketplace. It never contacts Vinted and never writes to disk, so it is safe for
// trying the dashboard, developing the UI, and taking screenshots.
//
//	go run ./cmd/demo
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"time"

	"github.com/Wazza0/vinted-monitor/internal/automation"
	"github.com/Wazza0/vinted-monitor/internal/config"
	"github.com/Wazza0/vinted-monitor/internal/hub"
	"github.com/Wazza0/vinted-monitor/internal/monitor"
	"github.com/Wazza0/vinted-monitor/internal/notify"
	"github.com/Wazza0/vinted-monitor/internal/vinted"
	"github.com/Wazza0/vinted-monitor/internal/webui"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8085", "listen address for the demo dashboard")
	every := flag.Duration("every", 4*time.Second, "how often a new synthetic listing appears")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, *addr, *every); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, addr string, every time.Duration) error {
	market := newMarketplace()
	go market.run(ctx, every)

	backend, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	backendSrv := &http.Server{Handler: market, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = backendSrv.Serve(backend) }()
	defer backendSrv.Close()
	backendURL := "http://" + backend.Addr().String()

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	cfg := demoConfig()
	history := webui.NewHistory(cfg.WebUI.HistorySize)
	dispatcher := notify.NewDispatcher(cfg.Notifiers, io.Discard, logger)
	defer dispatcher.Close()

	store, err := hub.NewStore("")
	if err != nil {
		return err
	}
	if err := seedStore(store); err != nil {
		return fmt.Errorf("seed demo data: %w", err)
	}
	rules := automation.New(store, logger)
	defer rules.Close()

	runner, err := monitor.NewRunner(cfg, monitor.NewMultiEmitter(dispatcher, history, rules), logger,
		func(m vinted.Market) (*vinted.Client, error) {
			return vinted.NewClient(vinted.ClientConfig{Market: m, WebBaseURL: backendURL, APIBaseURL: backendURL})
		})
	if err != nil {
		return err
	}
	server, err := webui.NewServer(webui.ServerOptions{
		Config: cfg, Runner: runner, Notifier: dispatcher, History: history, Hub: store, Logger: logger,
	})
	if err != nil {
		return err
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /demo/img/{file}", serveGarment)
	mux.Handle("/", server.Handler())
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	webSrv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := webSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("demo dashboard stopped", "error", err)
		}
	}()
	defer webSrv.Close()

	fmt.Printf("Demo dashboard: http://%s  (synthetic data, Ctrl+C to stop)\n", ln.Addr())
	runner.Run(ctx)
	return nil
}

func demoConfig() *config.Config {
	price := func(v float64) *float64 { return &v }
	off := false
	cfg := &config.Config{
		EmitInitial: true,
		Pacing: config.PacingConfig{
			Interval:    config.Duration{Duration: 2 * time.Second},
			MaxInterval: config.Duration{Duration: 30 * time.Second},
			JitterRatio: 0.1,
		},
		Notifiers: []config.NotifierConfig{
			{Name: "console", Type: "stdout", Format: "text"},
			{Name: "phone", Type: "telegram", BotToken: "demo-token", ChatID: "-1000000000000", Enabled: &off},
			{Name: "team-discord", Type: "discord", URL: "https://discord.example/webhook", Enabled: &off},
		},
		Watches: []config.WatchConfig{
			{Name: "Carhartt jackets", Market: "uk", Brands: []string{"Carhartt"}, IncludeAny: []string{"jacket", "coat"},
				MaxPrice: price(60), ResalePrice: price(72), ExcludePromoted: true},
			{Name: "Nike under £30", Market: "uk", Brands: []string{"Nike"}, MaxPrice: price(30),
				Exclude: []string{"kids"}, ResalePrice: price(34), ExcludePromoted: true},
			{Name: "Arc'teryx shells", Market: "uk", Mode: config.ModeQuery, PerPage: 24, ResalePrice: price(165),
				Query: config.QueryConfig{SearchText: "arcteryx", PriceTo: price(140)}, AutoQueueOffer: true, AutoSaveMinProfit: price(60)},
			{Name: "Levi's FR", Market: "fr", Brands: []string{"Levi's"}, MaxPrice: price(35), ResalePrice: price(48)},
			{Name: "Leather bags", Market: "uk", IncludeAny: []string{"bag"}, MaxPrice: price(80), Enabled: &off},
		},
	}
	cfg.WebUI.HistorySize = 200
	cfg.ApplyDefaults()
	return cfg
}
