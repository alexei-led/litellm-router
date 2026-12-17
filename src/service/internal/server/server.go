// Package server exposes the routing wire API and sidecar health and metrics.
package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
)

const (
	routePath      = "/v1/route"
	outcomePath    = "/v1/outcome"
	attemptPath    = "/v1/attempt"
	routeBodyLimit = 8 << 20
	eventBodyLimit = 64 << 10
	// Leave 10 ms after the flow's budget and 10 ms before the adapter's
	// route timeout (contract §4).
	defaultRequestTimeout = 410 * time.Millisecond
)

// Flow implements routing and handles authenticated event receipts.
// Calls must honor context cancellation; Counters returns a snapshot.
type Flow interface {
	Route(context.Context, contract.RouteRequest) (contract.RouteReply, error)
	Outcome(context.Context, contract.Outcome) error
	Attempt(context.Context, contract.Attempt) error
	Counters() map[string]uint64
}

type Deps struct {
	Flow Flow
	Keys Keys
	Now  func() time.Time
	// Ready reports whether at least one tenant catalog is loaded.
	Ready               func() bool
	RecordsStats        func() map[string]uint64
	CatalogReloadErrors func() uint64
	Logger              *slog.Logger
}

type Options struct {
	// RequestTimeout defaults to 410 ms.
	RequestTimeout time.Duration
}

type Server struct {
	deps    Deps
	opts    Options
	replay  replayCache
	metrics metrics
}

func New(deps Deps, opts Options) *Server {
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.Logger == nil {
		deps.Logger = slog.New(slog.DiscardHandler)
	}
	if opts.RequestTimeout <= 0 {
		opts.RequestTimeout = defaultRequestTimeout
	}
	deps.Keys = Keys{bytes.Clone(deps.Keys.Current), bytes.Clone(deps.Keys.Previous)}
	return &Server{deps: deps, opts: opts, replay: replayCache{seen: make(map[replayPair]struct{})}, metrics: metrics{requests: make(map[requestLabel]uint64)}}
}

func (s *Server) Handler() http.Handler { return http.HandlerFunc(s.serve) }

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	start := s.deps.Now()
	path := r.URL.Path
	endpoint := path
	var status int
	switch path {
	case routePath, outcomePath, attemptPath:
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			status = writeError(w, http.StatusMethodNotAllowed, contract.ErrorInvalidRequest)
		} else {
			status = s.post(w, r)
			if path == routePath {
				s.metrics.observeLatency(max(0, s.deps.Now().Sub(start).Seconds()))
			}
		}
	case "/healthz", "/readyz", "/metrics":
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			status = writeError(w, http.StatusMethodNotAllowed, contract.ErrorInvalidRequest)
		} else {
			status = s.probe(w, path)
		}
	default:
		endpoint = "other"
		status = writeError(w, http.StatusNotFound, contract.ErrorInvalidRequest)
	}
	s.metrics.mu.Lock()
	s.metrics.requests[requestLabel{endpoint, status}]++
	s.metrics.mu.Unlock()
}

func (s *Server) post(w http.ResponseWriter, r *http.Request) int {
	limit := int64(eventBodyLimit)
	if r.URL.Path == routePath {
		limit = routeBodyLimit
	}
	if r.ContentLength > limit {
		return writeError(w, http.StatusRequestEntityTooLarge, contract.ErrorTooLarge)
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return writeError(w, http.StatusRequestEntityTooLarge, contract.ErrorTooLarge)
		}
		return writeError(w, http.StatusBadRequest, contract.ErrorInvalidRequest)
	}
	if r.Header.Get("x-router-contract") != contract.WireVersion {
		return writeError(w, http.StatusConflict, contract.ErrorContractVersion)
	}
	if !s.authentic(r, body) {
		return writeError(w, http.StatusUnauthorized, contract.ErrorBadSignature)
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.opts.RequestTimeout)
	defer cancel()
	data, err := s.call(ctx, r.URL.Path, body)
	switch {
	case err == nil && data == nil:
		w.WriteHeader(http.StatusNoContent)
		return http.StatusNoContent
	case err == nil:
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(data)
		return http.StatusOK
	case errors.Is(err, contract.ErrInvalidRequest):
		return writeError(w, http.StatusBadRequest, contract.ErrorInvalidRequest)
	case errors.Is(err, contract.ErrBadSignature):
		return writeError(w, http.StatusUnauthorized, contract.ErrorBadSignature)
	case errors.Is(err, contract.ErrUnavailable):
		return writeError(w, http.StatusServiceUnavailable, contract.ErrorUnavailable)
	default:
		s.unexpected(ctx, r.URL.Path, err)
		return writeError(w, http.StatusServiceUnavailable, contract.ErrorUnavailable)
	}
}

func (s *Server) call(ctx context.Context, path string, body []byte) (data []byte, err error) {
	defer func() {
		if p := recover(); p != nil {
			s.unexpected(ctx, path, p)
			err = contract.ErrUnavailable
		}
	}()
	switch path {
	case routePath:
		req, err := contract.Decode[contract.RouteRequest](body)
		if err != nil {
			return nil, err
		}
		reply, err := s.deps.Flow.Route(ctx, req)
		if err != nil {
			return nil, err
		}
		return json.Marshal(reply)
	case outcomePath:
		req, err := contract.Decode[contract.Outcome](body)
		if err != nil {
			return nil, err
		}
		return nil, s.deps.Flow.Outcome(ctx, req)
	default: // attemptPath, selected by serve
		req, err := contract.Decode[contract.Attempt](body)
		if err != nil {
			return nil, err
		}
		return nil, s.deps.Flow.Attempt(ctx, req)
	}
}

func (s *Server) unexpected(ctx context.Context, path string, value any) {
	s.metrics.mu.Lock()
	s.metrics.unexpected++
	s.metrics.mu.Unlock()
	// Error strings and panic values can include request data or credentials.
	s.deps.Logger.ErrorContext(ctx, "unexpected flow failure", "endpoint", path, "type", fmt.Sprintf("%T", value))
}

func (s *Server) probe(w http.ResponseWriter, path string) int {
	if path == "/metrics" {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		s.metrics.write(w, s.deps.Flow.Counters())
		if s.deps.RecordsStats != nil {
			writeCounters(w, "router_records_", s.deps.RecordsStats())
		}
		if s.deps.CatalogReloadErrors != nil {
			writeCounter(w, "router_catalog_reload_errors_total", s.deps.CatalogReloadErrors())
		}
		return http.StatusOK
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if path == "/readyz" && (len(s.deps.Keys.Current) == 0 || s.deps.Ready == nil || !s.deps.Ready()) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, "not ready\n")
		return http.StatusServiceUnavailable
	}
	_, _ = io.WriteString(w, "ok\n")
	return http.StatusOK
}

func writeError(w http.ResponseWriter, status int, code contract.ErrorCode) int {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(contract.Error{Error: code})
	return status
}
