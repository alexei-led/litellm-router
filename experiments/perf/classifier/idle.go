package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/rating"
)

type idleTransport interface {
	http.RoundTripper
	CloseIdleConnections()
}

func measureIdle(ctx context.Context, out io.Writer, transport idleTransport, secret func(string) (string, bool)) error {
	defer transport.CloseIdleConnections()
	entries := probeClients()
	doers := make([]singleAttempt, len(entries))
	for i := range doers {
		doers[i] = singleAttempt{transport: transport, limit: 20}
	}
	req := rating.Prepare(rating.Input{Current: []string{"Explain how a bicycle changes speed."}}, rating.Limits{MaxTextChars: 1200}, nil)
	for _, phase := range []string{"baseline", "keep-warm"} {
		clients := make([]rating.Client, len(entries))
		for i, entry := range entries {
			client, err := rating.New(entry.config, rating.Deps{HTTP: &doers[i], Secret: secret, Now: time.Now})
			if err != nil {
				return err
			}
			clients[i] = client
		}
		labelError := func(i int, operation string, err error) error {
			if doers[i].status != 0 {
				return fmt.Errorf("%s %s %s: HTTP %d", phase, entries[i].name, operation, doers[i].status)
			}
			return fmt.Errorf("%s %s %s: %w", phase, entries[i].name, operation, err)
		}
		for i, entry := range entries {
			// A cold Ollama load can exceed the classifier timeout. Prime each
			// window with the model already loaded; count the load in the budget.
			config := entry.config
			if entry.name != "ollama" {
				continue
			}
			config.TimeoutMS = 30000
			loader, err := rating.New(config, rating.Deps{HTTP: &doers[i], Secret: secret, Now: time.Now})
			if err != nil {
				return err
			}
			if _, err := loader.Rate(ctx, req); err != nil {
				return labelError(i, "load", err)
			}
		}
		for i, c := range clients {
			if _, err := c.Rate(ctx, req); err != nil {
				return labelError(i, "prime", err)
			}
		}
		if _, err := fmt.Fprintf(out, "%s: starting 10-minute idle window\n", phase); err != nil {
			return err
		}
		if err := waitForIdle(ctx, func() error {
			if phase == "baseline" {
				return nil
			}
			for i, c := range clients {
				if err := rating.KeepWarmIfIdle(ctx, c, 1200); err != nil {
					return labelError(i, "keep-warm", err)
				}
			}
			return nil
		}); err != nil {
			return err
		}
		for i, c := range clients {
			reused := false
			trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) { reused = info.Reused }}
			started := time.Now()
			_, err := c.Rate(httptrace.WithClientTrace(ctx, trace), req)
			elapsed := time.Since(started)
			outcome := "ok"
			if err != nil {
				if doers[i].status != 0 || ctx.Err() != nil || !errors.Is(err, context.DeadlineExceeded) {
					return labelError(i, "first ask", err)
				}
				// A client timeout is the measured outcome, not a reason to
				// retry or skip the other window.
				outcome = "timeout"
			}
			if _, err := fmt.Fprintf(out, "%s %s first_ask=%.3f ms outcome=%s connection_reused=%t cumulative_calls=%d\n", phase, entries[i].name, millis(elapsed), outcome, reused, doers[i].attempts); err != nil {
				return err
			}
		}
		transport.CloseIdleConnections()
	}
	return nil
}

func waitForIdle(ctx context.Context, tick func() error) error {
	const window = 10 * time.Minute
	end := time.Now().Add(window)
	done := time.NewTimer(window)
	defer done.Stop()
	checks := time.NewTicker(15 * time.Second)
	defer checks.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-done.C:
			return nil
		case <-checks.C:
			if !time.Now().Before(end) {
				return nil
			}
			if err := tick(); err != nil {
				return err
			}
		}
	}
}
