// Command server runs the Chaos Carnival online server: an HTTP API where games are hosted and listed, and a UDP
// relay that carries game traffic between players so nobody has to open ports on their router.
//
// Configuration is read from the environment; see README.md. "server healthcheck" checks a running server and is
// used by Docker's health check.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/IMT3603-Group-CC/ChaosCarnival-Server/internal/api"
	"github.com/IMT3603-Group-CC/ChaosCarnival-Server/internal/relay"
	"github.com/IMT3603-Group-CC/ChaosCarnival-Server/internal/session"
)

type config struct {
	BindHost         string
	HTTPPort         int
	TunnelPort       int
	GamePorts        []int
	SessionTimeout   time.Duration
	ClientTimeout    time.Duration
	MaxSessionsPerIP int
	TrustProxy       bool
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		os.Exit(healthcheck())
	}

	logger := slog.New(slog.NewTextHandler(os.Stdout, nil))

	cfg, err := loadConfig()
	if err != nil {
		logger.Error("invalid configuration", "err", err)
		os.Exit(2)
	}

	if err := run(cfg, logger); err != nil {
		logger.Error("server stopped", "err", err)
		os.Exit(1)
	}
}

func run(cfg config, logger *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	tunnel, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP(cfg.BindHost), Port: cfg.TunnelPort})
	if err != nil {
		return fmt.Errorf("open tunnel port %d: %w", cfg.TunnelPort, err)
	}
	defer tunnel.Close()

	store := session.NewStore(cfg.GamePorts, cfg.MaxSessionsPerIP, cfg.SessionTimeout)
	r := relay.New(store, tunnel, cfg.BindHost, cfg.ClientTimeout, logger)
	store.OnRemove = func(s session.Session) { r.CloseGame(s.ID) }
	defer r.Close()

	go r.ServeTunnel()

	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if n := store.Sweep(); n > 0 {
					logger.Info("removed sessions whose host went quiet", "count", n)
				}
				r.SweepClients()
			}
		}
	}()

	httpServer := &http.Server{
		Addr:              net.JoinHostPort(cfg.BindHost, strconv.Itoa(cfg.HTTPPort)),
		Handler:           api.New(store, r, cfg.TunnelPort, cfg.TrustProxy, logger).Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	errs := make(chan error, 1)
	go func() { errs <- httpServer.ListenAndServe() }()

	logger.Info("Chaos Carnival server running",
		"http", httpServer.Addr,
		"tunnelPort", cfg.TunnelPort,
		"gamePorts", fmt.Sprintf("%d-%d", cfg.GamePorts[0], cfg.GamePorts[len(cfg.GamePorts)-1]),
	)

	select {
	case err := <-errs:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
		logger.Info("shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		httpServer.Shutdown(shutdownCtx)
	}
	return nil
}

func loadConfig() (config, error) {
	var cfg config
	var err error

	cfg.BindHost = os.Getenv("BIND_HOST")
	if cfg.HTTPPort, err = envInt("HTTP_PORT", 8080); err != nil {
		return cfg, err
	}
	if cfg.TunnelPort, err = envInt("TUNNEL_PORT", 7700); err != nil {
		return cfg, err
	}
	if cfg.GamePorts, err = parsePortRange(envString("GAME_PORTS", "7701-7720")); err != nil {
		return cfg, fmt.Errorf("GAME_PORTS: %w", err)
	}
	for _, port := range cfg.GamePorts {
		if port == cfg.TunnelPort || port == cfg.HTTPPort {
			return cfg, fmt.Errorf("GAME_PORTS must not include TUNNEL_PORT or HTTP_PORT (%d)", port)
		}
	}
	if cfg.SessionTimeout, err = envDuration("SESSION_TIMEOUT", 30*time.Second); err != nil {
		return cfg, err
	}
	if cfg.ClientTimeout, err = envDuration("CLIENT_TIMEOUT", 60*time.Second); err != nil {
		return cfg, err
	}
	if cfg.MaxSessionsPerIP, err = envInt("MAX_SESSIONS_PER_IP", 3); err != nil {
		return cfg, err
	}
	cfg.TrustProxy = envString("TRUST_PROXY", "false") == "true"

	return cfg, nil
}

func parsePortRange(s string) ([]int, error) {
	low, high, isRange := strings.Cut(strings.TrimSpace(s), "-")
	if !isRange {
		high = low
	}

	first, err1 := strconv.Atoi(strings.TrimSpace(low))
	last, err2 := strconv.Atoi(strings.TrimSpace(high))
	if err1 != nil || err2 != nil || first < 1 || last > 65535 || first > last {
		return nil, fmt.Errorf("%q is not a port range like 7701-7720", s)
	}

	ports := make([]int, 0, last-first+1)
	for port := first; port <= last; port++ {
		ports = append(ports, port)
	}
	return ports, nil
}

func envString(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envInt(key string, fallback int) (int, error) {
	v := envString(key, "")
	if v == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("%s: %q is not a number", key, v)
	}
	return n, nil
}

func envDuration(key string, fallback time.Duration) (time.Duration, error) {
	v := envString(key, "")
	if v == "" {
		return fallback, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("%s: %q is not a duration like 30s", key, v)
	}
	return d, nil
}

func healthcheck() int {
	port, err := envInt("HTTP_PORT", 8080)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}

	client := http.Client{Timeout: 3 * time.Second}
	res, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/healthz", port))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, "unhealthy:", res.Status)
		return 1
	}
	return 0
}
