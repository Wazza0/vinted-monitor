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
	"strings"
	"syscall"
	"time"

	"github.com/Wazza0/vinted-monitor/internal/config"
	"github.com/Wazza0/vinted-monitor/internal/hub"
	"github.com/Wazza0/vinted-monitor/internal/monitor"
	"github.com/Wazza0/vinted-monitor/internal/notify"
	"github.com/Wazza0/vinted-monitor/internal/vinted"
	"github.com/Wazza0/vinted-monitor/internal/webui"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr, nil); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func run(
	ctx context.Context,
	args []string,
	stdout io.Writer,
	stderr io.Writer,
	factory monitor.ClientFactory,
) error {
	fs := flag.NewFlagSet("vinted-monitor", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var (
		configPath      = fs.String("config", "", "path to JSON config file")
		market          = fs.String("market", "uk", "market code for flag-only mode (e.g. uk, fr, de, us)")
		apiHost         = fs.String("api-host", "", "catalogue API host mode: edge (api.edge.vinted.com) or market (api.<domain>)")
		proxyMode       = fs.String("proxy-mode", "", "connection mode: direct (non-proxy) or proxy")
		proxyCSV        = fs.String("proxy", "", "comma-separated HTTP/HTTPS/SOCKS5 proxy URLs (supports host:port:user:pass)")
		proxyFile       = fs.String("proxy-file", "", "path to newline-separated proxy list file")
		perPage         = fs.Int("per-page", config.DefaultPerPage, "items per request (max 96)")
		interval        = fs.Duration("interval", config.DefaultInterval, "target poll interval per feed")
		maxCatchupPages = fs.Int("max-catchup-pages", -1, "extra aligned pages via pagination.time when page 1 saturates (0-5; -1 keeps default)")
		cacheBust       = fs.Bool("cache-bust", true, "rotate non-exclusive sub-unit price bound to bypass Vinted's ~120s query cache")
		format          = fs.String("format", "text", "stdout format for flag-only mode (text or json)")
		keywords        = fs.String("keywords", "", "comma-separated include_any keywords for flag-only mode")
		brands          = fs.String("brands", "", "comma-separated brand names for flag-only mode")
		maxPrice        = fs.Float64("max-price", -1, "optional max price filter for flag-only mode")
		emitInitial     = fs.Bool("emit-initial", false, "emit items found on the first poll instead of seeding")
		once            = fs.Bool("once", false, "run a single poll cycle and exit")
		web             = fs.Bool("web", false, "enable the local web UI server")
		webAddr         = fs.String("web-addr", "", "listen address for local web UI (implies -web)")
		hubData         = fs.String("hub-data", "", "path to JSON file for persisting Hub data (watchlist, inventory, orders, queue)")
		debug           = fs.Bool("debug", false, "enable debug logs")
		listMarkets     = fs.Bool("list-markets", false, "print supported market codes and exit")
	)
	if err := fs.Parse(args); err != nil {
		return err
	}

	if *listMarkets {
		for _, code := range vinted.SupportedMarketCodes() {
			m, _ := vinted.LookupMarket(code)
			fmt.Fprintf(stdout, "%-4s %-15s %s\n", m.Code, m.Domain, m.APIHost)
		}
		return nil
	}

	level := slog.LevelInfo
	if *debug {
		level = slog.LevelDebug
	}
	logger := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: level}))

	cfg, err := loadConfig(*configPath, *market, *perPage, *interval, *format, *keywords, *brands, *maxPrice)
	if err != nil {
		return err
	}
	if *emitInitial {
		cfg.EmitInitial = true
	}
	if trimmed := strings.TrimSpace(*apiHost); trimmed != "" {
		cfg.APIHostMode = strings.ToLower(trimmed)
	}
	if list := splitCSV(*proxyCSV); len(list) > 0 {
		cfg.Proxies.URLs = append(cfg.Proxies.URLs, list...)
		if strings.TrimSpace(*proxyMode) == "" {
			cfg.Proxies.Mode = config.ProxyModeProxy
		}
	}
	if trimmed := strings.TrimSpace(*proxyFile); trimmed != "" {
		cfg.Proxies.File = trimmed
		if strings.TrimSpace(*proxyMode) == "" {
			cfg.Proxies.Mode = config.ProxyModeProxy
		}
	}
	if trimmed := strings.TrimSpace(*proxyMode); trimmed != "" {
		cfg.Proxies.Mode = strings.ToLower(trimmed)
	}
	cfg.Proxies = cfg.Proxies.Normalize()
	if *maxCatchupPages >= 0 {
		v := *maxCatchupPages
		cfg.Pacing.MaxCatchupPages = &v
	}
	cacheBustExplicit := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "cache-bust" {
			cacheBustExplicit = true
		}
	})
	if cacheBustExplicit {
		v := *cacheBust
		cfg.Pacing.CacheBust = &v
	}
	if trimmed := strings.TrimSpace(*hubData); trimmed != "" {
		cfg.WebUI.DataPath = trimmed
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	if err := applyWebFlags(cfg, *web, *webAddr); err != nil {
		return err
	}

	dispatcher := notify.NewDispatcher(cfg.Notifiers, stdout, logger)
	defer dispatcher.Close()

	var (
		emitter monitor.Emitter = dispatcher
		history *webui.History
	)
	webEnabled := cfg.WebUI.Enabled && !*once
	if webEnabled {
		history = webui.NewHistory(cfg.WebUI.HistorySize)
		emitter = monitor.NewMultiEmitter(dispatcher, history)
	}

	runner, err := monitor.NewRunner(cfg, emitter, logger, factory)
	if err != nil {
		return err
	}

	if *once {
		return runner.RunOnce(ctx)
	}

	var httpSrv *http.Server
	if webEnabled {
		hubStore, err := hub.NewStore(cfg.WebUI.DataPath)
		if err != nil {
			return err
		}
		ln, err := listenWebUI(cfg.WebUI.Listen, logger)
		if err != nil {
			return err
		}
		webSrv, err := webui.NewServer(webui.ServerOptions{
			Config:     cfg,
			ConfigPath: *configPath,
			Runner:     runner,
			Notifier:   dispatcher,
			History:    history,
			Hub:        hubStore,
			Logger:     logger,
		})
		if err != nil {
			_ = ln.Close()
			return err
		}
		httpSrv = webSrv.NewHTTPServer(cfg.WebUI.Listen)
		go func() {
			if serveErr := httpSrv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
				logger.Error("web UI server exited unexpectedly", "error", serveErr)
			}
		}()
		logger.Info("web UI listening", "url", "http://"+ln.Addr().String())
	}

	logger.Info("starting vinted-monitor",
		"watches", len(cfg.Watches),
		"feeds", len(runner.Feeds()),
		"interval", cfg.Pacing.Interval.Duration.String(),
		"emit_initial", cfg.EmitInitial,
		"web_ui", webEnabled,
	)
	runner.Run(ctx)

	if httpSrv != nil {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := httpSrv.Shutdown(shutdownCtx); err != nil {
			logger.Warn("web UI shutdown error", "error", err)
		}
	}
	return nil
}

