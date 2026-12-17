package server

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"
)

const windowMS = 30_000

// Keys holds the current and optional previous request signing keys.
type Keys struct {
	Current, Previous []byte
}

func (s *Server) authentic(r *http.Request, body []byte) bool {
	tsText := r.Header.Get("x-router-ts")
	ts, err := strconv.ParseInt(tsText, 10, 64)
	now := s.deps.Now().UnixMilli()
	if err != nil || outsideWindow(ts, now) || len(s.deps.Keys.Current) == 0 {
		return false
	}
	var sig [sha256.Size]byte
	text := r.Header.Get("x-router-sig")
	if len(text) != hex.EncodedLen(len(sig)) {
		return false
	}
	if _, err := hex.Decode(sig[:], []byte(text)); err != nil {
		return false
	}
	prefix := tsText + "\n" + r.Method + "\n" + r.URL.Path + "\n"
	keys := s.deps.Keys
	if !matches(keys.Current, prefix, body, sig) && !matches(keys.Previous, prefix, body, sig) {
		return false
	}
	admitted, replayed := s.replay.add(s.deps.Now, replayPair{ts, sig})
	if replayed {
		s.metrics.mu.Lock()
		s.metrics.replays++
		s.metrics.mu.Unlock()
	}
	return admitted
}

func outsideWindow(ts, now int64) bool {
	return uint64(max(ts, now))-uint64(min(ts, now)) > windowMS // #nosec G115 -- Modulo 2^64 subtraction gives the exact nonnegative distance of two ordered int64 values.
}

func matches(key []byte, prefix string, body []byte, sig [sha256.Size]byte) bool {
	if len(key) == 0 {
		return false
	}
	mac := hmac.New(sha256.New, key)
	_, _ = io.WriteString(mac, prefix)
	_, _ = mac.Write(body)
	return hmac.Equal(mac.Sum(nil), sig[:])
}

type replayPair struct {
	ts  int64
	sig [sha256.Size]byte
}

type replayCache struct {
	mu        sync.Mutex
	seen      map[replayPair]struct{}
	lastSweep int64
}

func (c *replayCache) add(clock func() time.Time, pair replayPair) (admitted, replayed bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := clock().UnixMilli()
	if outsideWindow(pair.ts, now) {
		return false, false
	}
	// Amortize cleanup on signed traffic. An expired pair is independently
	// rejected by the timestamp check, even before the next sweep.
	if second := now / 1000; second != c.lastSweep {
		for p := range c.seen {
			if p.ts < now && outsideWindow(p.ts, now) {
				delete(c.seen, p)
			}
		}
		c.lastSweep = second
	}
	if _, found := c.seen[pair]; found {
		return false, true
	}
	c.seen[pair] = struct{}{}
	return true, false
}
