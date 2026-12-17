// Command classifier-perf measures synthetic classifier calls.
package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/catalog"
	"github.com/alexei-led/litellm-model-router/service/internal/rating"
)

type singleAttempt struct {
	transport http.RoundTripper
	status    int
	attempts  int
	limit     int
}

func (s *singleAttempt) Do(req *http.Request) (*http.Response, error) {
	s.status = 0
	if s.limit > 0 && s.attempts >= s.limit {
		return nil, fmt.Errorf("probe budget exhausted")
	}
	s.attempts++
	// RoundTrip does not follow redirects. Treat non-success responses as
	// transport errors so rating does not spend its retry budget.
	res, err := s.transport.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		_ = res.Body.Close()
		s.status = res.StatusCode
		return nil, fmt.Errorf("HTTP %d", s.status)
	}
	return res, nil
}

func main() {
	var err error
	switch {
	case len(os.Args) == 1:
		err = run(context.Background(), os.Stdout, probeTransport(), mountedSecret, time.Now)
	case len(os.Args) == 2 && os.Args[1] == "idle":
		err = measureIdle(context.Background(), os.Stdout, probeTransport(), mountedSecret)
	default:
		err = fmt.Errorf("usage: classifier-perf [idle]")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func mountedSecret(name string) (string, bool) {
	if name != "TYPESAFE_API_KEY" {
		return "", false
	}
	data, err := os.ReadFile("/run/secrets/TYPESAFE_API_KEY")
	return strings.TrimSpace(string(data)), err == nil
}

func probeTransport() *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	dialer := &net.Dialer{}
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if address == "127.0.0.1:11434" {
			address = "host.docker.internal:11434"
		}
		return dialer.DialContext(ctx, network, address)
	}
	transport.Proxy = nil
	return transport
}

type probeClient struct {
	name   string
	config catalog.ClientConfig
}

func probeClients() []probeClient {
	key := "TYPESAFE_API_KEY"
	return []probeClient{
		{"jev", catalog.ClientConfig{API: catalog.APISystemOne, Endpoint: "https://api.typesafe.ai/v1/systemone", Model: "jev-1.14.0", Key: &key, TimeoutMS: 1500}},
		{"ollama", catalog.ClientConfig{API: catalog.APIOllama, Endpoint: "http://127.0.0.1:11434/api/chat", Model: "qwen3.5:9b", TimeoutMS: 5000}},
	}
}

func run(ctx context.Context, out io.Writer, transport http.RoundTripper, secret func(string) (string, bool), now func() time.Time) error {
	for _, entry := range probeClients() {
		name, cfg := entry.name, entry.config
		doer := &singleAttempt{transport: transport}
		client, err := rating.New(cfg, rating.Deps{HTTP: doer, Secret: secret, Now: time.Now})
		if err != nil {
			return err
		}
		req := rating.Prepare(rating.Input{Current: []string{"Explain how a bicycle changes speed."}}, rating.Limits{MaxTextChars: 1200}, nil)
		var latencies []time.Duration
		for i := 1; i <= 20; i++ {
			start := now()
			_, err := client.Rate(ctx, req)
			latency := now().Sub(start)
			outcome := "ok"
			if err != nil {
				outcome = "error"
			}
			if _, writeErr := fmt.Fprintf(out, "%s %02d %.3f ms %s\n", name, i, millis(latency), outcome); writeErr != nil {
				return fmt.Errorf("write measurement: %w", writeErr)
			}
			if err != nil {
				if doer.status != 0 {
					return fmt.Errorf("%s call %d failed: HTTP %d", name, i, doer.status)
				}
				return fmt.Errorf("%s call %d failed: %w", name, i, err)
			}
			latencies = append(latencies, latency)
		}
		slices.Sort(latencies)
		if _, err := fmt.Fprintf(out, "%s p50=%.3f ms p95=%.3f ms max=%.3f ms\n", name, millis(latencies[9]), millis(latencies[18]), millis(latencies[19])); err != nil {
			return fmt.Errorf("write statistics: %w", err)
		}
	}
	return nil
}

func millis(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }
