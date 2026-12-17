package main

import (
	"bytes"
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
	"sync"
	"syscall"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/flow"
	"github.com/alexei-led/litellm-model-router/service/internal/rating"
	"github.com/alexei-led/litellm-model-router/service/internal/receipt"
	"github.com/alexei-led/litellm-model-router/service/internal/records"
	"github.com/alexei-led/litellm-model-router/service/internal/server"
	"github.com/alexei-led/litellm-model-router/service/internal/state"
	redisstore "github.com/alexei-led/litellm-model-router/service/internal/state/redis"
)

const (
	storeTimeout = 25 * time.Millisecond
	drainTimeout = 5 * time.Second
)

type config struct {
	deniedPairsFile string

	listen, keyFile, previousKeyFile, catalogDir, recordsFile, timingLog        string
	redisAddr, redisUserFile, redisPasswordFile, redisTLSCA, redisTLSServerName string
	catalogReload                                                               time.Duration
	redisTLS, redisCluster                                                      bool
}

func main() {
	var cfg config
	flag.StringVar(&cfg.listen, "listen", "127.0.0.1:8787", "HTTP listen address (127.0.0.1 only)")
	flag.StringVar(&cfg.keyFile, "key-file", "", "required HMAC key file")
	flag.StringVar(&cfg.previousKeyFile, "previous-key-file", "", "optional previous HMAC key file")
	flag.StringVar(&cfg.catalogDir, "catalog-dir", "", "required directory containing percent-encoded <tenant>.json catalogs")
	flag.DurationVar(&cfg.catalogReload, "catalog-reload", defaultCatalogReload, "catalog directory reload interval (0 uses the default)")
	flag.StringVar(&cfg.redisAddr, "redis-addr", "", "Redis host:port (empty uses in-memory state); comma-separated seeds with --redis-cluster")
	flag.BoolVar(&cfg.redisCluster, "redis-cluster", false, "use Redis Cluster; --redis-addr takes comma-separated seed hosts")
	flag.StringVar(&cfg.redisUserFile, "redis-user-file", "", "file holding the Redis ACL username (requires --redis-password-file)")
	flag.StringVar(&cfg.redisPasswordFile, "redis-password-file", "", "file holding the Redis password, one trailing newline removed")
	flag.BoolVar(&cfg.redisTLS, "redis-tls", false, "use TLS to Redis with system roots (requires --redis-addr)")
	flag.StringVar(&cfg.redisTLSCA, "redis-tls-ca", "", "PEM CA file for Redis TLS instead of system roots (requires --redis-addr)")
	flag.StringVar(&cfg.redisTLSServerName, "redis-tls-server-name", "", "override the TLS server name; default is the dialed host")
	flag.StringVar(&cfg.recordsFile, "records-file", "", "append JSONL records to this file (empty writes to stdout)")
	flag.StringVar(&cfg.timingLog, "timing-log", "", "optional diagnostic timing TSV (attempt IDs only)")
	flag.Func("denied-pairs", "JSON file of denied directed provider pairs (unset allows every pair)", func(path string) error {
		if path == "" {
			return errors.New("a file path is required")
		}
		cfg.deniedPairsFile = path
		return nil
	})
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	err := run(ctx, cfg, net.Listen, os.Stdout, logger, &http.Client{})
	stop()
	if err != nil {
		logger.Error("router stopped", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, cfg config, listen func(string, string) (net.Listener, error), out io.Writer, logger *slog.Logger, classifierHTTP rating.Doer) (result error) {
	host, _, err := net.SplitHostPort(cfg.listen)
	if err != nil || host != "127.0.0.1" {
		return errors.New("--listen must use 127.0.0.1:<port>")
	}
	client, err := newRedisClient(cfg)
	if err != nil {
		return err
	}
	if client != nil {
		defer func() { result = errors.Join(result, client.Close()) }()
	}
	keys, err := loadKeys(cfg)
	if err != nil {
		return err
	}
	if cfg.catalogReload == 0 {
		cfg.catalogReload = defaultCatalogReload
	}
	if cfg.catalogReload < 0 {
		return errors.New("--catalog-reload must be positive")
	}
	reloadSignals := make(chan os.Signal, 1)
	signal.Notify(reloadSignals, syscall.SIGHUP)
	defer signal.Stop(reloadSignals)
	catalogs, err := loadCatalogs(cfg.catalogDir, logger)
	if err != nil {
		return err
	}
	deniedPairs, err := loadDeniedPairs(cfg.deniedPairsFile, catalogs.providers())
	if err != nil {
		return fmt.Errorf("--denied-pairs: %w", err)
	}
	ln, err := listen("tcp4", cfg.listen)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	defer func() { _ = ln.Close() }() // Best-effort cleanup after use.
	if cfg.recordsFile != "" {
		file, err := os.OpenFile(cfg.recordsFile, os.O_APPEND|os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return fmt.Errorf("open records file: %w", err)
		}
		defer func() { result = errors.Join(result, file.Close()) }()
		if err := finishRecordsLine(file); err != nil {
			return fmt.Errorf("prepare records file: %w", err)
		}
		out = file
	}

	var store state.Store
	if client == nil {
		logger.Info("using in-memory state; state does not survive restart")
		store = state.NewMemory(time.Now)
	} else {
		store = redisstore.New(client)
	}
	secret := valarSecret(os.LookupEnv, newValarSSO(os.Getenv(valarSSOFileEnv), logger))
	deps := flow.Deps{
		Catalogs: catalogs, Store: store, Now: time.Now,
		Raters: flow.NewRaters(rating.Deps{HTTP: classifierHTTP, Secret: secret, Now: time.Now}),

		DeniedPairs: deniedPairs,
	}
	transport := server.Deps{
		Keys: keys, Ready: catalogs.ready.Load, CatalogReloadErrors: catalogs.reloadErrors.Load, Logger: logger,
	}
	if cfg.timingLog != "" {
		file, err := os.OpenFile(cfg.timingLog, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return fmt.Errorf("open timing log: %w", err)
		}
		trace := newTimingLog(file, time.Now())
		defer func() {
			result = errors.Join(result, trace.close(file, logger))
		}()
		deps.Timing = trace.observe
	}
	writer := records.NewWriter(records.JSONL(out), records.WriterOptions{}) //nolint:contextcheck // The records writer must outlive the serving context to drain on shutdown.
	deps.Records = writer
	transport.RecordsStats = func() map[string]uint64 {
		stats := writer.Stats()
		return map[string]uint64{
			"enqueued": stats.Enqueued, "written": stats.Written,
			"dropped": stats.Dropped, "sink_errors": stats.SinkErrors,
		}
	}
	f, handler := wireRouter(deps, transport)
	backgroundCtx, stopBackground := context.WithCancel(ctx)
	var background sync.WaitGroup
	if tenant, classifier := catalogs.startupClassifier(); tenant != "" {
		entry := classifier.Clients[*classifier.Active]
		entry.TimeoutMS = classifier.TimeoutMS
		background.Go(func() {
			err := rating.ErrUnavailable
			if client := deps.Raters.Client(tenant, entry); client != nil {
				err = rating.Warmup(backgroundCtx, client, classifier.MaxTextChars)
			}
			if err != nil && backgroundCtx.Err() == nil {
				logger.Warn("classifier startup warm-up failed", "error", err)
			}
		})
	}
	background.Go(func() {
		// A 15-second tick gives a one-minute idle client a chance to
		// refresh its connection before Go's 90-second IdleConnTimeout.
		tick := time.NewTicker(15 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-backgroundCtx.Done():
				return
			case <-tick.C:
				flow.KeepWarmClassifiers(backgroundCtx, deps.Raters, catalogs, func(err error) {
					logger.Warn("classifier idle warm-up failed", "error", err)
				})
			}
		}
	})
	background.Go(func() { catalogs.watch(backgroundCtx, cfg.catalogReload, reloadSignals) })
	defer func() {
		stopBackground()
		background.Wait()
	}()
	srv := &http.Server{
		Handler: handler, ReadHeaderTimeout: 2 * time.Second,
		ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: time.Minute,
	}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	logger.Info("router listening", "address", ln.Addr())

	select {
	case err = <-served:
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), drainTimeout)
		if shutdownErr := srv.Shutdown(shutdownCtx); shutdownErr != nil { //nolint:contextcheck // Shutdown uses a fresh bounded context after the serving context is canceled.
			result = errors.Join(shutdownErr, srv.Close())
		}
		cancel()
		err = <-served
	}
	if !errors.Is(err, http.ErrServerClosed) {
		result = errors.Join(result, err, srv.Close())
	}
	flowCtx, cancelFlow := context.WithTimeout(context.Background(), drainTimeout)
	result = errors.Join(result, f.Close(flowCtx)) //nolint:contextcheck // Shutdown uses a fresh bounded context after the serving context is canceled.
	cancelFlow()
	recordCtx, cancelRecords := context.WithTimeout(context.Background(), drainTimeout)
	defer cancelRecords()
	return errors.Join(result, writer.Close(recordCtx)) //nolint:contextcheck // Shutdown uses a fresh bounded context after the serving context is canceled.
}

