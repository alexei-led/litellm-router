package rating

import (
	"sync"
	"time"
)

// Contract §4: five failures in ten seconds, then one probe after five seconds.
const (
	failureLimit  = 5
	failureWindow = 10 * time.Second
	probeDelay    = 5 * time.Second
)

type breaker struct {
	mu         sync.Mutex
	failures   [failureLimit]time.Time
	count      int
	openUntil  time.Time
	probe      bool
	generation uint64
}

func (b *breaker) enter(now time.Time) (uint64, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.probe || now.Before(b.openUntil) {
		return 0, false
	}
	b.probe = !b.openUntil.IsZero()
	return b.generation, true
}

func (b *breaker) finish(now time.Time, generation uint64, failed, cancelled bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if generation != b.generation {
		return
	}
	if b.probe {
		b.probe = false
		if cancelled {
			return
		}
		b.count = 0
		if !failed {
			b.openUntil = time.Time{}
			return
		}
	} else if failed && !cancelled {
		cutoff := now.Add(-failureWindow)
		kept := 0
		for _, when := range b.failures[:b.count] {
			if !when.Before(cutoff) {
				b.failures[kept] = when
				kept++
			}
		}
		b.failures[kept] = now
		b.count = kept + 1
		if b.count < failureLimit {
			return
		}
	} else {
		return
	}
	b.generation++
	b.openUntil = now.Add(probeDelay)
}
