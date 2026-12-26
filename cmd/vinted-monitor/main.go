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
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/Wazza0/vinted-monitor/internal/automation"
	"github.com/Wazza0/vinted-monitor/internal/config"
	"github.com/Wazza0/vinted-monitor/internal/hub"
	"github.com/Wazza0/vinted-monitor/internal/mcp"
	"github.com/Wazza0/vinted-monitor/internal/monitor"
	"github.com/Wazza0/vinted-monitor/internal/notify"
	"github.com/Wazza0/vinted-monitor/internal/vinted"
	"github.com/Wazza0/vinted-monitor/internal/webui"
)

// apiTokenEnv names the environment variable that protects the HTTP API.
const apiTokenEnv = "VINTED_MONITOR_API_TOKEN"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr, nil); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func run(
	ctx context.Context,
	args []string,
	stdin io.Reader,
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
		headless        = fs.Bool("headless", false, "serve the HTTP API without the dashboard (implies -web)")
		apiToken        = fs.String("api-token", "", "require this token on the HTTP API (or set "+apiTokenEnv+", which keeps it out of process lists)")
		mcpMode         = fs.Bool("mcp", false, "serve the Model Context Protocol on stdin and stdout for AI agents")
		mcpURL          = fs.String("mcp-url", "", "attach -mcp to a monitor that is already running, such as http://127.0.0.1:8080")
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

	token := strings.TrimSpace(*apiToken)
	if token == "" {
		token = strings.TrimSpace(os.Getenv(apiTokenEnv))
	}
	serveMCP := *mcpMode || strings.TrimSpace(*mcpURL) != ""
	if serveMCP && *once {
		return errors.New("-mcp and -once cannot be used together")
	}
	if strings.TrimSpace(*mcpURL) != "" {
		backend, err := mcp.NewHTTPBackend(*mcpURL, token)
		if err != nil {
			return err
		}
		logger.Info("MCP attached to a running monitor", "url", *mcpURL)
		return mcp.NewServer(mcp.Options{Backend: backend, Version: buildVersion(), Logger: logger}).Serve(ctx, stdin, stdout)
	}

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
	if err := applyWebFlags(cfg, *web || *headless, *webAddr); err != nil {
		return err
	}

	console := stdout
	if serveMCP {
		console = stderr // Stdout carries protocol messages only.
	}
	dispatcher := notify.NewDispatcher(cfg.Notifiers, console, logger)
	defer dispatcher.Close()

	var (
		emitter  monitor.Emitter = dispatcher
		history  *webui.History
		hubStore *hub.Store
	)
	webEnabled := cfg.WebUI.Enabled && !*once
	if webEnabled || serveMCP {
		dataPath := cfg.WebUI.DataPath
		if serveMCP && strings.TrimSpace(*hubData) == "" {
			dataPath = besideConfig(*configPath, dataPath)
		}
		if hubStore, err = hub.NewStore(dataPath); err != nil {
			return err
		}
		engine := automation.New(hubStore, logger)
		defer engine.Close()
		history = webui.NewHistory(cfg.WebUI.HistorySize)
		emitter = monitor.NewMultiEmitter(dispatcher, history, engine)
	} else if slices.ContainsFunc(cfg.Watches, func(w config.WatchConfig) bool { return w.AutoSaveDeal || w.AutoQueueOffer }) {
		logger.Warn("auto_save_deal and auto_queue_offer need the hub; add -web, -headless or -mcp to use them")
	}

	runner, err := monitor.NewRunner(cfg, emitter, logger, factory)
	if err != nil {
		return err
	}

	if *once {
		return runner.RunOnce(ctx)
	}

	var webSrv *webui.Server
	if hubStore != nil {
		webSrv, err = webui.NewServer(webui.ServerOptions{
			Config:     cfg,
			ConfigPath: *configPath,
			Runner:     runner,
			Notifier:   dispatcher,
			History:    history,
			Hub:        hubStore,
			Logger:     logger,
			Headless:   *headless,
			APIToken:   token,
		})
		if err != nil {
			return err
		}
	}

	var httpSrv *http.Server
	if webEnabled {
		ln, err := listenWebUI(cfg.WebUI.Listen, token != "", logger)
		if err != nil {
			if serveMCP {
				return fmt.Errorf("%w (if a monitor is already running there, attach to it with -mcp-url http://%s)", err, cfg.WebUI.Listen)
			}
			return err
		}
		httpSrv = webSrv.NewHTTPServer(cfg.WebUI.Listen)
		go func() {
			if serveErr := httpSrv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
				logger.Error("web UI server exited unexpectedly", "error", serveErr)
			}
		}()
		serving := "web UI listening"
		if *headless {
			serving = "headless API listening"
		}
		logger.Info(serving, "url", "http://"+ln.Addr().String(), "token_required", token != "")
	}

	logger.Info("starting vinted-monitor",
		"watches", len(cfg.Watches),
		"feeds", len(runner.Feeds()),
		"interval", cfg.Pacing.Interval.Duration.String(),
		"emit_initial", cfg.EmitInitial,
		"web_ui", webEnabled && !*headless,
		"mcp", serveMCP,
	)
	var mcpErr error
	if serveMCP {
		mcpErr = runWithMCP(ctx, runner, mcp.NewServer(mcp.Options{
			Backend: mcp.NewHandlerBackend(webSrv.Handler(), token), Version: buildVersion(), Logger: logger,
		}), stdin, stdout)
	} else {
		runner.Run(ctx)
	}

	if httpSrv != nil {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := httpSrv.Shutdown(shutdownCtx); err != nil {
			logger.Warn("web UI shutdown error", "error", err)
		}
	}
	return mcpErr
}

// runWithMCP polls in the background until the MCP client disconnects or ctx ends.
func runWithMCP(ctx context.Context, runner *monitor.Runner, server *mcp.Server, in io.Reader, out io.Writer) error {
	ctx, cancel := context.WithCancel(ctx)
	polling := make(chan struct{})
	go func() {
		defer close(polling)
		runner.Run(ctx)
	}()
	err := server.Serve(ctx, in, out)
	cancel()
	<-polling
	return err
}

// besideConfig resolves a relative path against the config file's folder. AI clients start the
// program from a folder of their own, where the hub's data would be lost.
func besideConfig(configPath, path string) string {
	if path == "" || configPath == "" || filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(filepath.Dir(configPath), path)
}

// buildVersion is the release tag or commit that Go stamped into the binary.
func buildVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok || info.Main.Version == "" || info.Main.Version == "(devel)" {
		return "dev"
	}
	return info.Main.Version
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

func listenWebUI(addr string, authenticated bool, logger *slog.Logger) (net.Listener, error) {
	if host, _, err := net.SplitHostPort(addr); err == nil && !isLoopbackHost(host) && !authenticated {
		logger.Warn("web UI listening on non-loopback address without authentication; set "+apiTokenEnv+" to require a token", "listen", addr)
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