func applyWebFlags(cfg *config.Config, web bool, webAddr string) error {
	if web {
		cfg.WebUI.Enabled = true
	}
	if trimmed := strings.TrimSpace(webAddr); trimmed != "" {
		cfg.WebUI.Listen = trimmed
		cfg.WebUI.Enabled = true
	}
	return cfg.Validate()
}

func listenWebUI(addr string, logger *slog.Logger) (net.Listener, error) {
	if host, _, err := net.SplitHostPort(addr); err == nil && !isLoopbackHost(host) {
		logger.Warn("web UI listening on non-loopback address without authentication", "listen", addr)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("bind web UI on %q: %w", addr, err)
	}
	return ln, nil
}

func isLoopbackHost(host string) bool {
	trimmed := strings.TrimSpace(host)
	if trimmed == "" {
		return false
	}
	if strings.EqualFold(trimmed, "localhost") {
		return true
	}
	ip := net.ParseIP(trimmed)
	return ip != nil && ip.IsLoopback()
}

func loadConfig(
	path string,
	market string,
	perPage int,
	interval time.Duration,
	format string,
	keywords string,
	brands string,
	maxPrice float64,
) (*config.Config, error) {
	if path != "" {
		return config.Load(path)
	}

	w := config.WatchConfig{
		Name:       market + "-feed",
		Market:     market,
		Mode:       config.ModeBroad,
		PerPage:    perPage,
		IncludeAny: splitCSV(keywords),
		Brands:     splitCSV(brands),
	}
	if maxPrice >= 0 {
		v := maxPrice
		w.MaxPrice = &v
	}

	cfg := &config.Config{
		Pacing: config.PacingConfig{
			Interval: config.Duration{Duration: interval},
		},
		Notifiers: []config.NotifierConfig{
			{Name: "console", Type: "stdout", Format: format},
		},
		Watches: []config.WatchConfig{w},
	}
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func splitCSV(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}