// A crash or short write can leave a fragment. Preserve it without joining
// the first new record to it; the file descriptor must be opened with O_APPEND.
func finishRecordsLine(file *os.File) error {
	info, err := file.Stat()
	if err != nil || info.Size() == 0 {
		return err
	}
	var last [1]byte
	if _, err := file.ReadAt(last[:], info.Size()-1); err != nil {
		return err
	}
	if last[0] == '\n' {
		return nil
	}
	_, err = file.WriteString("\n")
	return err
}

func wireRouter(deps flow.Deps, transport server.Deps) (*flow.Flow, http.Handler) {
	deps.Receipt = receipt.New(transport.Keys.Current, transport.Keys.Previous)
	f := flow.New(deps, flow.Options{StoreTimeout: storeTimeout})
	transport.Flow, transport.Now = f, deps.Now
	return f, server.New(transport, server.Options{}).Handler()
}

func loadKeys(cfg config) (server.Keys, error) {
	current, err := readKey(cfg.keyFile)
	if err != nil {
		return server.Keys{}, fmt.Errorf("--key-file: %w", err)
	}
	keys := server.Keys{Current: current}
	if cfg.previousKeyFile != "" {
		keys.Previous, err = readKey(cfg.previousKeyFile)
		if err != nil {
			return server.Keys{}, fmt.Errorf("--previous-key-file: %w", err)
		}
	}
	return keys, nil
}

func readKey(path string) ([]byte, error) {
	if path == "" {
		return nil, errors.New("file is required")
	}
	// Kubernetes projected Secret keys are symlinks into the current ..data directory.
	key, err := readSecretFile(path, maxKeyFileBytes, true)
	if err != nil {
		return nil, err
	}
	key = bytes.TrimSuffix(key, []byte("\n"))
	if len(key) == 0 {
		return nil, errors.New("file has no key")
	}
	return key, nil
}
