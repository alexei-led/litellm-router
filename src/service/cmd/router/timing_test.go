package main

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"
)

type timingOutput struct {
	flushErr, closeErr error
	closed             bool
}

func (o *timingOutput) Write(p []byte) (int, error) {
	if o.flushErr != nil {
		return 0, o.flushErr
	}
	return len(p), nil
}

func (o *timingOutput) Close() error {
	o.closed = true
	return o.closeErr
}

func TestTimingLogClose(t *testing.T) {
	failure := errors.New("output failure")
	for _, tc := range []struct {
		name               string
		flushErr, closeErr error
	}{
		{name: "success"},
		{name: "flush failure", flushErr: failure},
		{name: "close failure", closeErr: failure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := &timingOutput{flushErr: tc.flushErr, closeErr: tc.closeErr}
			var logs bytes.Buffer
			logger := slog.New(slog.NewTextHandler(&logs, nil))
			now := time.Now()
			trace := newTimingLog(out, now)
			trace.observe("route_arrival", "test-attempt", now)
			err := trace.close(out, logger)
			wantErr := tc.flushErr != nil || tc.closeErr != nil
			if !out.closed || (wantErr && !errors.Is(err, failure)) || (!wantErr && err != nil) {
				t.Fatalf("trace close: closed=%t, err=%v", out.closed, err)
			}
			if clean := strings.Contains(logs.String(), `msg="timing log closed" dropped=0`); clean == wantErr {
				t.Fatalf("unexpected clean-close marker: %q", logs.String())
			}
		})
	}
}
