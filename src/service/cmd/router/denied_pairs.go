package main

import (
	"fmt"
	"os"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/policy"
)

func loadDeniedPairs(path string, providers map[contract.CatalogName]bool) ([]policy.ProviderPair, error) {
	if path == "" {
		return nil, nil
	}
	data, err := os.ReadFile(path) // #nosec G304 -- The operator controls this configuration file path, not the client.
	if err != nil {
		return nil, err
	}
	entries, err := contract.Decode[[]struct {
		From contract.CatalogName `json:"from"`
		To   contract.CatalogName `json:"to"`
	}](data)
	if err != nil {
		return nil, err
	}
	pairs := make([]policy.ProviderPair, len(entries))
	seen := make(map[policy.ProviderPair]bool, len(entries))
	for i, entry := range entries {
		if !providers[entry.From] || !providers[entry.To] {
			return nil, fmt.Errorf("denied pair %d: from and to must name loaded catalog providers", i)
		}
		pair := policy.ProviderPair{From: entry.From, To: entry.To}
		if seen[pair] {
			return nil, fmt.Errorf("denied pair %d: duplicate pair", i)
		}
		seen[pair], pairs[i] = true, pair
	}
	return pairs, nil
}
