package state

import (
	"container/list"
	"context"
	"fmt"
	"sync"
	"time"
)

// Memory is an in-process Store. Access checks expiry and writes sweep a
// bounded number of other entries. It never starts a goroutine.
type Memory struct {
	mu      sync.Mutex
	now     func() time.Time
	records ttlMap[[32]byte, Record]
	holds   ttlMap[string, struct{}]
	claims  ttlMap[string, struct{}]
}

func NewMemory(now func() time.Time) *Memory {
	return &Memory{now: now}
}

func (m *Memory) Begin(ctx context.Context, scope [32]byte, in BeginInput) (BeginResult, error) {
	return change(ctx, m, scope, in.ScopeTTL, func(r *Record, now time.Time) (Record, BeginResult) {
		next, res := Begin(r, in, now)
		res.Record = cloneRecord(next)
		res.PrevRun = cloneRun(res.PrevRun)
		res.ProvisionalPin = clonePin(res.ProvisionalPin)
		if res.Pending != nil {
			res.Pending = new(clonePending(*res.Pending))
		}
		return next, res
	})
}

func (m *Memory) Commit(ctx context.Context, scope [32]byte, in CommitInput) (CommitResult, error) {
	return change(ctx, m, scope, in.ScopeTTL, func(r *Record, now time.Time) (Record, CommitResult) {
		return Commit(value(r), in, now)
	})
}

func (m *Memory) Rate(ctx context.Context, scope [32]byte, in RateInput) (RateResult, error) {
	return change(ctx, m, scope, in.ScopeTTL, func(r *Record, now time.Time) (Record, RateResult) {
		return Rate(value(r), in, now)
	})
}

func (m *Memory) Settle(ctx context.Context, scope [32]byte, in SettleInput) (SettleResult, error) {
	return change(ctx, m, scope, in.ScopeTTL, func(r *Record, now time.Time) (Record, SettleResult) {
		return Settle(value(r), in, now)
	})
}

func change[T any](ctx context.Context, m *Memory, scope [32]byte, ttl time.Duration, apply func(*Record, time.Time) (Record, T)) (T, error) {
	if err := m.lock(ctx); err != nil {
		var zero T
		return zero, err
	}
	defer m.mu.Unlock()
	now := m.now()
	m.sweep(now)
	var current *Record
	if entry := m.records.get(scope, now); entry != nil {
		current = &entry.value
	}
	next, result := apply(current, now)
	if next.Ver != nil && *next.Ver != value(value(current).Ver) {
		// Holding the mutex from read to write is the memory store's CAS.
		m.records.set(scope, cloneRecord(next), now.Add(ttl))
	}
	return result, nil
}

func (m *Memory) Read(ctx context.Context, scope [32]byte) (Record, bool, error) {
	if err := m.lock(ctx); err != nil {
		return Record{}, false, err
	}
	defer m.mu.Unlock()
	entry := m.records.get(scope, m.now())
	if entry == nil {
		return Record{}, false, nil
	}
	return cloneRecord(entry.value), true, nil
}

// Put loads a record for fixtures and tests.
func (m *Memory) Put(scope [32]byte, rec Record, ttl time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	m.sweep(now)
	m.records.set(scope, cloneRecord(rec), now.Add(ttl))
}

func (m *Memory) Claim(ctx context.Context, key string, ttl time.Duration) (bool, error) {
	if ttl.Milliseconds() <= 0 {
		return false, fmt.Errorf("%w: claim TTL must be at least one millisecond", ErrUnavailable)
	}
	if err := m.lock(ctx); err != nil {
		return false, err
	}
	defer m.mu.Unlock()
	now := m.now()
	m.sweep(now)
	if m.claims.get(key, now) != nil {
		return false, nil
	}
	m.claims.set(key, struct{}{}, now.Add(ttl))
	return true, nil
}

func (m *Memory) SetHold(ctx context.Context, key string, ttl time.Duration) error {
	if err := m.lock(ctx); err != nil {
		return err
	}
	defer m.mu.Unlock()
	now := m.now()
	m.sweep(now)
	m.holds.set(key, struct{}{}, now.Add(ttl))
	return nil
}

func (m *Memory) Holds(ctx context.Context, keys []string) (map[string]time.Duration, error) {
	if err := m.lock(ctx); err != nil {
		return nil, err
	}
	defer m.mu.Unlock()
	now := m.now()
	remaining := make(map[string]time.Duration)
	for _, key := range keys {
		if entry := m.holds.get(key, now); entry != nil {
			remaining[key] = entry.until.Sub(now)
		}
	}
	return remaining, nil
}

func (m *Memory) lock(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	m.mu.Lock()
	if err := ctx.Err(); err != nil {
		m.mu.Unlock()
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	return nil
}

// Each mutation visits a bounded number of expiry candidates across all maps.
func (m *Memory) sweep(now time.Time) {
	const budgetPerMap = 4
	m.records.sweep(now, budgetPerMap)
	m.holds.sweep(now, budgetPerMap)
	m.claims.sweep(now, budgetPerMap)
}

// The queue advances across writes instead of starting at a random map key.
// It keeps exactly one node per key, including when a write extends its TTL.
type ttlMap[K comparable, V any] struct {
	entries map[K]*list.Element
	queue   list.List
}

type ttlEntry[K comparable, V any] struct {
	key   K
	value V
	until time.Time
}

func (m *ttlMap[K, V]) get(key K, now time.Time) *ttlEntry[K, V] {
	node := m.entries[key]
	if node == nil {
		return nil
	}
	entry := node.Value.(*ttlEntry[K, V])
	if !now.Before(entry.until) {
		m.remove(node, key)
		return nil
	}
	return entry
}

func (m *ttlMap[K, V]) set(key K, value V, until time.Time) {
	if node := m.entries[key]; node != nil {
		entry := node.Value.(*ttlEntry[K, V])
		entry.value, entry.until = value, until
		return
	}
	if m.entries == nil {
		m.entries = make(map[K]*list.Element)
	}
	m.entries[key] = m.queue.PushBack(&ttlEntry[K, V]{key, value, until})
}

func (m *ttlMap[K, V]) sweep(now time.Time, budget int) {
	for range min(budget, m.queue.Len()) {
		node := m.queue.Front()
		entry := node.Value.(*ttlEntry[K, V])
		if now.Before(entry.until) {
			m.queue.MoveToBack(node)
		} else {
			m.remove(node, entry.key)
		}
	}
}

func (m *ttlMap[K, V]) remove(node *list.Element, key K) {
	m.queue.Remove(node)
	delete(m.entries, key)
}

var _ Store = (*Memory)(nil)
