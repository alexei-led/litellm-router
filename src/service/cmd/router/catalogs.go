package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/catalog"
	"github.com/alexei-led/litellm-model-router/service/internal/contract"
)

const defaultCatalogReload = 30 * time.Second

type catalogFile struct {
	name    string
	data    []byte
	present bool
}

// Only the reload loop writes files; handlers read the holder and counters.
type catalogReloader struct {
	*catalog.Holder
	dir          string
	logger       *slog.Logger
	files        map[string]catalogFile
	ready        atomic.Bool
	reloadErrors atomic.Uint64
}

func loadCatalogs(dir string, logger *slog.Logger) (*catalogReloader, error) {
	if dir == "" {
		return nil, errors.New("--catalog-dir is required")
	}
	c := &catalogReloader{Holder: catalog.NewHolder(), dir: dir, logger: logger, files: make(map[string]catalogFile)}
	if err := c.reload(); err != nil {
		return nil, err
	}
	return c, nil
}

// providers runs at startup, before the watcher can change the file set.
func (c *catalogReloader) providers() map[contract.CatalogName]bool {
	providers := make(map[contract.CatalogName]bool)
	for tenant := range c.files {
		if cfg, ok := c.Get(tenant); ok {
			for _, alias := range cfg.CandidateOrder() {
				m, _ := cfg.Model(alias)
				providers[m.Provider] = true
			}
		}
	}
	return providers
}

// startupClassifier runs before the watcher. Pick at most one authenticated
// client per process, not a separate egress call for every enabled tenant.
func (c *catalogReloader) startupClassifier() (string, catalog.ClassifierConfig) {
	for _, tenant := range slices.Sorted(maps.Keys(c.files)) {
		cfg, ok := c.Get(tenant)
		if !ok || cfg.Rollout().State == contract.RolloutOff {
			continue
		}
		classifier := cfg.Classifier()
		if classifier.Active != nil {
			entry := classifier.Clients[*classifier.Active]
			if entry.API == catalog.APISystemOne && entry.Key != nil {
				return tenant, classifier
			}
		}
	}
	return "", catalog.ClassifierConfig{}
}

func (c *catalogReloader) watch(ctx context.Context, interval time.Duration, signals <-chan os.Signal) {
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-signals:
		}
		if ctx.Err() == nil {
			_ = c.reload() // Faults are logged and counted by reload.
		}
	}
}

func (c *catalogReloader) reload() error {
	entries, err := os.ReadDir(c.dir)
	if err != nil {
		c.fault(c.dir, "read catalog directory")
		return err
	}
	present := make(map[string]bool, len(entries))
	for _, entry := range entries {
		present[entry.Name()] = !entry.IsDir()
	}
	for tenant, file := range c.files {
		if file.present && !present[file.name] {
			c.logger.Warn("catalog file removed; keeping last good catalog", "path", filepath.Join(c.dir, file.name))
			file.present = false
			c.files[tenant] = file
		}
	}
	seen := make(map[string]bool)
	for _, entry := range entries {
		name := entry.Name()
		encoded, ok := strings.CutSuffix(name, ".json")
		if entry.IsDir() || !ok {
			continue
		}
		path := filepath.Join(c.dir, name)
		tenant, err := url.PathUnescape(encoded)
		if err != nil || !contract.ValidTenant(tenant) {
			c.fault(path, "invalid catalog tenant filename")
			continue
		}
		if seen[tenant] {
			c.fault(path, "duplicate catalog tenant")
			continue
		}
		seen[tenant] = true
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			c.fault(path, "catalog is not a readable regular file")
			continue
		}
		data, err := os.ReadFile(path) // #nosec G304 -- The operator controls this configuration file path, not the client.
		if err != nil {
			c.fault(path, "read catalog file")
			continue
		}
		file, loaded := c.files[tenant]
		if !loaded || !bytes.Equal(file.data, data) {
			if err := c.Update(tenant, data); err != nil {
				c.validationFault(path, err)
				continue
			}
			cfg, _ := c.Get(tenant)
			for _, warning := range cfg.CapabilityWarnings() {
				c.logger.Warn(warning.Msg, "path", path, "json_path", warning.Path)
			}
			if cfg.Rollout().State == contract.RolloutLive && cfg.Classifier().Active == nil {
				c.logger.Warn("no complexity or activity routing, only keywords and pins", "tenant", tenant)
			}
			c.ready.Store(true)
		}
		c.files[tenant] = catalogFile{name: name, data: data, present: true}
	}
	return nil
}

func (c *catalogReloader) fault(path, reason string) {
	c.reloadErrors.Add(1)
	// Parser errors can include catalog values; log only the location and category.
	c.logger.Error(reason, "path", path)
}

func (c *catalogReloader) validationFault(path string, err error) {
	var invalid *catalog.FaultError
	if !errors.As(err, &invalid) || len(invalid.Faults) == 0 {
		c.fault(path, "invalid catalog")
		return
	}
	c.reloadErrors.Add(1)
	for _, fault := range invalid.Faults {
		c.logger.Error("invalid catalog", "path", path, "json_path", fault.Path)
	}
}
