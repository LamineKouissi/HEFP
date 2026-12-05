package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/LamineKouissi/HEFP/adapters"
	"github.com/LamineKouissi/HEFP/filters"
	"github.com/LamineKouissi/HEFP/filters/connectors"
	"github.com/LamineKouissi/HEFP/listeners"
	"github.com/LamineKouissi/HEFP/routers"
	"github.com/LamineKouissi/HEFP/routers/routes"
)

const shutdownTimeout = 15 * time.Second

// settings holds everything the proxy reads from the environment.
type settings struct {
	listenAddr    string
	tlsCertFile   string
	tlsKeyFile    string
	redisAddr     string
	redisUser     string
	redisPassword string
	redisDB       string
}

func loadSettings() (settings, error) {
	s := settings{
		listenAddr:    envOr("LISTEN_ADDR", ":7000"),
		tlsCertFile:   os.Getenv("TLS_SERVER"),
		tlsKeyFile:    os.Getenv("TLS_KEY"),
		redisAddr:     envOr("REDIS_ADDR", "localhost:6379"),
		redisUser:     os.Getenv("REDIS_USER"),
		redisPassword: os.Getenv("REDIS_PASSWORD"),
		redisDB:       envOr("REDIS_DB", "0"),
	}
	if (s.tlsCertFile == "") != (s.tlsKeyFile == "") {
		return s, errors.New("set both TLS_SERVER and TLS_KEY to serve TLS, or neither to serve plain HTTP")
	}
	return s, nil
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// newRouter builds the request pipeline:
//
//	cache filter -> message transformer -> upstream connector
//
// and puts it behind the router that separates CONNECT from other methods.
func newRouter(ctx context.Context, cache filters.CacheService) (*routers.ForwardProxyRouter, error) {
	connector, err := connectors.NewHttpsConnector()
	if err != nil {
		return nil, err
	}
	transformer, err := filters.NewHttpMsgTransformerFilter(connector)
	if err != nil {
		return nil, err
	}
	cacheFilter, err := filters.NewCacheMgrFilter(cache)
	if err != nil {
		return nil, err
	}
	chain, err := filters.ConstructFilterChain(ctx, []filters.HasNextFilter{cacheFilter, transformer}, connector)
	if err != nil {
		return nil, err
	}

	httpRoute, err := routes.NewHttpRoute(chain)
	if err != nil {
		return nil, err
	}
	httpsRoute, err := routes.NewHttspRoute()
	if err != nil {
		return nil, err
	}
	return routers.NewForwardProxyRouter(*httpsRoute, *httpRoute)
}

func run() error {
	// Cancelled on SIGINT or SIGTERM, which starts a graceful shutdown.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, err := loadSettings()
	if err != nil {
		return err
	}

	cache, err := adapters.NewRedisCacheAdapter(cfg.redisAddr, cfg.redisUser, cfg.redisPassword, cfg.redisDB)
	if err != nil {
		return fmt.Errorf("redis cache: %w", err)
	}
	router, err := newRouter(ctx, cache)
	if err != nil {
		return fmt.Errorf("build router: %w", err)
	}

	var listener *listeners.Listener
	if cfg.tlsCertFile != "" {
		listener, err = listeners.NewTLSListener(ctx, cfg.listenAddr, router, cfg.tlsCertFile, cfg.tlsKeyFile)
	} else {
		listener, err = listeners.NewListener(cfg.listenAddr, router)
	}
	if err != nil {
		return fmt.Errorf("listener: %w", err)
	}

	serveErr := make(chan error, 1)
	go func() { serveErr <- listener.Listen() }()

	select {
	case err := <-serveErr:
		return err
	case <-ctx.Done():
	}

	log.Printf("shutting down, waiting up to %s for in-flight requests", shutdownTimeout)
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	return listener.Shutdown(shutdownCtx)
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
