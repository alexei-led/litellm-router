package main

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"

	"github.com/redis/go-redis/v9"
)

func newRedisClient(cfg config) (redis.UniversalClient, error) {
	opts, err := redisOptions(cfg)
	if err != nil || opts == nil {
		return nil, err
	}
	if cfg.redisCluster {
		return redis.NewClusterClient(opts.Cluster()), nil
	}
	return redis.NewClient(opts.Simple()), nil
}

func redisOptions(cfg config) (*redis.UniversalOptions, error) {
	tlsEnabled := cfg.redisTLS || cfg.redisTLSCA != ""
	if cfg.redisAddr == "" {
		if cfg.redisCluster || tlsEnabled || cfg.redisTLSServerName != "" || cfg.redisUserFile != "" || cfg.redisPasswordFile != "" {
			return nil, errors.New("--redis-addr is required with other Redis options")
		}
		return nil, nil
	}
	addrs := strings.Split(cfg.redisAddr, ",")
	if !cfg.redisCluster && len(addrs) != 1 {
		return nil, errors.New("multiple Redis addresses require --redis-cluster")
	}
	for _, addr := range addrs {
		host, port, err := net.SplitHostPort(addr)
		number, portErr := strconv.ParseUint(port, 10, 16)
		if err != nil || host == "" || portErr != nil || number == 0 || strings.ContainsAny(host, " /@\t\r\n") {
			return nil, errors.New("--redis-addr requires host:port addresses")
		}
	}
	if cfg.redisUserFile != "" && cfg.redisPasswordFile == "" {
		return nil, errors.New("--redis-user-file requires --redis-password-file")
	}
	if cfg.redisTLSServerName != "" && !tlsEnabled {
		return nil, errors.New("--redis-tls-server-name requires --redis-tls or --redis-tls-ca")
	}

	opts := redis.UniversalOptions{
		Addrs: addrs, ContextTimeoutEnabled: true, MaxRetries: -1,
		DialTimeout: storeTimeout, ReadTimeout: storeTimeout, WriteTimeout: storeTimeout,
		DialerRetries: 1,
	}
	if cfg.redisUserFile != "" {
		user, err := readKey(cfg.redisUserFile)
		if err != nil {
			return nil, fmt.Errorf("--redis-user-file: %w", err)
		}
		opts.Username = string(user)
	}
	if cfg.redisPasswordFile != "" {
		password, err := readKey(cfg.redisPasswordFile)
		if err != nil {
			return nil, fmt.Errorf("--redis-password-file: %w", err)
		}
		opts.Password = string(password)
	}
	if tlsEnabled {
		tlsConfig, err := redisTLSConfig(cfg.redisTLSCA, cfg.redisTLSServerName)
		if err != nil {
			return nil, err
		}
		opts.TLSConfig = tlsConfig
	}
	if cfg.redisCluster {
		// go-redis couples redirects with transport retries. Do not replay an
		// ambiguous write; the client refreshes its slot map on redirect errors.
		opts.MaxRedirects = -1
	}
	return &opts, nil
}

func redisTLSConfig(caFile, serverName string) (*tls.Config, error) {
	cfg := &tls.Config{ServerName: serverName, MinVersion: tls.VersionTLS12}
	if caFile == "" {
		return cfg, nil
	}
	pem, err := os.ReadFile(caFile) // #nosec G304 -- The operator supplies this configuration path.
	if err != nil {
		return nil, fmt.Errorf("--redis-tls-ca: %w", err)
	}
	cfg.RootCAs = x509.NewCertPool()
	if !cfg.RootCAs.AppendCertsFromPEM(pem) {
		return nil, errors.New("--redis-tls-ca: no PEM certificates found")
	}
	return cfg, nil
}
